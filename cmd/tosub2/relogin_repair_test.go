package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

// Exercise the actual uploader through the manual reauthorization workflow.
// The remote service and grant are synthetic; no authentication is performed.
func TestReloginUploadRepairsRemoteErrorWithoutDiscardingSavedGrant(t *testing.T) {
	for _, scenario := range []string{"success", "import-rejected", "import-unknown"} {
		t.Run(scenario, func(t *testing.T) {
			st, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			m := jobs.NewManager(t.Context(), 1, st, nil)
			m.SetCredentialStore(credentials.NewMemoryStore())
			t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
			job, err := m.Submit(jobs.Spec{ID: "repair", Email: "repair@example.test", ImportOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			calls := []string{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				if r.Method != "POST" || r.URL.Path != "/api/v1/admin/accounts/import/codex-session" {
					t.Error("unexpected scoped mutation")
					w.WriteHeader(404)
					return
				}
				var body struct {
					Content        string
					UpdateExisting bool `json:"update_existing"`
				}
				var creds map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil || json.Unmarshal([]byte(body.Content), &creds) != nil ||
					!body.UpdateExisting || creds["email"] != job.Email || creds["access_token"] != "new-fixture-grant" {
					t.Error("missing fresh authorization or server-side identity check")
				}
				switch scenario {
				case "import-rejected":
					w.WriteHeader(http.StatusForbidden)
				case "import-unknown":
					w.WriteHeader(http.StatusBadGateway)
				default:
					_, _ = w.Write([]byte(scopedImportUpdated))
				}
			}))
			defer server.Close()
			job, err = m.QueueOperation(job.ID, "relogin", map[string]any{"uploadAfterRelogin": true, "sub2apiConfig": map[string]any{"baseUrl": server.URL, "adminApiKey": testSub2Key}})
			if err != nil {
				t.Fatal(err)
			}
			authorizations := 0
			operation := func(ctx context.Context, active *jobs.Job, _ func(jobs.JobEvent)) error {
				authorizations++
				dir, err := store.New(filepath.Join(st.Root, active.ID))
				if err != nil {
					return err
				}
				err = dir.WriteJSON(ctx, "sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{"email": active.Email, "access_token": "new-fixture-grant"}}}})
				if err == nil {
					m.UpdateResult(active.ID, true, "fresh authorization saved")
				}
				return err
			}
			upload := func(ctx context.Context, active *jobs.Job, _ func(jobs.JobEvent)) error {
				return uploadTOTPWorkflowAtOrigin(ctx, st.Root, "https://chatgpt.com", m, active)
			}
			runner := makeReloginUploadRunner(m, operation, upload)
			if err := runner(t.Context(), job, func(jobs.JobEvent) {}); err != nil {
				t.Fatal(err)
			}
			state, _ := m.Get(job.ID)
			wantStatus := "succeeded"
			if strings.HasSuffix(scenario, "rejected") {
				wantStatus = "failed"
			} else if strings.HasSuffix(scenario, "unknown") {
				wantStatus = "unknown"
			}
			wantCalls := []string{"POST /api/v1/admin/accounts/import/codex-session"}
			if state.ReloginUploadStatus != wantStatus || !state.ResultSaved || !state.ReloginAuthorizationSaved || !reflect.DeepEqual(calls, wantCalls) {
				t.Fatalf("sync=%s want=%s grantSaved=%t freshGrant=%t calls=%v", state.ReloginUploadStatus, wantStatus, state.ResultSaved, state.ReloginAuthorizationSaved, calls)
			}
			if strings.Contains(state.ReloginUploadError, "private-canary") {
				t.Fatal("remote response exposed")
			}
			grant, err := os.ReadFile(filepath.Join(st.Root, job.ID, "sub2api-import-oauth.json"))
			if err != nil || !strings.Contains(string(grant), "new-fixture-grant") {
				t.Fatal("committed authorization lost", err)
			}
			if err := runner(t.Context(), state, func(jobs.JobEvent) {}); err == nil || authorizations != 1 || !reflect.DeepEqual(calls, wantCalls) {
				t.Fatal("terminal workflow replayed authentication or upload")
			}
		})
	}
}
