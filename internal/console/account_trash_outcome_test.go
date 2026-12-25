package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/jobs"
)

func archiveTrashHTTPFixture(t *testing.T, s *Server, m *jobs.Manager, id string) string {
	t.Helper()
	job := submitTrashIdentityFixture(t, m, id, id+"@example.test")
	body := accountInsightJSON(t, map[string]any{"ids": []string{id}, "accounts": []any{trashIdentityFixture(job)}})
	if w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body); w.Code != http.StatusOK {
		t.Fatal("fixture move failed", w.Code)
	}
	for _, entry := range m.ListTrash() {
		if len(entry.Jobs) == 1 && entry.Jobs[0].ID == id {
			return entry.ID
		}
	}
	t.Fatal("fixture history not retained")
	return ""
}

func TestTrashHTTPPurgeDoesNotClaimAnAutomaticRetry(t *testing.T) {
	s, m, _ := trashConsole(t)
	first := archiveTrashHTTPFixture(t, s, m, "first")
	second := archiveTrashHTTPFixture(t, s, m, "second")
	attempts := 0
	m.SetTrashPurgeHook(func(_ context.Context, entry *jobs.TrashEntry) error {
		if entry.ID == second {
			attempts++
			if attempts == 1 {
				return jobs.ErrTrashQualityCleanup
			}
		}
		return nil
	})
	// Finish the failed group's tombstone after the explicit transaction
	// releases its account gates but before the HTTP handler receives it.
	swept := false
	m.SetAccountOperationLease(func(string) (func() error, error) {
		return func() error {
			if !swept {
				swept = true
				if err := s.recycleBin.Sweep(t.Context(), time.Now()); err != nil {
					t.Fatal("automatic continuation failed", err)
				}
			}
			return nil
		}, nil
	})
	body := accountInsightJSON(t, map[string]any{"ids": []string{first, second}, "confirmPermanent": true})
	w := trashRequest(s, http.MethodPost, "/api/account-trash/purge", body)
	var receipt struct {
		Purged       int
		AffectedIDs  []string
		Outcome      string
		PurgePending bool
	}
	if !swept || attempts != 2 || len(m.ListTrash()) != 0 || s.recycleBin.Status().LastPurged != 1 {
		t.Fatal("fixture did not interleave automatic cleanup and the manual receipt")
	}
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &receipt) != nil ||
		receipt.Purged != 1 || !slices.Equal(receipt.AffectedIDs, []string{"first"}) || receipt.Outcome != "partial" || !receipt.PurgePending {
		t.Fatalf("manual receipt incorporated a later sweep: HTTP %d, count %d, histories %d, pending %t",
			w.Code, receipt.Purged, len(receipt.AffectedIDs), receipt.PurgePending)
	}
}

