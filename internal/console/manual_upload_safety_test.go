package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func savedManualUploadFixture(t *testing.T, s *Server, manager *jobs.Manager, id string) *jobs.Job {
	t.Helper()
	job, err := manager.Submit(jobs.Spec{ID: id, Email: id + "@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFlowExport(s.cfg.OutputRoot, id, job.Email); err != nil {
		t.Fatal(err)
	}
	manager.UpdateResult(id, true, "")
	manager.Emit(jobs.JobEvent{JobID: id, Status: jobs.StatusSucceeded})
	return job
}

// Each fresh fixture publishes one connection. Requests still supply the
// selected revision explicitly so an absent or stale header remains testable.
func configureManualSub2Upload(t *testing.T, s *Server, config map[string]any) {
	t.Helper()
	response := applyTestSub2Connection(t, s, config)
	var received struct {
		ProtectedRevision int64
		Applied           bool
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &received) != nil || received.ProtectedRevision != 1 || !received.Applied {
		t.Fatalf("manual upload fixture failed to activate its initial connection, HTTP %d", response.Code)
	}
}

func manualSub2UploadConfig(t *testing.T, s *Server, base string) map[string]any {
	t.Helper()
	config := map[string]any{"baseUrl": base, "adminApiKey": fixtureScopedKey}
	configureManualSub2Upload(t, s, config)
	return config
}

func TestManualSub2APIUploadRequiresCommittedPrivateGrant(t *testing.T) {
	for _, kind := range []string{"pending-refresh", "unsafe-mode", "symlink", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			s, manager := newMonitorTestServer(t)
			job := savedManualUploadFixture(t, s, manager, "private-upload")
			path := filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
			var err error
			switch kind {
			case "pending-refresh":
				err = os.WriteFile(filepath.Join(filepath.Dir(path), ".sub2api-import-oauth.json.refresh-grant-recovery.json"), []byte(`{}`), 0600)
			case "unsafe-mode":
				if runtime.GOOS == "windows" {
					t.Skip("POSIX permission fixture; Windows DACL checks are separate")
				}
				err = os.Chmod(path, 0644)
			case "symlink":
				if err = os.Rename(path, path+".original"); err == nil {
					err = os.Symlink(path+".original", path)
				}
			case "oversize":
				err = os.Truncate(path, (16<<20)+1)
			}
			if err != nil {
				if runtime.GOOS == "windows" && kind == "symlink" {
					t.Skip("symlink fixture requires host support")
				}
				t.Fatal(err)
			}
			var requests atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { requests.Add(1); w.WriteHeader(500) }))
			defer remote.Close()
			config := manualSub2UploadConfig(t, s, remote.URL)
			w := postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": config}, sub2TestHeader, "1")
			if w.Code != http.StatusConflict || requests.Load() != 0 {
				t.Fatalf("unsafe/uncommitted grant reached remote: status=%d requests=%d", w.Code, requests.Load())
			}
		})
	}
}

