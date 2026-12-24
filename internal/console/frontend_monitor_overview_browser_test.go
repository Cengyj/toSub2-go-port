package console

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/sub2api"
)

// No workers or remote adapters. All reads below pass through production
// authentication, configuration readers and redaction.
func TestFrontendMonitorOverviewInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "monitor-overview.jsx")
	for _, width := range []int{1440, 390, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			s := localReadConsole(t, 17, 0)
			s.cfg.Host = "127.0.0.1"
			protector, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.monitorVault = &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
			s.initializeIntegrationSettings()
			when := time.Date(2026, 1, 1, 1, 2, 3, 0, time.UTC)
			s.cpaMonitor.lastCheckAt = &when
			s.cpaMonitor.lastResult = cpaMonitorSummary{Checked: 27, Ineligible: 2}
			s.monitor.State.LastCheckAt = &when
			s.monitor.State.LastResult = &sub2api.MonitorSummary{Checked: 13, Ineligible: 3}
			var reads, cpa, sub2, all, policies, writes atomic.Int32
			handler := s.Handler()
			inventoryBrowserScenario(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 390], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					t.Error("unexpected write while browsing", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				switch r.URL.Path {
				case "/api/pool-monitor":
					reads.Add(1)
				case "/api/pool-monitor/runs":
					switch r.URL.Query().Get("target") {
					case "cpa":
						cpa.Add(1)
					case "sub2api":
						sub2.Add(1)
					case "":
						all.Add(1)
					default:
						t.Error("unknown history target", r.URL.Query().Get("target"))
					}
				case "/api/inventory/targets/cpa", "/api/inventory/targets/sub2api":
					policies.Add(1)
				case "/api/inventory/items", "/api/inventory/run-summary", "/api/inventory/automatic-target":
					t.Error("unified monitor opened an unrelated or duplicate read", r.URL.Path)
				}
				handler.ServeHTTP(w, r)
			}))
			if reads.Load() == 0 || cpa.Load() == 0 || sub2.Load() < 2 || all.Load() == 0 || policies.Load() < 2 || writes.Load() != 0 {
				t.Fatalf("status=%d history CPA=%d Sub2=%d all=%d policies=%d writes=%d", reads.Load(), cpa.Load(), sub2.Load(), all.Load(), policies.Load(), writes.Load())
			}
			t.Logf("GET monitor=%d history CPA=%d Sub2=%d all=%d policies=%d writes=%d", reads.Load(), cpa.Load(), sub2.Load(), all.Load(), policies.Load(), writes.Load())
		})
	}
}
