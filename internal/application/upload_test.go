package application

import (
	"context"
	"encoding/json"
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
	for _, tc := range []struct {
		name           string
		permanent401   bool
		wantStatus     string
		wantSwitchText string
	}{
		{"restored", false, "succeeded", "调度开关处于开启状态"},
		{"cleared-but-off", false, "succeeded", "调度开关处于关闭状态"},
		{"switch-omitted", false, "succeeded", "调度开关状态未核实"},
		{"recovery-permission-denied", false, "recovery_unconfirmed", ""},
		{"401-restored", true, "succeeded", "调度开关处于开启状态"},
		{"401-schedule-refused", true, "scheduling_failed", ""},
		{"401-schedule-still-off", true, "recovery_unconfirmed", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var imports, clears, switches atomic.Int32
			var sawError, readAfterSwitch atomic.Bool
			writeDetail := func(w http.ResponseWriter, status, message string, on bool) {
				row := map[string]any{"id": 9, "platform": "openai", "type": "oauth", "status": status, "error_message": message}
				if status != "active" || tc.name != "switch-omitted" {
					row["schedulable"] = on
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row}); err != nil {
					t.Error(err)
				}
			}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/admin/accounts/import/codex-session":
					imports.Add(1)
					fmt.Fprint(w, `{"code":0,"data":{"total":1,"created":0,"updated":1,"skipped":0,"failed":0,"items":[{"index":1,"action":"updated","account_id":9}]}}`)
				case "GET /api/v1/admin/accounts/9":
					if imports.Load() != 1 {
						t.Error("account lookup did not follow a confirmed update")
					}
					if clears.Load() == 0 {
						sawError.Store(true)
						message := ""
						if tc.permanent401 {
							message = "Unauthorized (401): private-upstream-error"
						}
						writeDetail(w, "error", message, !tc.permanent401)
						return
					}
					if switches.Load() > 0 {
						readAfterSwitch.Store(true)
						writeDetail(w, "active", "", tc.name == "401-restored")
						return
					}
					writeDetail(w, "active", "", tc.name == "restored")
				case "POST /api/v1/admin/accounts/9/clear-error":
					clears.Add(1)
					if !sawError.Load() {
						t.Error("cleared an unverified error")
					}
					if tc.name == "recovery-permission-denied" {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":403,"message":"private-upstream-error"}`)
						return
					}
					writeDetail(w, "active", "", tc.name == "restored")
				case "POST /api/v1/admin/accounts/9/schedulable":
					var body map[string]any
					if switches.Add(1) != 1 || !tc.permanent401 || clears.Load() != 1 ||
						json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["schedulable"] != true {
						t.Error("unexpected scheduling write")
					}
					if tc.name == "401-schedule-refused" {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":403,"message":"private-upstream-error"}`)
						return
					}
					// A positive POST receipt alone cannot prove the switch stayed on.
					writeDetail(w, "active", "", true)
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
			grantPath := filepath.Join(root, job.ID, "sub2api-import-oauth.json")
			grant := fmt.Sprintf(`{"type":"sub2api-data","accounts":[{"platform":"openai","type":"oauth","credentials":{"email":%q,"access_token":"new-test-grant"}}]}`, job.Email)
			authorizations := 0
			authorize := func(_ context.Context, active *jobs.Job, _ func(jobs.JobEvent)) error {
				authorizations++
				writePrivateGrantFixture(t, grantPath, grant)
				manager.UpdateResult(active.ID, true, "new authorization saved")
				return nil
			}
			upload := func(ctx context.Context, active *jobs.Job, _ func(jobs.JobEvent)) error {
				return UploadSavedAuthorizationAtOrigin(ctx, root, remote.URL, manager, active, nil)
			}
			if err := ReloginUploadRunner(manager, authorize, upload)(t.Context(), job, func(jobs.JobEvent) {}); err != nil {
				t.Fatal(err)
			}
			current, ok := manager.Get(job.ID)
			saved, err := os.ReadFile(grantPath)
			if authorizations != 1 || !ok || err != nil || string(saved) != grant || !current.ResultSaved || !current.ReloginAuthorizationSaved {
				t.Fatal("new authorization was repeated or not retained")
			}
			wantSwitches := int32(0)
			if tc.permanent401 {
				wantSwitches = 1
				if tc.name != "401-schedule-refused" && !readAfterSwitch.Load() {
					t.Fatal("scheduling write was not checked against the original account")
				}
			}
			if imports.Load() != 1 || clears.Load() != 1 || switches.Load() != wantSwitches {
				t.Fatalf("unexpected remote writes: imports=%d clears=%d switches=%d", imports.Load(), clears.Load(), switches.Load())
			}
			logs := strings.Join(current.Logs, "\n")
			for _, marker := range []string{"private-upstream-error", "new-test-grant", testSub2Key} {
				if strings.Contains(current.ReloginUploadError, marker) || strings.Contains(logs, marker) {
					t.Fatal("recovery exposed private material")
				}
			}
			if current.ReloginUploadStatus != tc.wantStatus {
				t.Fatalf("relogin upload status = %s, want %s", current.ReloginUploadStatus, tc.wantStatus)
			}
			if tc.wantStatus != "succeeded" {
				if !strings.Contains(current.ReloginUploadError, "凭证已更新") || tc.permanent401 && !strings.Contains(current.ReloginUploadError, "调度") {
					t.Fatal("recovery failure lost the confirmed update or scheduling outcome")
				}
				if tc.name == "401-schedule-still-off" && !strings.Contains(current.ReloginUploadError, "调用开关仍关闭") ||
					tc.name == "401-schedule-refused" && !strings.Contains(current.ReloginUploadError, "权限不足") {
					t.Fatal("scheduling response did not explain the failed or unconfirmed switch")
				}
				return
			}
			if tc.name == "cleared-but-off" && !strings.Contains(logs, "未确认账号级 401") {
				t.Fatal("missing reason for preserving the switch")
			}
			if current.ReloginUploadError != "" || !strings.Contains(logs, "凭证已更新，错误已清除，"+tc.wantSwitchText) ||
				strings.Contains(logs, "账号状态已恢复") || strings.Contains(logs, "已恢复调度") {
				t.Fatalf("successful credential update did not distinguish the switch from error clearance: %s", current.ReloginUploadStatus)
			}
		})
	}
}
