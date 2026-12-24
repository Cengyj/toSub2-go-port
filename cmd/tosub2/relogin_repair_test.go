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

func writeReloginAccountState(w http.ResponseWriter, status string, schedulable bool) {
	account := map[string]any{"id": 9, "platform": "openai", "type": "oauth", "status": status, "schedulable": schedulable}
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": account})
}

// Exercise the actual uploader through the manual reauthorization workflow.
// The remote service and grant are synthetic; no authentication is performed.
func TestReloginUploadRepairsRemoteErrorWithoutDiscardingSavedGrant(t *testing.T) {
	const (
		importCall = "POST /api/v1/admin/accounts/import/codex-session"
		detailCall = "GET /api/v1/admin/accounts/9"
		clearCall  = "POST /api/v1/admin/accounts/9/clear-error"
	)
	for _, scenario := range []string{"success", "paused", "import-rejected", "import-unknown", "clear-rejected", "clear-committed-response-lost", "clear-unconfirmed"} {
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
			remoteStatus := "error"
			if scenario == "paused" {
				remoteStatus = "active"
			}
			remoteGrant := "old-fixture-grant"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := r.Method + " " + r.URL.Path
				calls = append(calls, call)
				if r.Header.Get("x-api-key") != testSub2Key {
					t.Error("missing scoped management key")
				}
				switch call {
				case detailCall:
					writeReloginAccountState(w, remoteStatus, false)
					return
				case clearCall:
					switch scenario {
					case "clear-rejected":
						http.Error(w, "response-private-canary", http.StatusForbidden)
						return
					case "clear-unconfirmed":
						http.Error(w, "response-private-canary", http.StatusBadGateway)
						return
					}
					remoteStatus = "active"
					if scenario == "clear-committed-response-lost" {
						http.Error(w, "response-private-canary", http.StatusBadGateway)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": 9, "status": remoteStatus}})
					return
				case importCall:
				default:
					t.Error("unexpected management request", call)
					http.NotFound(w, r)
					return
				}
				var body struct {
					Content        string
					UpdateExisting bool `json:"update_existing"`
				}
				var creds map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil || json.Unmarshal([]byte(body.Content), &creds) != nil ||
					!body.UpdateExisting || creds["email"] != job.Email || creds["access_token"] != "new-fixture-grant" || creds["refresh_token"] != "new-fixture-refresh" {
					t.Error("missing fresh authorization or server-side identity check")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch scenario {
				case "import-rejected":
					w.WriteHeader(http.StatusForbidden)
				case "import-unknown":
					w.WriteHeader(http.StatusBadGateway)
				default:
					remoteGrant = creds["access_token"].(string)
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
				err = dir.WriteJSON(ctx, "sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{"email": active.Email, "access_token": "new-fixture-grant", "refresh_token": "new-fixture-refresh"}}}})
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
			wantStatus, wantRemoteStatus, wantGrant := "succeeded", "active", "new-fixture-grant"
			wantCalls := []string{importCall, detailCall, clearCall}
			switch scenario {
			case "paused":
				wantCalls = []string{importCall, detailCall}
			case "import-rejected", "import-unknown":
				wantCalls = []string{importCall}
				wantStatus, wantRemoteStatus, wantGrant = "failed", "error", "old-fixture-grant"
				if scenario == "import-unknown" {
					wantStatus = "unknown"
				}
			case "clear-rejected":
				wantStatus, wantRemoteStatus = "recovery_unconfirmed", "error"
			case "clear-unconfirmed":
				wantStatus, wantRemoteStatus = "recovery_unconfirmed", "error"
				wantCalls = append(wantCalls, detailCall)
			case "clear-committed-response-lost":
				wantCalls = append(wantCalls, detailCall)
			}
			if state.ReloginUploadStatus != wantStatus || !state.ResultSaved || !state.ReloginAuthorizationSaved || !reflect.DeepEqual(calls, wantCalls) {
				t.Fatalf("sync=%s want=%s grantSaved=%t freshGrant=%t calls=%v", state.ReloginUploadStatus, wantStatus, state.ResultSaved, state.ReloginAuthorizationSaved, calls)
			}
			if remoteStatus != wantRemoteStatus || remoteGrant != wantGrant {
				t.Fatalf("unexpected remote state after sync: status=%s freshGrant=%t", remoteStatus, remoteGrant == "new-fixture-grant")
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
