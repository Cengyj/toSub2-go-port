package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/jobs"
)

// Exercise the exact string-valued settings emitted by the browser against
// an integer-typed management API, rather than accepting arbitrary JSON maps.
func TestManualUploadBrowserNumericOptions(t *testing.T) {
	for _, populated := range []bool{false, true} {
		name := "blank-browser-defaults"
		if populated {
			name = "populated-browser-settings"
		}
		t.Run(name, func(t *testing.T) {
			srv, manager := newMonitorTestServer(t)
			t.Cleanup(func() {
				if err := manager.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			var accepted atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
					t.Error("unexpected management endpoint")
					http.NotFound(w, r)
					return
				}
				var a struct {
					GroupIDs    []int `json:"group_ids"`
					ProxyID     *int  `json:"proxy_id"`
					Concurrency *int  `json:"concurrency"`
					LoadFactor  *int  `json:"load_factor"`
					Priority    *int  `json:"priority"`
				}
				if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if populated && (!reflect.DeepEqual(a.GroupIDs, []int{7}) || a.ProxyID == nil || *a.ProxyID != 4 || a.Concurrency == nil || *a.Concurrency != 2 || a.LoadFactor == nil || *a.LoadFactor != 8 || a.Priority == nil || *a.Priority != 3) {
					t.Error("browser numeric settings were lost")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				accepted.Add(1)
				writeScopedReceipt(w, "created", 7)
			}))
			defer remote.Close()
			manager.SetRunner(func(_ context.Context, job *jobs.Job, _ func(jobs.JobEvent)) error {
				if err := writeFlowExport(srv.cfg.OutputRoot, job.ID, job.Email); err != nil {
					return err
				}
				manager.UpdateResult(job.ID, true, "")
				return nil
			})
			manager.Start()
			job, err := manager.Submit(jobs.Spec{ID: "first-upload", Email: "owner@example.test"})
			if err != nil {
				t.Fatal(err)
			}
			waitConsoleState(t, manager, job.ID, func(j *jobs.Job) bool { return j.Status == jobs.StatusSucceeded })
			settings := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []string{}, "proxyId": "", "concurrency": "", "loadFactor": "", "priority": "", "modelWhitelist": "", "codexFingerprintMode": "session"}
			if populated {
				settings["groupIds"], settings["proxyId"] = []string{"7"}, "4"
				settings["concurrency"], settings["loadFactor"], settings["priority"] = "2", "8", "3"
			}
			configureManualSub2Upload(t, srv, settings)
			response := postWithUploadRevision(srv, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": settings}, sub2TestHeader, "1")
			var result struct{ Uploaded int }
			if response.Code != http.StatusOK || accepted.Load() != 1 || json.Unmarshal(response.Body.Bytes(), &result) != nil || result.Uploaded != 1 {
				t.Fatalf("first manual upload rejected: status=%d accepted=%d uploaded=%d", response.Code, accepted.Load(), result.Uploaded)
			}
		})
	}
}
