package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

type failingTrashSMSStore struct {
	credentials.Store
	err error
}

func (s failingTrashSMSStore) Delete(string) error { return s.err }

func TestTrashCleanupHTTPPreservesSafeFailureStage(t *testing.T) {
	for _, stage := range []string{"insights", "quality", "sms", "busy-with-cleanup-failure"} {
		t.Run(stage, func(t *testing.T) {
			s, manager, _ := trashConsole(t)
			job, err := manager.Submit(jobs.Spec{ID: "cleanup-diagnostic", Email: "cleanup@example.invalid", ImportOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = manager.TrashAccounts(t.Context(), []string{job.ID}); err != nil {
				t.Fatal(err)
			}
			entry := manager.ListTrash()[0]
			var expected error
			switch stage {
			case "insights":
				original := s.insights
				t.Cleanup(func() { s.insights = original })
				s.insights = nil
				expected = jobs.ErrTrashInsightCleanup
			case "quality":
				original := s.quality
				t.Cleanup(func() { s.quality = original })
				s.quality = nil
				expected = jobs.ErrTrashQualityCleanup
			case "busy-with-cleanup-failure":
				manager.SetTrashPurgeHook(func(context.Context, *jobs.TrashEntry) error {
					return errors.Join(jobs.ErrTrashBusy, jobs.ErrTrashQualityCleanup, errors.New("/private/synthetic"))
				})
				expected = jobs.ErrTrashQualityCleanup
			case "sms":
				original := s.monitorVault
				t.Cleanup(func() { s.monitorVault = original })
				s.monitorVault = failingTrashSMSStore{Store: original, err: errors.New("/private/synthetic-account token=private-synthetic-token")}
				expected = jobs.ErrTrashSMSCleanup
			}
			body, _ := json.Marshal(map[string]any{"ids": []string{entry.ID}, "confirmPermanent": true})
			response := trashRequest(s, http.MethodPost, "/api/account-trash/purge", string(body))
			var receipt struct {
				Outcome      string `json:"outcome"`
				PurgePending bool   `json:"purgePending"`
				Error        string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusConflict || receipt.Outcome != "partial" || !receipt.PurgePending || !strings.Contains(receipt.Error, expected.Error()) || !strings.Contains(receipt.Error, "不可恢复") {
				t.Fatalf("failure stage or committed purge state lost: %d %+v", response.Code, receipt)
			}
			retained, exists := manager.GetTrash(entry.ID)
			if !exists || retained.State != jobs.TrashStatePurging || retained.LastError != expected.Error() {
				t.Fatalf("cleanup failure was not retained safely: %+v", retained)
			}
			listing := trashRequest(s, http.MethodGet, "/api/account-trash", "")
			for _, output := range []string{response.Body.String(), listing.Body.String()} {
				if strings.Contains(output, "/private/") || strings.Contains(output, "private-synthetic-token") {
					t.Fatal("private cleanup cause exposed in public response")
				}
			}
		})
	}
}

func TestTrashCleanupBusySMSIsRetryableWithoutStorageWarning(t *testing.T) {
	s, manager, _ := trashConsole(t)
	job, err := manager.Submit(jobs.Spec{ID: "cleanup-busy", Email: "busy@example.invalid", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = manager.TrashAccounts(t.Context(), []string{job.ID}); err != nil {
		t.Fatal(err)
	}
	entry := manager.ListTrash()[0]
	s.smsMu.Lock()
	s.smsAcquiring[job.ID] = true
	s.smsMu.Unlock()
	_, err = manager.PurgeTrash(t.Context(), []string{entry.ID})
	if !errors.Is(err, jobs.ErrTrashBusy) || strings.Contains(err.Error(), "存储") {
		t.Fatalf("busy SMS mislabeled as a storage failure: %v", err)
	}
	s.smsMu.Lock()
	delete(s.smsAcquiring, job.ID)
	s.smsMu.Unlock()
	if err := s.recycleBin.Sweep(t.Context(), time.Now()); err != nil || len(manager.ListTrash()) != 0 {
		t.Fatalf("already committed cleanup did not resume after SMS released: %v", err)
	}
}

func TestTrashSMSCleanupPreservesTimeoutWithoutPrivateDetails(t *testing.T) {
	s, _, _ := trashConsole(t)
	original := s.monitorVault
	t.Cleanup(func() { s.monitorVault = original })
	s.monitorVault = failingTrashSMSStore{Store: original, err: errors.Join(context.DeadlineExceeded, errors.New("/private/synthetic-vault"))}
	err := s.purgeTrashSMS(t.Context(), &jobs.TrashEntry{State: jobs.TrashStatePurging, Jobs: []*jobs.Job{{ID: "synthetic-sms"}}})
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, jobs.ErrTrashSMSCleanup) || !errors.Is(err, errSMSTrashPurge) || strings.Contains(err.Error(), "/private/") {
		t.Fatalf("SMS timeout lost its category or exposed private data: %v", err)
	}
}

func TestTrashHTTPConflictDuringBusyPurge(t *testing.T) {
	s, manager, root := trashConsole(t)
	const id = "retained"
	if _, err := manager.Submit(jobs.Spec{ID: id, Email: "retained@example.test", ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job-meta.json"), []byte(`{"version":2,"jobs":[{"id":"retained","email":"retained@example.test","status":"imported"}],"trash":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.TrashAccounts(t.Context(), []string{id}); err != nil {
		t.Fatal(err)
	}
	group := manager.ListTrash()[0].ID
	saved := filepath.Join(t.TempDir(), "original")
	calls := 0
	manager.SetTrashPurgeHook(func(context.Context, *jobs.TrashEntry) error {
		calls++
		if err := os.Rename(dir, saved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		return jobs.ErrTrashBusy
	})
	purge := func() {
		t.Helper()
		response := trashRequest(s, http.MethodPost, "/api/account-trash/purge", accountInsightJSON(t, map[string]any{"ids": []string{group}, "confirmPermanent": true}))
		var receipt struct {
			Outcome, Error string
			PurgePending   bool
			Purged         int
		}
		if response.Code != http.StatusConflict || json.Unmarshal(response.Body.Bytes(), &receipt) != nil ||
			receipt.Outcome != "partial" || !receipt.PurgePending || receipt.Purged != 0 || !strings.Contains(receipt.Error, "不可恢复") {
			t.Fatal("missing committed but incomplete cleanup")
		}
		if !strings.Contains(receipt.Error, jobs.ErrTrashConflict.Error()) || strings.Contains(receipt.Error, jobs.ErrTrashBusy.Error()) {
			t.Error("retry-only hint hides the directory conflict")
		}
		if entry, ok := manager.GetTrash(group); !ok || entry.State != jobs.TrashStatePurging || entry.LastError != jobs.ErrTrashConflict.Error() {
			t.Error("retained record did not show the conflict")
		}
	}
	purge()
	if err := s.recycleBin.Sweep(t.Context(), time.Now()); !errors.Is(err, jobs.ErrTrashConflict) || s.recycleBin.Status().LastError != jobs.ErrTrashConflict.Error() {
		t.Fatal("automatic cleanup did not preserve the conflict")
	}
	purge()
	if calls != 1 {
		t.Fatal("conflict replayed external cleanup")
	}
	if err := os.Rename(dir, filepath.Join(t.TempDir(), "preserved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, dir); err != nil {
		t.Fatal(err)
	}
	manager.SetTrashPurgeHook(nil)
	if err := s.recycleBin.Sweep(t.Context(), time.Now()); err != nil || len(manager.ListTrash()) != 0 {
		t.Fatal("resolved ownership did not release cleanup")
	}
}
