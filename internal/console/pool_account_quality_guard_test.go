package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/transport"
)

func TestPoolAccountSourceQualityChangeDuringProbeStopsFallback(t *testing.T) {
	for _, tc := range []struct {
		name         string
		change       bool
		stale        bool
		accountCode  string
		probes, sent int
	}{
		{"account rejected", false, false, "quality_gate_blocked", 2, 1},
		{"policy changed", true, false, "revision_changed", 1, 0},
		{"stale authorization", false, true, "account_authorization_unconfirmed", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const target = "sub2api"
			s, q, logins := newPoolAccountSourceFixture(t, target)
			job := importPoolSourceAccount(t, s, "quality-guard", nil)
			var prior []byte
			if tc.stale {
				// Model a completed login whose export is rolled back before
				// the parent acquires the account. Never probe the old grant.
				preparePoolSourceAccount(t, s, q, accountSourceCandidate(job), "quality-old")
				var err error
				prior, err = os.ReadFile(filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"))
				if err != nil {
					t.Fatal(err)
				}
				logins.Store(0)
			}
			var probes, writes atomic.Int32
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
			fallback := importManualSub2Credential(t, s, "quality-fallback")

			s.StartAccountQuality(t.Context())
			settings, err := s.quality.Service.Settings()
			if err != nil {
				t.Fatal(err)
			}
			settings.Enabled, settings.BeforeUpload, settings.BlockFailed = true, true, true
			settings.Model, settings.CooldownSeconds = "synthetic-model", 0
			settings, err = s.quality.Service.Update(t.Context(), settings)
			if err != nil {
				t.Fatal(err)
			}
			s.quality.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
				return qualityCredentialAPIDoer(func(_ context.Context, _ transport.Request) (*transport.Response, error) {
					if probes.Add(1) == 1 && !tc.stale {
						// Change the policy while the account probe is in flight. A
						// fallback under the new policy would now skip its own probe.
						if tc.change {
							next := settings
							next.BeforeUpload = false
							if _, err := s.quality.Service.Update(t.Context(), next); err != nil {
								t.Error(err)
							}
						}
						return &transport.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte("{}")}, nil
					}
					event := `{"type":"response.completed","response":{"id":"synthetic-quality","object":"response","status":"completed","model":"synthetic-model","output":[{"id":"synthetic-message","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"21"}]}]}}`
					return &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: []byte("data: " + event + "\n\n")}, nil
				}), func() {}, nil
			})
			policy, err = s.replenish.ExportPolicy(target)
			if err != nil {
				t.Fatal(err)
			}
			run, err := s.replenish.Act(t.Context(), target, "execute", "quality-guard-parent", policy.Revision, s.inventoryConnection(target).Revision)
			if err != nil || run.Code != "waiting_account" || len(run.AccountAttempts) != 1 || probes.Load() != 0 || writes.Load() != 0 {
				t.Fatal("unexpected account admission", run.Code, err)
			}
			s.jobs.Start()
			ref := jobs.AutomationRef{CycleID: run.OperationID, ChildID: run.AccountAttempts[0].ChildID,
				Purpose: jobs.AutomaticPurposeReplenishAccount, Target: target, ConfigRevision: run.ConfigRevision, PolicyRevision: run.PolicyRevision}
			for deadline := time.Now().Add(5 * time.Second); ; {
				state, err := s.jobs.AutomaticChild(t.Context(), ref)
				if err != nil || time.Now().After(deadline) {
					t.Fatal("account child did not settle", err)
				}
				if state.Settled {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if tc.stale {
				if err := privatefile.Write(t.Context(), filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"), prior); err != nil {
					t.Fatal(err)
				}
			}
			run, err = s.replenish.Continue(t.Context(), target, run.OperationID)
			if err != nil || !run.Settled() || len(run.AccountAttempts) != 1 {
				t.Fatal("unexpected account continuation", run.Code, err)
			}
			a := run.AccountAttempts[0]
			if a.JobID != job.ID || !a.AuthorizationSaved || a.TransferPending || a.Delivery.Outcome != "not_sent" ||
				a.Delivery.Code != tc.accountCode || tc.change && run.Code != "revision_changed" ||
				logins.Load() != 1 || int(probes.Load()) != tc.probes || int(writes.Load()) != tc.sent ||
				run.Dispatched != tc.sent || run.Accepted != tc.sent || len(run.Claims) != tc.sent || tc.sent == 1 && run.Claims[0].ID != fallback.ID {
				t.Fatalf("run=%s delivery=%s/%s logins=%d probes=%d writes=%d dispatched=%d accepted=%d claims=%d", run.Code, a.Delivery.Outcome, a.Delivery.Code, logins.Load(), probes.Load(), writes.Load(), run.Dispatched, run.Accepted, len(run.Claims))
			}
			saved, err := s.replenish.RunReceipt(t.Context(), target, run.OperationID)
			if err != nil || saved.Code != run.Code || saved.Accepted != tc.sent || saved.Dispatched != tc.sent ||
				len(saved.AccountAttempts) != 1 || saved.AccountAttempts[0].Delivery != a.Delivery {
				t.Fatal("quality result did not survive receipt readback", err)
			}
		})
	}
}
