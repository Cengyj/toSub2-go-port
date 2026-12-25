package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// This uses the unchanged five-minute production interval, not a shorter test
// clock. The second repair check deliberately remains pending until service
// shutdown, proving that shutdown cancels in-flight monitoring as well.
func TestConsoleDefaultFiveMinuteMonitorAndInflightShutdown(t *testing.T) {
	if os.Getenv("TOSUB2_LONG_MONITOR_TEST") != "1" {
		t.Skip("set TOSUB2_LONG_MONITOR_TEST=1 for the actual five-minute monitor lifecycle")
	}
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	requests := make(chan time.Time, 4)
	canceled := make(chan struct{}, 1)
	var count, observations atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || r.Header.Get("x-api-key") != testSub2Key {
			t.Error("monitor request did not match the authenticated error-account contract")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		switch r.URL.Query().Get("status") {
		case "":
			if count.Load() != 1 || observations.Add(1) != 1 {
				t.Error("unexpected inventory observation")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, scopedEmptyAccounts)
			return
		case "error":
		default:
			t.Error("monitor changed the repair filter")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		n := count.Add(1)
		select {
		case requests <- time.Now():
		default:
		}
		if n == 1 {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, scopedEmptyAccounts)
			return
		}
		<-r.Context().Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
	}))
	defer remote.Close()
	cfg := lifecycleConfig(t)
	seedConsolePolicy(t, cfg, func(request consoleFixtureRequest) {
		request.applySub2(t, map[string]any{"baseUrl": remote.URL, "adminApiKey": testSub2Key})
		request.enableSub2Inspection(t)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- runConsole(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), func() { close(ready) })
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("console could not start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("console startup timeout")
	}
	var first time.Time
	select {
	case first = <-requests:
	case <-time.After(10 * time.Second):
		t.Fatal("monitor did not perform its startup check")
	}
	request := fixtureConsoleHTTP(t, cfg)
	state := fixturePoolState(t, request(http.MethodGet, "/api/pool-monitor", nil, http.StatusOK))
	if !state.Enabled || state.Target != "sub2api" || state.InventoryPolicies[state.Target].IntervalMinutes != 5 {
		t.Fatal("startup failed to restore the five-minute Sub2API monitor")
	}
	select {
	case second := <-requests:
		interval := second.Sub(first)
		if interval < 5*time.Minute || interval > 5*time.Minute+30*time.Second {
			t.Fatalf("default monitor repeated after %v, expected five minutes", interval)
		}
		t.Logf("observed production monitor interval: %v", interval)
	case <-ctx.Done():
		t.Fatal("default five-minute monitor did not repeat")
	}
	cancel()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown left the monitor HTTP request running")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("monitor shutdown failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("console did not finish shutdown")
	}
	if count.Load() != 2 || observations.Load() != 1 {
		t.Fatal("monitor started an unexpected overlapping request")
	}
	metadata, err := os.ReadFile(filepath.Join(cfg.OutputRoot, "job-meta.json"))
	if err != nil || !json.Valid(metadata) {
		t.Fatal("console did not save valid metadata during monitor shutdown")
	}
}
