package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/replenish"
)

func TestFrontendMonitorClearInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "monitor-clear.jsx")
	for _, width := range []int{1440, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			s := localReadConsole(t, 16, 0)
			ended := historyEndedWait()
			ended.Configuration.Policy = replenish.DefaultPolicy()
			ended.NeedsReview = true
			child := &ended.Children[0]
			child.Code, child.State.Code = "recovery_pending", "recovery_pending"
			child.State.Settled, child.State.NeedsReview = false, true
			child.State.OperationAt, child.State.OAuthResultID = ended.StartedAt, "synthetic-attempt"
			ended.updateRepairCounts()
			writePoolHistoryCycle(t, s, ended)
			s.cfg.Host = "127.0.0.1"
			protector, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.monitorVault = &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
			s.initializeIntegrationSettings()
			handler := s.Handler()
			var writes atomic.Int32
			inventoryBrowserScenario(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 320], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					// The two synthetic exact reads cannot change the paginated
					// archive fixture or conceal a new write.
					id := r.URL.Query().Get("operationId")
					if r.URL.Path == "/api/pool-monitor/runs" && (id == "probe-no-backup" || id == "probe-with-backup") {
						w.Header().Set("Content-Type", "application/json")
						if err := json.NewEncoder(w).Encode(map[string]any{"total": 1, "items": []any{frontendProbeReceipt(id, id == "probe-with-backup")}}); err != nil {
							t.Error(err)
						}
						return
					}
					handler.ServeHTTP(w, r)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != clearHistoryPath {
					t.Error("unexpected write", r.URL.Path)
					w.WriteHeader(405)
					return
				}
				n := writes.Add(1)
				if n == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(409)
					fmt.Fprint(w, `{"error":"巡检记录正在更新，请刷新后重新确认。"}`)
					return
				}
				if n == 2 {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, `{"target":"sub2api","cleared":17,"retained":0,"uncertain":true}`)
					return
				}
				out := httptest.NewRecorder()
				handler.ServeHTTP(out, r)
				if out.Code != 200 {
					t.Error("clear failed", out.Code)
				}
				if width == 320 { // commit succeeded, then the response body was lost
					w.WriteHeader(200)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write(out.Body.Bytes())
			}))
			if writes.Load() != 3 {
				t.Fatal("cancel, duplicate click or retry changed request count", writes.Load())
			}
			assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
			assertArchivePage(t, s, "/api/pool-monitor/runs?operationId=local-00000000", 1, "local-00000000")
			assertArchivePage(t, s, "/api/pool-monitor/runs?operationId=ended-repair", 1, ended.ID)
		})
	}
}
