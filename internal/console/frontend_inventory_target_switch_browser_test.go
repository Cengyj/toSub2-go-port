package console

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

func testPolicySwitchDuringInspection(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-target-switch.jsx")
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "target-switch")
	var lists, writes, poolReads, switches, rejected, otherCommands atomic.Int32
	entered, drain := make(chan struct{}), make(chan struct{})
	var canceled atomic.Bool
	releaseDrain := sync.OnceFunc(func() { close(drain) })
	defer releaseDrain()
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("unexpected target authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts" {
			if lists.Add(1) == 1 {
				close(entered)
				select {
				case <-r.Context().Done():
					canceled.Store(true)
					return
				case <-drain:
				}
				// Complete this original read without claiming inventory.
				// Browsing or a rejected save must not cancel the request.
				http.Error(w, "synthetic observation unavailable", http.StatusServiceUnavailable)
				return
			}
			// The independent replenishment stage must see the same missing
			// observation evidence; it must not claim the waiting credential.
			http.Error(w, "synthetic observation unavailable", http.StatusServiceUnavailable)
			return
		}
		writes.Add(1)
		t.Error("unexpected request to old target", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer sub.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: sub.URL, APIKey: fixtureScopedKey}, false, true); err != nil {
		t.Fatal(err)
	}
	p := replenish.DefaultPolicy()
	p.Enabled, p.CleanupEnabled, p.TargetCount, p.CooldownMinutes = true, true, 1, 0
	p.ConfigRevision = s.inventoryConnection("sub2api").Revision
	if reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/sub2api/policy", p, "test"); reply.Code != http.StatusOK {
		t.Fatal("could not enable inspection and replenishment", reply.Code)
	}
	if reply := frontendRequest(s, http.MethodPut, inventoryAutomaticTargetPath, map[string]any{"target": "sub2api", "revision": 0}, "test"); reply.Code != http.StatusOK {
		t.Fatal("could not select the starting target", reply.Code)
	}
	s.initializePoolMonitor()
	seed := pipelinePoolPolicyBody(t, s, "sub2api", true)
	activePolicy := seed["inventoryPolicy"].(replenish.Policy)
	activePolicy.Enabled, activePolicy.CleanupEnabled, activePolicy.TargetCount, activePolicy.CooldownMinutes = true, true, 1, 0
	seed["inventoryPolicy"] = activePolicy
	applyUnifiedPool(t, s, seed)
	originalPolicy, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer func() {
		cancel()
		closeCtx, end := context.WithTimeout(context.Background(), 10*time.Second)
		defer end()
		if err := s.replenish.Close(closeCtx); err != nil {
			t.Error(err)
		}
	}()
	s.StartInventory(ctx)
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("scheduler did not enter the old target list request")
	}
	state, err := s.replenish.Status("sub2api")
	if err != nil || state.ActiveInspection == nil || state.ActiveInspection.OperationID == "" {
		t.Fatal("original scheduled operation missing", err)
	}
	originalID := state.ActiveInspection.OperationID
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" && r.URL.Query().Get("drain") == "1" {
			releaseDrain()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/fixture/counts" {
			state, err := s.replenish.Status("sub2api")
			if err != nil {
				t.Error(err)
			}
			selection, err := s.replenish.AutomaticTarget()
			if err != nil {
				t.Error(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"operationId": originalID, "active": state.ActiveInspection, "last": state.LastRun,
				"running": state.Running, "target": selection.Target, "canceled": canceled.Load(), "attempts": switches.Load(), "rejected": rejected.Load()})
			return
		}
		switch {
		case r.URL.Path == "/api/pool-monitor" && r.Method == http.MethodGet:
			poolReads.Add(1)
		case r.URL.Path == "/api/pool-monitor" && r.Method == http.MethodPost:
			switches.Add(1)
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			if reply.Code == http.StatusConflict {
				var refusal struct{ Code string }
				if json.Unmarshal(reply.Body.Bytes(), &refusal) != nil || refusal.Code != "busy" {
					t.Error("running save was rejected for a reason other than busy", reply.Body.String())
				}
				currentPolicy, readErr := os.ReadFile(s.poolMonitorFile())
				if readErr != nil || !bytes.Equal(originalPolicy, currentPolicy) {
					t.Error("busy refusal changed the original policy", readErr)
				}
				rejected.Add(1)
			}
			for key, values := range reply.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(reply.Code)
			_, _ = w.Write(reply.Body.Bytes())
			return
		case strings.HasPrefix(r.URL.Path, "/api/inventory/") && r.Method != http.MethodGet:
			otherCommands.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	if canceled.Load() || lists.Load() != 2 || writes.Load() != 0 || poolReads.Load() < 2 || switches.Load() != 2 || rejected.Load() != 1 || otherCommands.Load() != 0 {
		t.Fatalf("Sub2API canceled=%t lists=%d other requests=%d, console reads=%d switches=%d rejected=%d other commands=%d", canceled.Load(), lists.Load(), writes.Load(), poolReads.Load(), switches.Load(), rejected.Load(), otherCommands.Load())
	}
	runs, total, err := s.replenish.Runs("sub2api", "", 1, 5)
	if err != nil || total != 1 || len(runs) != 1 {
		t.Fatal("old operation receipt missing", total, err)
	}
	run := runs[0]
	if run.OperationID != originalID || run.Code == "automatic_target_changed" || run.Code == "canceled" || run.FinishedAt.IsZero() ||
		run.Dispatched != 0 || run.CleanupDispatched != 0 || run.CleanupStage == nil || run.ReplenishStage == nil {
		t.Fatal("original operation was canceled, replayed or dispatched by a policy switch", run)
	}
	current, err := s.inventory.Get(ctx, item.ID)
	if err != nil || current.Revision != item.Revision || current.State != "available" {
		t.Fatal("switch claimed the queued local credential", current.State, err)
	}
}
