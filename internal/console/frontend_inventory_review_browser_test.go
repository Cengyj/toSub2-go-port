package console

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

type inventoryReviewFinishGate struct {
	slog.Handler
	wait func()
}

func (h inventoryReviewFinishGate) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == "凭证库存操作已记录" {
		h.wait()
	}
	return h.Handler.Handle(ctx, record)
}

func testInventoryReviewInterruptionBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-review-interruption.jsx")
	for _, mode := range []string{"cancel", "switch"} {
		t.Run(mode, func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			item := importManualSub2Credential(t, s, "review-interruption")
			var lists, creates, deletes, applies, rejected atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					lists.Add(1)
					writeScopedList(w)
				case "POST " + scopedImportEndpoint:
					creates.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				default:
					if r.Method == http.MethodDelete {
						deletes.Add(1)
					}
					t.Errorf("unexpected target request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer target.Close()
			if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey}, false, true); err != nil {
				t.Fatal(err)
			}
			p := replenish.DefaultPolicy()
			p.TargetCount, p.RoundLimit, p.CooldownMinutes = 1, 1, 0
			p.PreUploadReview = replenish.PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 10}
			p.ConfigRevision = s.inventoryConnection("sub2api").Revision
			if reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/sub2api/policy", p, "test"); reply.Code != http.StatusOK {
				t.Fatal("review policy setup", reply.Code)
			}
			if reply := frontendRequest(s, http.MethodPut, inventoryAutomaticTargetPath, map[string]any{"target": "sub2api", "revision": 0}, "test"); reply.Code != http.StatusOK {
				t.Fatal("automatic target setup", reply.Code)
			}
			s.initializePoolMonitor()
			applyUnifiedPool(t, s, pipelinePoolPolicyBody(t, s, "sub2api", false))
			var receiptRead atomic.Bool
			var closingStatusReads atomic.Int32
			finish := make(chan struct{})
			releaseFinish := sync.OnceFunc(func() { close(finish) })
			t.Cleanup(releaseFinish)
			if mode == "cancel" {
				// Completed journals are readable before the target lock is
				// released. Hold that real closing window through the first
				// status GET after receipt recovery, then let polling see idle.
				s.logger = slog.New(inventoryReviewFinishGate{Handler: s.logger.Handler(), wait: func() {
					select {
					case <-finish:
					case <-time.After(10 * time.Second):
						t.Error("browser did not read the closing operation status")
					}
				}})
			}
			handler := s.Handler()
			// Keep the wall-clock review pending while browsing and attempting
			// an explicitly rejected save. Only its original cancel control may
			// abort the request; policy application never cancels it implicitly.
			realTime := mode == "switch"
			inventoryBrowserScenarioWithClock(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/pool-monitor" && r.Method == http.MethodPost {
					applies.Add(1)
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, r)
					if response.Code == http.StatusConflict {
						rejected.Add(1)
					}
					for key, values := range response.Header() {
						w.Header()[key] = values
					}
					w.WriteHeader(response.Code)
					_, _ = w.Write(response.Body.Bytes())
					return
				}
				if mode == "cancel" && r.Method == http.MethodGet && r.URL.Path == "/api/inventory/runs" && r.URL.Query().Get("operationId") != "" {
					handler.ServeHTTP(w, r)
					receiptRead.Store(true)
					return
				}
				if mode == "cancel" && r.Method == http.MethodGet && r.URL.Path == "/api/inventory/targets/sub2api" &&
					receiptRead.Load() && closingStatusReads.CompareAndSwap(0, 1) {
					state, err := s.replenish.Status("sub2api")
					if err != nil || !state.Running || state.LastRun == nil || state.LastRun.FinishedAt.IsZero() {
						t.Errorf("expected a completed receipt while its target lock is still held: %+v, %v", state, err)
					}
					handler.ServeHTTP(w, r)
					releaseFinish()
					return
				}
				if r.URL.Path == "/fixture/counts" {
					state, err := s.replenish.Status("sub2api")
					// The paced browser pauses its virtual timers while execute's
					// HTTP request is open. Await backend readiness on wall time.
					for n := 0; r.URL.Query().Get("wait") == "review" && n < 200 && err == nil &&
						(state.ActiveInspection == nil || state.ActiveInspection.ReviewProgress == nil); n++ {
						select {
						case <-r.Context().Done():
							return
						case <-time.After(10 * time.Millisecond):
						}
						state, err = s.replenish.Status("sub2api")
					}
					if err != nil {
						t.Error(err)
					}
					selection, err := s.replenish.AutomaticTarget()
					if err != nil {
						t.Error(err)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"mode": mode, "running": state.Running, "active": state.ActiveInspection, "last": state.LastRun,
						"creates": creates.Load(), "deletes": deletes.Load(), "target": selection.Target, "applies": applies.Load(), "rejected": rejected.Load()})
					return
				}
				handler.ServeHTTP(w, r)
			}), frontendBrowserVirtualBudgetMS, realTime)
			runs, total, err := s.replenish.Runs("sub2api", "", 1, 10)
			if err != nil || total != 1 || len(runs) != 1 || runs[0].Action != "execute" || runs[0].FinishedAt.IsZero() ||
				runs[0].Dispatched != 0 || runs[0].Accepted != 0 || lists.Load() != 1 || creates.Load() != 0 || deletes.Load() != 0 {
				t.Fatalf("%s: runs=%+v lists=%d creates=%d deletes=%d err=%v", mode, runs, lists.Load(), creates.Load(), deletes.Load(), err)
			}
			if mode == "cancel" && closingStatusReads.Load() != 1 {
				t.Fatal("browser did not read the completed operation while its target was still running")
			}
			if mode == "switch" && (applies.Load() != 2 || rejected.Load() != 1 || s.poolMonitor.Target != "cpa") {
				t.Fatal("busy switch was not rejected before the drained switch applied", applies.Load(), rejected.Load(), s.poolMonitor.Target)
			}
			if mode == "cancel" && applies.Load() != 0 {
				t.Fatal("canceling a manual operation changed the policy")
			}
			got, err := s.inventory.Get(t.Context(), item.ID)
			if err != nil || got.State != "available" || got.Revision != item.Revision {
				t.Fatalf("%s claimed material during review: %+v, %v", mode, got, err)
			}
		})
	}
}