func TestManualSub2APIUploadRechecksPreparedGrant(t *testing.T) {
	for _, change := range []string{"replace", "pending-refresh", "renamed-to-obsolete-file"} {
		t.Run(change, func(t *testing.T) {
			s, manager := newMonitorTestServer(t)
			job := savedManualUploadFixture(t, s, manager, "change-at-dispatch")
			path := filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
			data, _, err := s.readCommittedUpload(t.Context(), job)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "replace":
				err = os.WriteFile(path, []byte(strings.ReplaceAll(string(data), "synthetic-access", "replacement-access")), 0600)
			case "pending-refresh":
				err = os.WriteFile(filepath.Join(filepath.Dir(path), ".sub2api-import-oauth.json.refresh-grant-recovery.json"), []byte(`{}`), 0600)
			case "renamed-to-obsolete-file":
				err = os.Rename(path, filepath.Join(filepath.Dir(path), "sub2api-data.json"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.checkPreparedSub2APIUploads(t.Context(), []preparedSub2APIUpload{{id: job.ID, data: data}}); err == nil {
				t.Fatal("changed grant passed the dispatch gate")
			}
		})
	}
}

func TestManualSub2APIUploadKeepsProgressWhenLaterGrantChanges(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	first := savedManualUploadFixture(t, s, manager, "upload-first")
	second := savedManualUploadFixture(t, s, manager, "upload-second")
	var writes, clears atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts/1" {
			account := scopedErrorAccount(1, first.Email)
			account["schedulable"] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": account})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/accounts/1/clear-error" {
			clears.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":1,"status":"active","schedulable":false}}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			t.Error("unexpected upload route")
			http.NotFound(w, r)
			return
		}
		writes.Add(1)
		if err := os.WriteFile(filepath.Join(s.cfg.OutputRoot, second.ID, ".sub2api-import-oauth.json.refresh-grant-recovery.json"), []byte(`{}`), 0600); err != nil {
			t.Error(err)
		}
		writeScopedReceipt(w, "updated", 1)
	}))
	defer remote.Close()
	config := manualSub2UploadConfig(t, s, remote.URL)
	w := postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"ids": []string{first.ID, second.ID}, "config": config}, sub2TestHeader, "1")
	var receipt struct {
		Outcome string `json:"outcome"`
		Result  struct {
			Updated       int `json:"updated"`
			Restored      int `json:"restored"`
			SchedulingOff int `json:"scheduling_off"`
			SchedulingOn  int `json:"scheduling_on"`
			Success       int `json:"success"`
			NotAttempted  int `json:"not_attempted"`
		} `json:"result"`
	}
	if json.Unmarshal(w.Body.Bytes(), &receipt) != nil || w.Code != http.StatusBadGateway || writes.Load() != 1 || clears.Load() != 1 || receipt.Outcome != "partial" || receipt.Result.Updated != 1 || receipt.Result.Restored != 1 || receipt.Result.Success != 1 || receipt.Result.NotAttempted != 1 {
		t.Fatalf("later block lost known progress: status=%d writes=%d receipt=%s", w.Code, writes.Load(), w.Body.String())
	}
	if receipt.Result.SchedulingOff != 1 || receipt.Result.SchedulingOn != 0 {
		t.Fatal("partial result lost the final switch value or reused its pre-clear setting")
	}
}

func TestManualSub2APIUploadRejectsObsoleteGrantFile(t *testing.T) {
	for _, scenario := range []string{"legacy-only", "pending-current-refresh", "pending-legacy-refresh"} {
		t.Run(scenario, func(t *testing.T) {
			s, manager := newMonitorTestServer(t)
			job := savedManualUploadFixture(t, s, manager, "legacy-upload")
			directory := filepath.Join(s.cfg.OutputRoot, job.ID)
			current := filepath.Join(directory, "sub2api-import-oauth.json")
			legacy := filepath.Join(directory, "sub2api-data.json")
			if err := os.Rename(current, legacy); err != nil {
				t.Fatal(err)
			}
			journal := ""
			if scenario == "pending-current-refresh" {
				journal = ".sub2api-import-oauth.json.refresh-grant-recovery.json"
			} else if scenario == "pending-legacy-refresh" {
				journal = ".sub2api-data.json.refresh-grant-recovery.json"
			}
			if journal != "" {
				if err := os.WriteFile(filepath.Join(directory, journal), []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var reads, writes atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
					reads.Add(1)
					t.Error("unexpected scoped request")
					http.NotFound(w, r)
					return
				}
				writes.Add(1)
				writeScopedReceipt(w, "created", 1)
			}))
			defer remote.Close()
			config := manualSub2UploadConfig(t, s, remote.URL)
			w := postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": config}, sub2TestHeader, "1")
			if w.Code != http.StatusConflict || writes.Load() != 0 || reads.Load() != 0 {
				t.Fatalf("legacy path bypassed committed grant: status=%d reads=%d writes=%d", w.Code, reads.Load(), writes.Load())
			}
			single := frontendRequest(s, http.MethodPost, localReadPath, confirmedPrivateSelection(s, job.ID), s.token)
			other := savedManualUploadFixture(t, s, manager, "current-upload")
			batch := frontendRequest(s, http.MethodPost, localReadPath, confirmedPrivateSelection(s, other.ID, job.ID), s.token)
			if single.Code != http.StatusConflict || batch.Code != http.StatusConflict {
				t.Fatalf("obsolete grant exported, single HTTP %d batch HTTP %d", single.Code, batch.Code)
			}
			for _, denied := range []*httptest.ResponseRecorder{w, single, batch} {
				if denied.Header().Get("Content-Disposition") != "" || strings.Contains(denied.Body.String(), "synthetic-access") {
					t.Fatal("obsolete authorization exposed in refusal")
				}
			}
		})
	}
}
