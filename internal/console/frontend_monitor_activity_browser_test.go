package console

import (
	"fmt"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/replenish"
)

func TestFrontendMonitorActivityInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "monitor-activity.jsx")
	for _, width := range []int{1440, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			// A full page of newer previews hides all cleanup operations before filtering.
			s := localReadConsole(t, 17, 0)
			s.cfg.Host = "127.0.0.1"
			protector, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.monitorVault = &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
			s.initializeIntegrationSettings()
			for i := range 17 {
				target := "sub2api"
				if i == 16 {
					target = "cpa"
				}
				at := time.Unix(1699999900+int64(i), 0).UTC()
				run := replenish.Run{Schema: 1, Target: target, OperationID: fmt.Sprintf("cleanup-seed-%02d", i),
					Action: "cleanup", At: at, FinishedAt: at.Add(time.Second), Code: "cleanup_complete", Planned: 1, CleanupDispatched: 1, Cleaned: 1}
				writeSafetyDocument(t, filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", target, "runs", run.OperationID+".json"), run)
			}
			handler := s.Handler()
			var secondPageReads atomic.Int32
			inventoryBrowserScenario(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 320], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("filter sent a write", r.URL.Path)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if q := r.URL.Query(); r.URL.Path == "/api/pool-monitor/runs" && q.Get("target") == "sub2api" && q.Get("activity") == "cleanup" && q.Get("page") == "2" {
					secondPageReads.Add(1)
				}
				handler.ServeHTTP(w, r)
			}))
			if secondPageReads.Load() < 2 {
				t.Fatal("refresh lost filtered page")
			}
		})
	}
}
