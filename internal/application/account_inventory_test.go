package application

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func TestReadOnlyGrantRevisionBindsDirectoryOwner(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, 8, 1, 12, 3, 4, 327, time.FixedZone("fixture", -7*3600))
	j := jobs.QueryAccount{ID: "same-id", Email: "owner@example.test", CreatedAt: at, UpdatedAt: at.Add(2 * time.Hour),
		LastOperationAt: at.Add(time.Hour), Attempts: 2, AuthorizationMethod: "chatgpt", ResultSaved: true}
	for _, withFile := range []bool{false, true} {
		if withFile {
			dir := filepath.Join(root, j.ID)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "sub2api-import-oauth.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		first := readOnlyAccountEntry(root, j)
		if _, err := hex.DecodeString(first.Revision); err != nil || len(first.Revision) != 64 || first.ExportRegular != withFile {
			t.Fatal("invalid grant projection", withFile)
		}
		same := j
		same.Email = "  OWNER@example.test "
		same.CreatedAt = at.UTC()
		if again := readOnlyAccountEntry(root, same); again.Revision != first.Revision {
			t.Fatal("equivalent directory identity changed the grant")
		}
		// Keep the same ID, operation timestamps and file attributes. Neither
		// another owner nor a changed recovery state can inherit this cache.
		for _, change := range []func(*jobs.QueryAccount){
			func(next *jobs.QueryAccount) { next.Email = "replacement@example.test" },
			func(next *jobs.QueryAccount) { next.RecoveryBlocked = true },
		} {
			next := j
			change(&next)
			if replacement := readOnlyAccountEntry(root, next); replacement.Revision == first.Revision {
				t.Errorf("file=%v: changed directory owner or recovery state reused a grant", withFile)
			}
		}
	}
}

func TestReadOnlyInventoryKeepsVersionFencesWithoutPrivateHistory(t *testing.T) {
	root := t.TempDir()
	manager := jobs.NewManager(context.Background(), 1, nil, nil)
	j, err := manager.Submit(jobs.Spec{ID: "inventory", Email: "inventory@synthetic.invalid", ImportOnly: true, Input: map[string]any{"password": "synthetic-private-password", "totpSecret": "synthetic-private-seed"}})
	if err != nil {
		t.Fatal(err)
	}
	manager.Emit(jobs.JobEvent{JobID: j.ID, Status: jobs.StatusImported, Prompt: "synthetic-private-history"})
	first := ReadOnlyAccountInventory(root, manager)
	if len(first) != 1 || first[0].ExportRegular {
		t.Fatal("absent export was available")
	}
	data, err := json.Marshal(first)
	if err != nil || strings.Contains(string(data), "synthetic-private") {
		t.Fatal("inventory retained private data", err)
	}
	if err := os.Mkdir(filepath.Join(root, j.ID), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, j.ID, "sub2api-import-oauth.json")
	if err := os.WriteFile(path, []byte(`{"fixture":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	second := ReadOnlyAccountInventory(root, manager)
	if !second[0].ExportRegular || second[0].Revision == first[0].Revision {
		t.Fatal("new export did not change projection version")
	}
	stamp := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	third := ReadOnlyAccountInventory(root, manager)
	if third[0].Revision == second[0].Revision || third[0].AccountVersion() != second[0].AccountVersion() {
		t.Fatal("file time did not independently invalidate the grant")
	}
	if err := os.WriteFile(path, []byte(`{"fixture":"changed-size"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	fourth := ReadOnlyAccountInventory(root, manager)
	if fourth[0].Revision == third[0].Revision || fourth[0].AccountVersion() != third[0].AccountVersion() {
		t.Fatal("file size did not independently invalidate the grant")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if missing := ReadOnlyAccountInventory(root, manager)[0]; missing.ExportRegular || missing.Revision != first[0].Revision {
		t.Fatal("removing the export did not restore the original absent-file state")
	}
}

// A proxy edit must invalidate the observation without starting a new operation.
func editTestAccountProxy(t *testing.T, manager *jobs.Manager, job *jobs.Job, proxy string) {
	t.Helper()
	updated, created, err := manager.SubmitUniqueEmail(jobs.Spec{
		Email: job.Email, Input: map[string]any{"proxyUrl": proxy},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created || updated == nil || updated.ID != job.ID ||
		updated.LastOperationType != job.LastOperationType || !updated.LastOperationAt.Equal(job.LastOperationAt) {
		t.Fatal("proxy edit replaced the account or changed its operation")
	}
}

func TestObservationVersionSeparatesLocalExpiryFromProxyUpdates(t *testing.T) {
	root := t.TempDir()
	manager := jobs.NewManager(t.Context(), 1, nil, nil)
	job, err := manager.Submit(jobs.Spec{ID: "observe-metadata", Email: "metadata@synthetic.invalid", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	revision := func() string { return ReadOnlyAccountInventory(root, manager)[0].Revision }
	for _, proxy := range []string{"http://proxy-a.invalid:8080", "http://proxy-b.invalid:8080"} {
		before := revision()
		editTestAccountProxy(t, manager, job, proxy)
		current := revision()
		if before == current {
			t.Fatal("the transport changed without invalidating prior observations")
		}
		when := time.Date(2031, 2, 3, 4, 5, 0, 0, time.UTC)
		for _, next := range []*time.Time{&when, nil} {
			if _, err := manager.SetManualExpiryContext(t.Context(), job.ID, next); err != nil {
				t.Fatal(err)
			}
			if current != revision() {
				t.Error("manual expiry invalidated the independent authorization revision")
			}
		}
	}
}
