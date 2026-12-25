//go:build darwin || linux

package console

import (
	"net/http"
	"testing"
)

// Commit both complete v3 drafts before measuring the selected target's GET.
// The master stays paused so the benchmark never requires a service key.
func BenchmarkUnifiedMonitorSavedRead(b *testing.B) {
	for _, target := range []string{"sub2api", "cpa"} {
		b.Run(target, func(b *testing.B) {
			s := localReadConsole(b, 0, 0)
			other := "sub2api"
			if target == other {
				other = "cpa"
			}
			for _, selected := range []string{other, target} {
				p := s.poolMonitor
				body := map[string]any{
					"version": 3, "revision": p.Revision, "target": selected, "enabled": false,
					"automationPolicy": p.AutomationPolicies[selected], "inventoryPolicy": p.InventoryPolicies[selected],
				}
				if selected == "cpa" {
					body["cpaRevision"] = s.cpa.Revision
				}
				if w := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token); w.Code != http.StatusOK {
					b.Fatal("cannot publish benchmark policy", selected, w.Code)
				}
			}
			measureMonitorRead(b, s, "/api/pool-monitor")
		})
	}
}
