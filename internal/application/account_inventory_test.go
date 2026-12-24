package application

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

// The same grant must still match on-disk observations and queued work
// created by a previous build, including before a result file exists.
func TestReadOnlyGrantRevisionMatchesStoredFormat(t *testing.T) {
	root := t.TempDir()
	at := time.Date(2026, 8, 1, 12, 3, 4, 327, time.FixedZone("fixture", -7*3600))
	for _, withFile := range []bool{false, true} {
		for _, method := range []string{"", "chatgpt", "unsupported"} {
			j := jobs.QueryAccount{ID: "current-" + method, CreatedAt: at, UpdatedAt: at.Add(2 * time.Hour), Attempts: 20,
				AuthorizationMethod: method, ProxyConfigured: !withFile, ResultSaved: withFile}
			if withFile {
				j.LastOperationAt = at.Add(time.Hour)
			}
			before := fmt.Sprintf("%s|%s|%d|%s|%s|%t|%t", j.CreatedAt.UTC().Format(time.RFC3339Nano), j.AuthorizationMethod, j.Attempts, j.LastOperationAt.UTC().Format(time.RFC3339Nano), j.UpdatedAt.UTC().Format(time.RFC3339Nano), j.ResultSaved, j.ProxyConfigured)
			if withFile {
				dir := filepath.Join(root, j.ID)
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, "sub2api-import-oauth.json")
				if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				before += fmt.Sprintf("|%d|%d", info.Size(), info.ModTime().UnixNano())
			}
			got := readOnlyAccountEntry(root, j)
			if got.Revision != fmt.Sprintf("%x", sha256.Sum256([]byte(before))) || got.ExportRegular != withFile {
				t.Errorf("file=%v method=%q: stored grant revision changed", withFile, method)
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
	if third[0].Revision == second[0].Revision {
		t.Fatal("external file replacement fence was removed")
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
		if _, err := manager.Update(job.ID, map[string]any{"proxyUrl": proxy}); err != nil {
			t.Fatal(err)
		}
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
