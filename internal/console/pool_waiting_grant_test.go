package console

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func TestPoolWaitingGrantReservesAccountUntilContinuation(t *testing.T) {
	const target = "sub2api"
	s, _, logins := newPoolAccountSourceFixture(t, target)
	var writes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			writeScopedList(w)
		case "POST " + scopedImportEndpoint:
			writeScopedReceipt(w, "created", int(100+writes.Add(1)))
		default:
			t.Error("unexpected management request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	connectSharedMonitors(t, s, upstream.URL, upstream.URL)
	s.poolMonitorGate.Store(&poolMonitorGate{})
	s.initializePoolMonitor()
	body := pipelinePoolPolicyBody(t, s, target, true)
	p := body["inventoryPolicy"].(replenish.Policy)
	p.Enabled, p.CountEnabled, p.QuotaEnabled, p.CleanupEnabled = true, true, false, false
	p.SourcePreference, p.TargetCount, p.RoundLimit, p.TotalLimit, p.CooldownMinutes = replenish.AccountsFirst, 3, 1, 4, 0
	body["inventoryPolicy"] = p
	a := body["automationPolicy"].(poolAutomationPolicy)
	a.AutoReloginEnabled, a.ReloginFirst = false, true
	body["automationPolicy"] = a
	applyPoolV3(t, s, body)
	s.jobs.SetAutomaticChildGuard(s.guardPoolPipelineChild)
	s.StartAccountQuality(t.Context())
	job := importPoolSourceAccount(t, s, "reserved-login", nil)
	if err := s.poolPipeline.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	id := s.poolPipeline.Status().MaintenanceOperationID
	run, err := s.replenish.RunReceipt(t.Context(), target, id)
	if err != nil || run.Code != "waiting_account" || len(run.AccountAttempts) != 1 || run.AccountAttempts[0].JobID != job.ID {
		t.Fatal("missing original wait", run.Code, err)
	}
	wait := func(r replenish.Run) {
		t.Helper()
		ref := jobs.AutomationRef{CycleID: r.OperationID, ChildID: r.AccountAttempts[0].ChildID,
			Purpose: jobs.AutomaticPurposeReplenishAccount, Target: target, ConfigRevision: r.ConfigRevision, PolicyRevision: r.PolicyRevision}
		for deadline := time.Now().Add(5 * time.Second); ; {
			state, err := s.jobs.AutomaticChild(t.Context(), ref)
			if err != nil || time.Now().After(deadline) {
				t.Fatal("child not settled", err)
			}
			if state.Settled {
				if !state.AuthorizationSaved {
					t.Fatal("no authorization")
				}
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	s.jobs.Start()
	wait(run)
	next, err := s.replenish.Act(t.Context(), target, "execute", "manual-overlap", run.PolicyRevision, run.ConfigRevision)
	if err == nil && len(next.AccountAttempts) > 0 {
		wait(next)
	}
	if err != nil || len(next.AccountAttempts) != 0 || !next.Settled() || logins.Load() != 1 || writes.Load() != 0 {
		t.Fatal("second admission during original wait", next.Code, len(next.AccountAttempts), logins.Load(), writes.Load(), err)
	}
	if err := s.poolPipeline.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	resumed, err := s.replenish.RunReceipt(t.Context(), target, id)
	if err != nil || !resumed.Settled() || resumed.Accepted != 1 || logins.Load() != 1 || writes.Load() != 1 ||
		len(resumed.AccountAttempts) != 1 || resumed.AccountAttempts[0].ChildID != run.AccountAttempts[0].ChildID {
		t.Fatal("original delivery lost", resumed.Code, resumed.Accepted, logins.Load(), writes.Load(), err)
	}
}
