package console

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/sub2api"
)

// This production-App fixture controls only the browser transport's pipeline
// observation and resolution receipt, including a lost response after commit.
// It verifies confirmation scope and read-only recovery, not backend execution;
// the actual resolution transaction has separate backend tests.
func TestFrontendMonitorConfirmationInBrowser(t *testing.T) {
	testFrontendMonitorReadOnlyRecoveryBrowser(t, "monitor-confirmation.jsx")
}

func TestFrontendMonitorManualWaitingRecoveryInBrowser(t *testing.T) {
	testFrontendMonitorReadOnlyRecoveryBrowser(t, "monitor-manual-wait.jsx")
}

func testFrontendMonitorReadOnlyRecoveryBrowser(t *testing.T, entry string) {
	t.Helper()
	assets := inventoryBrowserAssets(t, entry)
	for _, width := range []int{1440, 390, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			var remoteCalls, mutations atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				remoteCalls.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer remote.Close()
			if err := s.configureMonitor(sub2api.Config{BaseURL: remote.URL, APIKey: fixtureScopedKey}, false, true); err != nil {
				t.Fatal(err)
			}
			saveCPAFixture(t, s, remote.URL)
			s.initializePoolMonitor()
			applyUnifiedPool(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
			before, err := os.ReadFile(s.poolMonitorFile())
			if err != nil {
				t.Fatal(err)
			}
			handler := s.Handler()
			inventoryBrowserScenarioWithBudget(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 390], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					mutations.Add(1)
					t.Error("confirmation fixture reached an uncontrolled mutation", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				handler.ServeHTTP(w, r)
			}), 35000)
			after, err := os.ReadFile(s.poolMonitorFile())
			if err != nil || !bytes.Equal(before, after) || mutations.Load() != 0 || remoteCalls.Load() != 0 {
				t.Fatalf("confirmation changed unrelated configuration or execution: changed=%t local_mutations=%d upstream=%d err=%v", !bytes.Equal(before, after), mutations.Load(), remoteCalls.Load(), err)
			}
		})
	}
}
