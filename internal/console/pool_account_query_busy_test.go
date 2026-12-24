package console

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func TestPoolAccountSourceQueryContentionAfterLogin(t *testing.T) {
	for _, tc := range []struct {
		name        string
		lockFailure bool
		code        string
		sent        int
	}{
		{"same email query", false, "account_busy", 1},
		{"lock storage unavailable", true, "observation_failed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const target = "sub2api"
			s, _, logins := newPoolAccountSourceFixture(t, target)
			job := importPoolSourceAccount(t, s, "query-contended", nil)
			var writes atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					writeScopedList(w)
				case "POST " + scopedImportEndpoint:
					writes.Add(1)
					writeScopedReceipt(w, "created", 42)
				default:
					t.Error("unexpected management request", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer remote.Close()
			connectSharedMonitors(t, s, remote.URL, remote.URL)
			s.poolMonitorGate.Store(&poolMonitorGate{})
			s.initializePoolMonitor()
			body := pipelinePoolPolicyBody(t, s, target, false)
			policy := body["inventoryPolicy"].(replenish.Policy)
			policy.Enabled, policy.CountEnabled, policy.QuotaEnabled, policy.CleanupEnabled = true, true, false, false
			policy.SourcePreference, policy.TargetCount, policy.RoundLimit, policy.TotalLimit, policy.CooldownMinutes = replenish.AccountsFirst, 1, 1, 3, 0
			body["inventoryPolicy"] = policy
			applyPoolV3(t, s, body)
			s.jobs.SetAutomaticChildGuard(s.guardPoolPipelineChild)
			fallback := importManualSub2Credential(t, s, "query-fallback")
			policy, err := s.replenish.ExportPolicy(target)
			if err != nil {
				t.Fatal(err)
			}
			run, err := s.replenish.Act(t.Context(), target, "execute", "query-parent", policy.Revision, s.inventoryConnection(target).Revision)
			if err != nil || run.Code != "waiting_account" || len(run.AccountAttempts) != 1 || writes.Load() != 0 {
				t.Fatal("unexpected account admission", run.Code, err)
			}
			s.jobs.Start()
			ref := jobs.AutomationRef{CycleID: run.OperationID, ChildID: run.AccountAttempts[0].ChildID,
				Purpose: jobs.AutomaticPurposeReplenishAccount, Target: target, ConfigRevision: run.ConfigRevision, PolicyRevision: run.PolicyRevision}
			waitAccountInsightAPI(t, func() bool {
				child, err := s.jobs.AutomaticChild(t.Context(), ref)
				if err != nil {
					t.Fatal(err)
				}
				return child.ConfirmedTerminal() && child.AuthorizationSaved
			})

			// A read-only probe can take the email between the child's
			// final release and the parent's pre-upload authorization check.
			var query *jobs.AccountQueryLease
			if tc.lockFailure {
				s.jobs.SetAccountOperationLease(func(string) (func() error, error) { return nil, os.ErrPermission })
			} else {
				query, err = s.jobs.ReserveAccountQuery(t.Context(), job.ID)
				if err != nil {
					t.Fatal(err)
				}
				defer query.Release()
			}
			run, err = s.replenish.Continue(t.Context(), target, run.OperationID)
			if err != nil || !run.Settled() || len(run.AccountAttempts) != 1 {
				t.Fatal("unexpected account continuation", run.Code, err)
			}
			a := run.AccountAttempts[0]
			if tc.lockFailure && run.Code != "observation_failed" || a.JobID != job.ID || !a.AuthorizationSaved || a.TransferPending || a.Delivery.Outcome != "not_sent" ||
				a.Delivery.Code != tc.code || run.Dispatched != tc.sent || run.Accepted != tc.sent ||
				len(run.Claims) != tc.sent || tc.sent == 1 && run.Claims[0].ID != fallback.ID || int(writes.Load()) != tc.sent || logins.Load() != 1 {
				t.Fatalf("run=%s delivery=%s/%s logins=%d writes=%d dispatched=%d accepted=%d claims=%d", run.Code, a.Delivery.Outcome, a.Delivery.Code, logins.Load(), writes.Load(), run.Dispatched, run.Accepted, len(run.Claims))
			}
			if query != nil {
				if !query.Valid() {
					t.Fatal("continuation displaced the active query")
				}
				query.Release()
				next, err := s.jobs.ReserveAccountQuery(t.Context(), job.ID)
				if err != nil {
					t.Fatal("email remained busy after the query released it", err)
				}
				next.Release()
			}
			again, err := s.replenish.Act(t.Context(), target, "execute", run.OperationID, run.PolicyRevision, run.ConfigRevision)
			if err != nil || len(again.AccountAttempts) != 1 || again.AccountAttempts[0].Delivery != a.Delivery ||
				again.Accepted != tc.sent || logins.Load() != 1 || int(writes.Load()) != tc.sent {
				t.Fatal("same operation did not return the original receipt after contention", err)
			}
		})
	}
}