func TestTrashHTTPResponseReleasesGatesBeforeWrite(t *testing.T) {
	for _, tc := range []struct {
		action, mode string
		code         int
	}{
		{"move", "success", 200}, {"move", "missing", 409}, {"move", "stale", 409}, {"move", "unconfirmed", 400},
		{"restore", "success", 200}, {"restore", "missing", 404},
		{"purge", "success", 200}, {"purge", "missing", 404}, {"purge", "unconfirmed", 400}, {"purge", "interrupted", 409},
	} {
		t.Run(tc.action+"-"+tc.mode, func(t *testing.T) {
			s, m, _ := trashConsole(t)
			const id = "probe"
			input := map[string]any{"ids": []string{"missing"}}
			if tc.action == "purge" {
				input["confirmPermanent"] = tc.mode != "unconfirmed"
			}
			if tc.action == "move" && tc.mode == "missing" {
				input["accounts"] = []any{map[string]any{"id": "missing", "email": "missing@example.test", "createdAt": time.Now().UTC()}}
			} else if tc.mode != "missing" {
				if tc.action == "move" {
					job := submitTrashIdentityFixture(t, m, id, "probe@example.test")
					row := trashIdentityFixture(job)
					if tc.mode == "stale" {
						row["createdAt"] = job.CreatedAt.Add(-time.Nanosecond)
					}
					input["ids"] = []string{id}
					if tc.mode != "unconfirmed" {
						input["accounts"] = []any{row}
					}
				} else {
					input["ids"] = []string{archiveTrashHTTPFixture(t, s, m, id)}
				}
			}
			if tc.mode == "interrupted" {
				m.SetTrashPurgeHook(func(context.Context, *jobs.TrashEntry) error { return jobs.ErrTrashSMSCleanup })
			}
			req := httptest.NewRequest(http.MethodPost, "/api/account-trash/"+tc.action, strings.NewReader(accountInsightJSON(t, input)))
			req.Host = "127.0.0.1"
			req.Header.Set("X-Console-Token", s.token)
			req.Header.Set("Content-Type", "application/json")
			probes := 0
			w := &poolPolicyResponseProbe{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
				probes++
				s.smsMu.Lock()
				held := s.smsTrashing[id]
				s.smsMu.Unlock()
				if held {
					t.Error("response retained the SMS gate")
				}
				select {
				case s.trashActionGate <- struct{}{}:
					<-s.trashActionGate
				default:
					t.Error("response blocked unrelated recycle actions")
				}
			}}
			s.Handler().ServeHTTP(w, req)
			if probes != 1 || w.Code != tc.code {
				t.Fatal("unexpected HTTP result", probes, w.Code)
			}
		})
	}
}

