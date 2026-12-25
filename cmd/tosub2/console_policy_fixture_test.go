package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/console"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/store"
)

type consoleFixtureRequest func(method, path string, body any, want int, headers ...http.Header) []byte

func fixtureConsoleHTTP(t *testing.T, cfg config.Config) consoleFixtureRequest {
	t.Helper()
	base := "http://" + cfg.Addr()
	client := &http.Client{Timeout: 20 * time.Second}
	return func(method, path string, body any, want int, headers ...http.Header) []byte {
		t.Helper()
		var data []byte
		if body != nil {
			var err error
			data, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(t.Context(), method, base+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Console-Token", cfg.StartupToken)
		req.Header.Set("Origin", base)
		req.Header.Set("Content-Type", "application/json")
		for _, fields := range headers {
			for key, values := range fields {
				for _, value := range values {
					req.Header.Add(key, value)
				}
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err = io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("local %s %s: status=%d want=%d cache=%q err=%v", method, path, resp.StatusCode, want, resp.Header.Get("Cache-Control"), err)
		}
		return data
	}
}

func (request consoleFixtureRequest) applySub2(t *testing.T, cfg map[string]any) int64 {
	t.Helper()
	const path = "/api/integration-settings/sub2api"
	var prior struct{ Revision int64 }
	if json.Unmarshal(request(http.MethodGet, path, nil, http.StatusOK), &prior) != nil {
		t.Fatal("could not read Sub2API settings revision")
	}
	var saved struct {
		Revision int64
		Verified bool
	}
	if json.Unmarshal(request(http.MethodPut, path, map[string]any{"revision": prior.Revision, "config": cfg}, http.StatusOK), &saved) != nil ||
		!saved.Verified || saved.Revision != prior.Revision+1 {
		t.Fatal("Sub2API settings save was not verified")
	}
	request(http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": saved.Revision}, http.StatusOK)
	return saved.Revision
}

type fixturePoolView struct {
	Version, EditorVersion int
	Revision, CPARevision  int64
	Enabled                bool
	Target                 string
	AutomationPolicies     map[string]map[string]any
	InventoryPolicies      map[string]replenish.Policy
	Pipeline               struct {
		Revision                 uint64
		SaveBlocked, NeedsReview bool
		MaintenanceOperationID   string
		RepairSummary            struct{ Started, Checked, Ineligible, Failed int }
		Children                 []json.RawMessage
	}
}

func fixturePoolState(t *testing.T, data []byte) fixturePoolView {
	t.Helper()
	var view fixturePoolView
	if json.Unmarshal(data, &view) != nil || view.Version != 3 || view.EditorVersion != 3 ||
		len(view.AutomationPolicies) != 2 || len(view.InventoryPolicies) != 2 {
		t.Fatal("the console did not return both complete v3 policies")
	}
	return view
}

func (view fixturePoolView) draft(target string, enabled bool) map[string]any {
	body := map[string]any{"version": 3, "revision": view.Revision, "target": target, "enabled": enabled,
		"inventoryPolicy": view.InventoryPolicies[target], "automationPolicy": view.AutomationPolicies[target]}
	if target == "cpa" {
		body["cpaRevision"] = view.CPARevision
	}
	return body
}

func (view fixturePoolView) check() map[string]any {
	return map[string]any{"revision": view.Revision, "target": view.Target, "configRevision": view.InventoryPolicies[view.Target].ConfigRevision,
		"pipelineRevision": view.Pipeline.Revision}
}

func (request consoleFixtureRequest) enableSub2Inspection(t *testing.T) fixturePoolView {
	t.Helper()
	const path = "/api/pool-monitor"
	view := fixturePoolState(t, request(http.MethodGet, path, nil, http.StatusOK))
	if view.Enabled || view.InventoryPolicies["sub2api"].IntervalMinutes != 5 {
		t.Fatal("a new pool must start paused at the default five-minute interval")
	}
	view.AutomationPolicies["sub2api"]["autoReloginEnabled"] = true
	saved := fixturePoolState(t, request(http.MethodPost, path, view.draft("sub2api", true), http.StatusOK))
	if !saved.Enabled || saved.Target != "sub2api" || saved.Revision != view.Revision+1 ||
		saved.AutomationPolicies["sub2api"]["autoReloginEnabled"] != true || saved.InventoryPolicies["sub2api"].ConfigRevision == "" {
		t.Fatal("Sub2API inspection did not bind the selected connection and policy")
	}
	return saved
}

// Use the normal HTTP settings transactions without starting the scheduler.
// The next runConsole call must read the saved authority on its first pass.
func seedConsolePolicy(t *testing.T, cfg config.Config, configure func(consoleFixtureRequest)) {
	t.Helper()
	st, err := store.New(cfg.OutputRoot)
	if err != nil {
		t.Fatal(err)
	}
	manager := jobs.NewManager(t.Context(), 1, st, nil)
	defer manager.Shutdown(context.Background())
	local := httptest.NewUnstartedServer(nil)
	address := local.Listener.Addr().(*net.TCPAddr)
	cfg.Host, cfg.Port = address.IP.String(), address.Port
	app := console.NewServer(cfg, manager, staticFiles, nil, lifecycleVault(t, cfg))
	defer app.Close()
	local.Config.Handler = app.Handler()
	local.Start()
	defer local.Close()
	configure(fixtureConsoleHTTP(t, cfg))
}
