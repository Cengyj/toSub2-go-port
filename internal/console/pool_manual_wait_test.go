package console

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func TestPoolManualWaitHTTPRequiresActualExitAndReleasesPolicySave(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, stage := range []string{"queued", "waiting-input", "finalizing", "canceled-draining"} {
			t.Run(target+"/"+stage, func(t *testing.T) {
				s, _, logins := newPoolAccountSourceFixture(t, target)
				var reads, writes atomic.Int32
				remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "GET /api/v1/admin/accounts":
						reads.Add(1)
						writeScopedList(w)
					case "GET /v8/management/credentials":
						reads.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "total": 0, "page": 1, "page_size": 100,
							"has_more": false, "observed_at": time.Now().UTC()})
					default:
						if r.Method != http.MethodGet {
							writes.Add(1)
						}
						t.Error("ending a manual wait unexpectedly reached the remote", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				t.Cleanup(remote.Close)
				connectSharedMonitors(t, s, remote.URL, remote.URL)
				s.poolMonitorGate.Store(&poolMonitorGate{})
				s.initializePoolMonitor()
				body := pipelinePoolPolicyBody(t, s, target, false)
				policy := body["inventoryPolicy"].(replenish.Policy)
				policy.Enabled, policy.CountEnabled, policy.QuotaEnabled, policy.CleanupEnabled = true, true, false, false
				policy.SourcePreference, policy.TargetCount, policy.RoundLimit, policy.TotalLimit, policy.CooldownMinutes = replenish.AccountsFirst, 1, 1, 3, 0
				policy.PreUploadReview.Enabled = false
				body["inventoryPolicy"] = policy
				applyUnifiedPool(t, s, body)
				s.jobs.SetAutomaticChildGuard(s.guardPoolPipelineChild)
				job := importPoolSourceAccount(t, s, "manual-wait-"+stage, nil)
				entered, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
				finish := sync.OnceFunc(func() { close(release) })
				t.Cleanup(finish)
				s.jobs.SetRunner(func(ctx context.Context, active *jobs.Job, emit func(jobs.JobEvent)) error {
					logins.Add(1)
					switch stage {
					case "waiting-input":
						emit(jobs.JobEvent{Status: jobs.StatusWaitingInput, Stage: "email_otp", Prompt: "synthetic verification required"})
					case "finalizing":
						emit(jobs.JobEvent{Status: jobs.StatusSucceeded, Stage: "complete"})
					}
					close(entered)
					if stage == "canceled-draining" {
						<-ctx.Done()
						close(canceled)
						<-release
						return ctx.Err()
					}
					select {
					case <-release:
						return runPoolSourceAccount(ctx, s, active)
					case <-ctx.Done():
						return ctx.Err()
					}
				})
				policy, err := s.replenish.ExportPolicy(target)
				if err != nil || s.poolMonitor.Enabled {
					t.Fatal("manual-wait fixture did not preserve the disabled monitor", err)
				}
				connection := s.inventoryConnection(target)
				request := map[string]any{"operationId": "manual-wait-parent", "policyRevision": policy.Revision, "configRevision": connection.Revision}
				path := "/api/inventory/targets/" + target + "/"
				admitted := frontendRequest(s, http.MethodPost, path+"execute", request, s.token)
				request["expectedAction"] = "execute"
				var run replenish.Run
				if admitted.Code != http.StatusOK || json.Unmarshal(admitted.Body.Bytes(), &run) != nil || run.Code != "waiting_account" || len(run.AccountAttempts) != 1 {
					t.Fatalf("manual HTTP execution did not queue its real child: HTTP %d %s", admitted.Code, admitted.Body)
				}
				ref := jobs.AutomationRef{CycleID: run.OperationID, ChildID: run.AccountAttempts[0].ChildID, Purpose: jobs.AutomaticPurposeReplenishAccount,
					Target: target, ConfigRevision: run.ConfigRevision, PolicyRevision: run.PolicyRevision}
				if stage != "queued" {
					s.jobs.Start()
					select {
					case <-entered:
					case <-time.After(5 * time.Second):
						t.Fatal("manual child did not start while monitor was disabled")
					}
					if stage == "canceled-draining" {
						if !s.jobs.Cancel(job.ID) {
							t.Fatal("manual child cancellation rejected")
						}
						select {
						case <-canceled:
						case <-time.After(5 * time.Second):
							t.Fatal("manual runner did not receive cancellation")
						}
					}
				}
				before, err := s.jobs.AutomaticChild(t.Context(), ref)
				if err != nil || before.ExecutionDone || before.Settled {
					t.Fatal("nonterminal manual child fixture was already complete", err, before)
				}
				rejected := frontendRequest(s, http.MethodPost, path+"finish-waiting", request, s.token)
				after, err := s.jobs.AutomaticChild(t.Context(), ref)
				if rejected.Code != http.StatusConflict || err != nil || before != after {
					t.Fatalf("finish-waiting canceled or released an active child: HTTP %d err=%v before=%+v after=%+v", rejected.Code, err, before, after)
				}
				other := "cpa"
				if target == "cpa" {
					other = "sub2api"
				}
				switchPolicy := pipelinePoolPolicyBody(t, s, other, false)
				if saved := frontendRequest(s, http.MethodPost, "/api/pool-monitor", switchPolicy, s.token); saved.Code != http.StatusConflict {
					t.Fatalf("pending manual child allowed policy replacement: HTTP %d %s", saved.Code, saved.Body)
				}
				if stage == "queued" && !s.jobs.Cancel(job.ID) {
					t.Fatal("queued manual child cancellation rejected")
				}
				finish()
				var terminal jobs.AutomaticChildState
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					terminal, err = s.jobs.AutomaticChild(t.Context(), ref)
					if err != nil {
						t.Fatal(err)
					}
					if terminal.ExecutionDone && terminal.PersistenceConfirmed {
						break
					}
					time.Sleep(time.Millisecond)
				}
				if !terminal.ExecutionDone || !terminal.PersistenceConfirmed || !terminal.Settled {
					t.Fatal("manual worker did not really exit before acknowledgement", terminal)
				}
				var grantBefore []byte
				if stage == "waiting-input" || stage == "finalizing" {
					if !terminal.AuthorizationSaved {
						t.Fatal("real protocol finalization did not save the fresh grant", terminal)
					}
					grantBefore, err = application.ReadCommittedAuthorization(t.Context(), s.cfg.OutputRoot, job.ID, 16<<20)
					if err != nil {
						t.Fatal(err)
					}
				}
				readsBefore := reads.Load()
				for range 2 {
					finished := frontendRequest(s, http.MethodPost, path+"finish-waiting", request, s.token)
					var receipt replenish.Run
					if finished.Code != http.StatusOK || json.Unmarshal(finished.Body.Bytes(), &receipt) != nil || receipt.OperationID != run.OperationID ||
						receipt.Code != "account_wait_ended" || receipt.FinishedAt.IsZero() || len(receipt.AccountAttempts) != 1 ||
						receipt.AccountAttempts[0].ChildID != ref.ChildID || receipt.AccountAttempts[0].Delivery.Outcome != "not_sent" {
						t.Fatalf("drained manual wait was not ended idempotently: HTTP %d %s", finished.Code, finished.Body)
					}
				}
				unchanged, err := s.jobs.AutomaticChild(t.Context(), ref)
				if err != nil || unchanged != terminal {
					t.Fatal("ending manual wait changed the exact child outcome", err, unchanged)
				}
				if len(grantBefore) > 0 {
					grantAfter, err := application.ReadCommittedAuthorization(t.Context(), s.cfg.OutputRoot, job.ID, 16<<20)
					if err != nil || !bytes.Equal(grantBefore, grantAfter) {
						t.Fatal("ending manual wait lost the newly finalized authorization", err)
					}
				}
				applyUnifiedPool(t, s, switchPolicy)
				for range 2 {
					if err := s.poolPipeline.Tick(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				wantLogins := int32(1)
				if stage == "queued" {
					wantLogins = 0
				}
				if s.poolMonitor.Enabled || logins.Load() != wantLogins || writes.Load() != 0 || reads.Load() != readsBefore {
					t.Fatal("ended manual wait resumed authentication, remote work or the monitor", logins.Load(), reads.Load(), writes.Load())
				}
			})
		}
	}
}
