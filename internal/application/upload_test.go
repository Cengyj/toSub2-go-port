package application

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

const testSub2Key = "adm_sc_aaaaaaaaaaaaaaaaaaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
const scopedEmptyAccounts = `{"code":0,"data":{"items":[],"total":0,"page":1,"page_size":100}}`
const scopedImportCreated = `{"code":0,"data":{"total":1,"created":1,"updated":0,"skipped":0,"failed":0,"items":[{"index":1,"action":"created","account_id":9}]}}`

func TestUploadApplicationRetainsMutationEvidence(t *testing.T) {
	for _, scenario := range []string{"identity-mismatch", "unsupported-method", "rejected", "unknown"} {
		t.Run(scenario, func(t *testing.T) {
			var reads, writes atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/accounts/import/codex-session" {
					reads.Add(1)
					t.Error("unexpected management request", r.Method, r.URL.Path)
					w.WriteHeader(404)
					return
				}
				writes.Add(1)
				if scenario == "rejected" {
					_, _ = w.Write([]byte(`{"code":0,"data":{"total":1,"created":0,"updated":0,"failed":1,"skipped":0,"items":[{"index":1,"action":"failed","message":"操作未授权"}]}}`))
					return
				}
				_, _ = w.Write([]byte(`null`))
			}))
			defer remote.Close()
			st, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			manager := jobs.NewManager(t.Context(), 1, st, nil)
			manager.SetCredentialStore(credentials.NewMemoryStore())
			t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
			job, err := manager.Submit(jobs.Spec{ID: "application", Email: "application@example.test", ImportOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			job, err = manager.QueueOperation(job.ID, "relogin", map[string]any{"uploadAfterRelogin": true, "sub2apiConfig": map[string]any{"baseUrl": remote.URL, "adminApiKey": testSub2Key}})
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(st.Root, job.ID)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			document := `{"type":"sub2api-data","accounts":[{"platform":"openai","type":"oauth","credentials":{"email":"application@example.test","access_token":"grant-private-canary"}}]}`
			if scenario == "identity-mismatch" {
				document = strings.ReplaceAll(document, "application@example.test", "other@example.test")
			} else if scenario == "unsupported-method" {
				job.AuthorizationMethod = jobs.AuthorizationMethodUnsupported
			}
			writePrivateGrantFixture(t, filepath.Join(dir, "sub2api-import-oauth.json"), document)
			err = UploadSavedAuthorizationAtOrigin(t.Context(), st.Root, "https://chatgpt.com", manager, job, nil)
			var outcome interface{ UploadOutcomeUncertain() bool }
			if err == nil || !errors.As(err, &outcome) || outcome.UploadOutcomeUncertain() != (scenario == "unknown") {
				t.Fatalf("incorrect application outcome: %v", err)
			}
			wantWrites := int32(1)
			if scenario == "identity-mismatch" || scenario == "unsupported-method" {
				wantWrites = 0
			}
			if writes.Load() != wantWrites || reads.Load() != 0 {
				t.Fatal("unexpected remote side effect or retry")
			}
			if scenario == "rejected" && !errors.Is(err, sub2api.ErrMutationRejected) {
				t.Fatal("application lost rejection cause")
			}
			if strings.Contains(err.Error(), "private-canary") {
				t.Fatal("application exposed private material")
			}
		})
	}
}

func TestReloginUploadRecordsSub2APIRecoveryOutcome(t *testing.T) {
	for _, scenario := range []string{"restored", "cleared-but-off", "switch-omitted", "recovery-permission-denied"} {
		t.Run(scenario, func(t *testing.T) {
			var imports, clears atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/admin/accounts/import/codex-session":
					imports.Add(1)
					fmt.Fprint(w, `{"code":0,"data":{"total":1,"created":0,"updated":1,"skipped":0,"failed":0,"items":[{"index":1,"action":"updated","account_id":9}]}}`)
				case "GET /api/v1/admin/accounts/9":
					status := "error"
					if scenario == "restored" && clears.Load() > 0 {
						status = "active"
					}
					fmt.Fprintf(w, `{"code":0,"data":{"id":9,"platform":"openai","type":"oauth","status":"%s","schedulable":true}}`, status)
				case "POST /api/v1/admin/accounts/9/clear-error":
					clears.Add(1)
					if scenario == "recovery-permission-denied" {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":403,"message":"private-upstream-error"}`)
						return
					}
					switch scenario {
					case "cleared-but-off":
						fmt.Fprint(w, `{"code":0,"data":{"id":9,"platform":"openai","type":"oauth","status":"active","schedulable":false}}`)
					case "switch-omitted":
						fmt.Fprint(w, `{"code":0,"data":{"id":9,"platform":"openai","type":"oauth","status":"active"}}`)
					default:
						fmt.Fprint(w, `{"code":0,"data":{"id":9,"platform":"openai","type":"oauth","status":"active","schedulable":true}}`)
					}
				default:
					t.Errorf("unexpected upstream request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer remote.Close()
			manager, _, initial, root := workflowPanicFixture(t)
			job, err := manager.QueueOperation(initial.ID, "relogin", map[string]any{"uploadAfterRelogin": true, "sub2apiConfig": map[string]any{"baseUrl": remote.URL, "adminApiKey": testSub2Key}})
			if err != nil {
				t.Fatal(err)
			}
			authorize := func(_ context.Context, active *jobs.Job, _ func(jobs.JobEvent)) error {
				grant := fmt.Sprintf(`{"type":"sub2api-data","accounts":[{"platform":"openai","type":"oauth","credentials":{"email":%q,"access_token":"new-test-grant"}}]}`, active.Email)
				writePrivateGrantFixture(t, filepath.Join(root, active.ID, "sub2api-import-oauth.json"), grant)
				manager.UpdateResult(active.ID, true, "new authorization saved")
				return nil
			}
			upload := func(ctx context.Context, active *jobs.Job, _ func(jobs.JobEvent)) error {
				return UploadSavedAuthorizationAtOrigin(ctx, root, remote.URL, manager, active, nil)
			}
			if err := ReloginUploadRunner(manager, authorize, upload)(t.Context(), job, func(jobs.JobEvent) {}); err != nil {
				t.Fatal(err)
			}
			current, _ := manager.Get(job.ID)
			if !current.ResultSaved || !current.ReloginAuthorizationSaved || imports.Load() != 1 || clears.Load() != 1 {
				t.Fatalf("new authorization or remote write count lost: saved=%t imports=%d recoveries=%d", current.ResultSaved, imports.Load(), clears.Load())
			}
			if scenario == "recovery-permission-denied" {
				if current.ReloginUploadStatus != "recovery_unconfirmed" || !strings.Contains(current.ReloginUploadError, "凭证已更新") || strings.Contains(current.ReloginUploadError, "private-upstream-error") {
					t.Fatalf("failed state recovery lost the confirmed write: %s %s", current.ReloginUploadStatus, current.ReloginUploadError)
				}
				return
			}
			want := map[string]string{
				"restored":        "调度开关处于开启状态",
				"cleared-but-off": "调度开关处于关闭状态",
				"switch-omitted":  "调度开关状态未核实",
			}[scenario]
			logs := strings.Join(current.Logs, "\n")
			if current.ReloginUploadStatus != "succeeded" || !strings.Contains(logs, "凭证已更新，错误已清除，"+want) ||
				strings.Contains(logs, "账号状态已恢复") || strings.Contains(logs, "已恢复调度") {
				t.Fatalf("successful credential update did not distinguish the switch from error clearance: %s", current.ReloginUploadStatus)
			}
		})
	}
}
