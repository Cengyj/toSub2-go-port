//go:build darwin || linux

package console

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

// Measure the same two disabled policies before and after the single-file
// migration. Setup, migration and fsync are outside the measured GET path.
// Run each sub-benchmark in its own process for independent peak RSS figures.
func BenchmarkUnifiedMonitorSavedRead(b *testing.B) {
	for _, mode := range []string{"legacy", "unified"} {
		b.Run(mode, func(b *testing.B) {
			s := localReadConsole(b, 0, 0)
			dir := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1")
			for _, target := range []string{"sub2api", "cpa"} {
				p := replenish.DefaultPolicy()
				p.Revision, p.ConfigRevision = 1, "private-version"
				data, err := json.Marshal(map[string]any{"Schema": 2, "Policy": p})
				if err != nil {
					b.Fatal(err)
				}
				if err := privatefile.Write(b.Context(), filepath.Join(dir, target, "policy.json"), data); err != nil {
					b.Fatal(err)
				}
			}
			if err := privatefile.Write(b.Context(), filepath.Join(dir, "automatic-target.json"), []byte(`{"schema":1,"target":"cpa","revision":1}`)); err != nil {
				b.Fatal(err)
			}
			if mode == "unified" {
				s.poolMonitorMu.Lock()
				p := s.poolMonitor.clone()
				if err := s.snapshotLegacyInventory(&p); err != nil {
					b.Fatal(err)
				}
				p.Mode = "accounts"
				p.Revision++
				if err := s.writePoolMonitor(b.Context(), p, false); err != nil {
					b.Fatal(err)
				}
				s.poolMonitor = p
				s.publishPoolSnapshotLocked()
				if err := s.applyPoolMonitorLocked(); err != nil {
					b.Fatal(err)
				}
				s.poolMonitorMu.Unlock()
			}
			measureMonitorRead(b, s, "/api/pool-monitor")
		})
	}
}
