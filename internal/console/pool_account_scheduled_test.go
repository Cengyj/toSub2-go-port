package console

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/transport"
)

// Keep the listing empty across all ticks to model delayed visibility. The
// coordinator must use the exact child and delivery receipts across cycles.
func TestPoolAccountScheduledProbeBlockAndDelayedVisibility(t *testing.T) {
	const target = "sub2api"
	s, _, logins := newPoolAccountSourceFixture(t, target)
	var probes, writes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			writeScopedList(w)
		case "POST " + scopedImportEndpoint:
			n := writes.Add(1)
			if logins.Load() != n+1 || probes.Load() != n+1 {
				t.Error("write arrived without an independent login and a passing probe")
			}
			writeScopedReceipt(w, "created", int(100+n))
		default:
			t.Error("unexpected management request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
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
	settings, err := s.quality.Service.Settings()
	if err != nil {
		t.Fatal(err)
	}
	settings.Enabled, settings.BeforeUpload, settings.BlockFailed = true, true, true
	settings.Model, settings.CooldownSeconds = "synthetic-model", 0
	if _, err := s.quality.Service.Update(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	s.poolPipeline.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	interval := time.Duration(p.IntervalMinutes) * time.Minute
	s.quality.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
		return qualityCredentialAPIDoer(func(_ context.Context, _ transport.Request) (*transport.Response, error) {
			n := probes.Add(1)
			// A slow probe is still inside the original maintenance lease.
			// Cross several nominal deadlines and try both entry points.
			prior := s.poolPipeline.Status()
			clock.Add(int64(3 * interval))
			if !prior.SaveBlocked || prior.CycleID == "" || prior.MaintenanceOperationID == "" ||
				!errors.Is(s.poolPipeline.Tick(t.Context()), errPoolPipelineBusy) ||
				!errors.Is(s.poolPipeline.CheckNow(t.Context(), poolCheckSnapshot{}), errPoolPipelineBusy) ||
				s.poolPipeline.Status().CycleID != prior.CycleID {
				t.Error("a second pass entered during the upload probe")
			}
			if n == 1 {
				return &transport.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte("{}")}, nil
			}
			const event = `{"type":"response.completed","response":{"id":"synthetic-quality","object":"response","status":"completed","model":"synthetic-model","output":[{"id":"synthetic-message","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"21"}]}]}}`
			return &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: []byte("data: " + event + "\n\n")}, nil
		}), func() {}, nil
	})

	b := importPoolSourceAccount(t, s, "account-b", nil)
	first := importPoolSourceAccount(t, s, "account-a", nil)
	s.jobs.Start()
	var last, blockedGrant string
	for i, want := range []struct {
		job            *jobs.Job
		accepted       int
		logins, writes int32
	}{
		{first, 0, 1, 0},
		{b, 1, 2, 1},
		{first, 1, 3, 2},
		{nil, 0, 3, 2},
	} {
		var run replenish.Run
		for deadline := time.Now().Add(15 * time.Second); ; {
			if err := s.poolPipeline.Tick(t.Context()); err != nil {
				t.Fatal("scheduler tick failed", i, err)
			}
			doc, err := s.poolPipeline.readDocument(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if doc.Current == nil && doc.Last != nil && doc.Last.ID != last {
				last = doc.Last.ID
				run, err = s.replenish.RunReceipt(t.Context(), target, doc.Last.Maintenance.OperationID)
				if err != nil {
					t.Fatal(err)
				}
				if !doc.Next[target].Equal(s.poolPipeline.now().Add(interval)) {
					t.Fatal("probe time consumed the next inspection interval")
				}
				if err := s.poolPipeline.Tick(t.Context()); err != nil || s.poolPipeline.Status().CycleID != last || s.poolPipeline.Status().SaveBlocked {
					t.Fatal("a missed interval was replayed after completion", err)
				}
				clock.Store(doc.Next[target].UnixNano())
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("scheduled cycle did not settle", i, s.poolPipeline.Status().Phase)
			}
			time.Sleep(10 * time.Millisecond)
		}
		// The v3 parent owns this tick. The independent legacy scheduler
		// must not claim the maintenance run or establish a second clock.
		if !run.Settled() || run.Action != "auto-maintain" || run.IsScheduledMaintenance() || run.ReplenishStage == nil ||
			run.Accepted != want.accepted || run.Dispatched != want.accepted ||
			run.ReplenishStage.Accepted != want.accepted || logins.Load() != want.logins || probes.Load() != want.logins || writes.Load() != want.writes {
			t.Fatalf("round %d: %s, logins=%d probes=%d writes=%d sent=%d saved=%d", i, run.Code, logins.Load(), probes.Load(), writes.Load(), run.Dispatched, run.Accepted)
		}
		if want.job == nil {
			if len(run.AccountAttempts) != 0 {
				t.Fatal("saved subjects returned to automatic preparation")
			}
			continue
		}
		if len(run.AccountAttempts) != 1 || run.AccountAttempts[0].JobID != want.job.ID || !run.AccountAttempts[0].AuthorizationSaved {
			t.Fatal("wrong preparation", i)
		}
		attempt := run.AccountAttempts[0]
		if i == 0 {
			if attempt.Delivery.Outcome != "not_sent" || attempt.Delivery.Code != "quality_gate_blocked" {
				t.Fatal("first failed probe was counted")
			}
			blockedGrant = attempt.AuthorizationID
		} else if attempt.Delivery.Outcome != "saved" || attempt.AuthorizationID == blockedGrant || i == 2 && attempt.Candidate.AuthorizationID != blockedGrant {
			t.Fatal("delivery reused a blocked authorization")
		}
	}
}