func TestTrashHTTPPurgeDiscoveryKeepsConfirmedHistoryScope(t *testing.T) {
	s, m, root := trashConsole(t)
	entry := archiveTrashHTTPFixture(t, s, m, "visible")
	dir := filepath.Join(root, "discovered")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job-meta.json"), []byte(`{"version":2,"jobs":[{"id":"discovered","email":"VISIBLE@example.test"}],"trash":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	cleanupIDs := []string{}
	m.SetTrashPurgeHook(func(_ context.Context, target *jobs.TrashEntry) error {
		for _, job := range target.Jobs {
			cleanupIDs = append(cleanupIDs, job.ID)
		}
		return nil
	})
	body := accountInsightJSON(t, map[string]any{"ids": []string{entry}, "confirmPermanent": true})
	w := trashRequest(s, http.MethodPost, "/api/account-trash/purge", body)
	slices.Sort(cleanupIDs)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"affectedIds":["visible"]`) || !slices.Equal(cleanupIDs, []string{"discovered", "visible"}) {
		t.Fatal("purge confused confirmed histories with newly discovered cleanup directories", w.Code, len(cleanupIDs))
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("discovered directory was not removed")
	}
}

func TestTrashHTTPPendingSelectionMissingGroupAndRejectedRestore(t *testing.T) {
	s, m, _ := trashConsole(t)
	entry := archiveTrashHTTPFixture(t, s, m, "retained")
	m.SetTrashPurgeHook(func(context.Context, *jobs.TrashEntry) error { return jobs.ErrTrashSMSCleanup })
	if n, err := m.PurgeTrash(t.Context(), []string{entry}); n != 0 || err == nil {
		t.Fatal("fixture did not retain a purging entry")
	}
	m.SetAccountOperationLease(func(string) (func() error, error) { return nil, accountlock.ErrBusy })
	for _, action := range []string{"restore", "purge"} {
		payload := map[string]any{"ids": []string{entry, "missing"}}
		if action == "purge" {
			payload["confirmPermanent"] = true
		}
		body := accountInsightJSON(t, payload)
		if w := trashRequest(s, http.MethodPost, "/api/account-trash/"+action, body); w.Code != http.StatusNotFound {
			t.Fatal("missing selection did not take precedence", action, w.Code)
		}
	}
	body := accountInsightJSON(t, map[string]any{"ids": []string{entry}, "confirmPermanent": true})
	if w := trashRequest(s, http.MethodPost, "/api/account-trash/purge", body); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"purgePending":true`) || !strings.Contains(w.Body.String(), `"affectedIds":[]`) {
		t.Fatal("busy retry lost the earlier irreversible marker", w.Code)
	}
	s.smsMu.Lock()
	s.smsTrashing["retained"] = true
	s.smsMu.Unlock()
	m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
	m.SetTrashPurgeHook(nil)
	if w := trashRequest(s, http.MethodPost, "/api/account-trash/restore", body); w.Code != http.StatusBadRequest {
		t.Fatal("a permanent cleanup confirmation crossed into restore", w.Code)
	}
	restore := accountInsightJSON(t, map[string]any{"ids": []string{entry}})
	request := httptest.NewRequest(http.MethodPost, "/api/account-trash/restore", strings.NewReader(restore))
	request.Host = "127.0.0.1"
	request.Header.Set("X-Console-Token", s.token)
	request.Header.Set("Content-Type", "application/json")
	w := &poolPolicyResponseProbe{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
		if err := s.recycleBin.Sweep(t.Context(), time.Now()); err != nil {
			t.Fatal("automatic continuation failed", err)
		}
	}}
	s.Handler().ServeHTTP(w, request)
	s.smsMu.Lock()
	held := s.smsTrashing["retained"]
	delete(s.smsTrashing, "retained")
	s.smsMu.Unlock()
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"affectedIds":[]`) ||
		!strings.Contains(w.Body.String(), `"outcome":"failed"`) || !held || len(m.ListTrash()) != 0 {
		t.Fatal("refused restore claimed a later purge or released a foreign gate", w.Code, held)
	}
}

func TestTrashHTTPBusyMixedPurgePreservesRestorableGroup(t *testing.T) {
	s, m, _ := trashConsole(t)
	started := archiveTrashHTTPFixture(t, s, m, "started")
	untouched := archiveTrashHTTPFixture(t, s, m, "untouched")
	m.SetTrashPurgeHook(func(context.Context, *jobs.TrashEntry) error { return jobs.ErrTrashSMSCleanup })
	if n, err := m.PurgeTrash(t.Context(), []string{started}); n != 0 || err == nil {
		t.Fatal("failed to create a partially cleaned group")
	}
	m.SetTrashPurgeHook(nil)
	m.SetAccountOperationLease(func(email string) (func() error, error) {
		if email == "untouched@example.test" {
			return nil, accountlock.ErrBusy
		}
		return func() error { return nil }, nil
	})
	for _, ids := range [][]string{{started, untouched}, {untouched, started}} {
		w := trashRequest(s, http.MethodPost, "/api/account-trash/purge", accountInsightJSON(t, map[string]any{"ids": ids, "confirmPermanent": true}))
		var receipt struct {
			Outcome, Error string
			Purged         int
			PurgePending   bool
			AffectedIDs    []string
		}
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &receipt) != nil ||
			receipt.Outcome != "partial" || !receipt.PurgePending || receipt.Purged != 0 || len(receipt.AffectedIDs) != 0 {
			t.Fatal("mixed refusal lost the earlier pending state or claimed a new purge")
		}
		if !strings.Contains(receipt.Error, jobs.ErrTrashBusy.Error()) || !strings.Contains(receipt.Error, "仅已开始永久清理的记录不可恢复") {
			t.Error("busy retry suggested every selected group was irreversible")
		}
		if old, ok := m.GetTrash(started); !ok || old.State != jobs.TrashStatePurging {
			t.Fatal("earlier purge was reset")
		}
		if other, ok := m.GetTrash(untouched); !ok || other.State != jobs.TrashStateTrashed || other.PurgeStartedAt != nil {
			t.Fatal("unadmitted group was changed")
		}
	}
	m.SetAccountOperationLease(func(string) (func() error, error) { return func() error { return nil }, nil })
	if n, err := m.RestoreTrash(t.Context(), []string{untouched}); n != 1 || err != nil {
		t.Fatal("unaffected group could not be restored")
	}
	if err := s.recycleBin.Sweep(t.Context(), time.Now()); err != nil || len(m.ListTrash()) != 0 || len(m.List()) != 1 {
		t.Fatal("old purge did not resume independently")
	}
}
