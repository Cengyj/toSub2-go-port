package console

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

// Exercise production navigation and focus in a real, isolated browser. Only
// the read-only filter may use POST. No account command is admitted here.
func TestFrontendAccountVisibilityInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "account-visibility.jsx")
	for _, width := range []int{320, 390, 1280, 1440} {
		for _, theme := range []string{"light", "dark"} {
			t.Run(fmt.Sprintf("%d/%s", width, theme), func(t *testing.T) {
				s := localReadConsole(t, 0, 45)
				protector, err := credentials.NewMemoryStateProtector()
				if err != nil {
					t.Fatal(err)
				}
				s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
				savedPolicy, err := os.ReadFile(s.poolMonitorFile())
				if err != nil {
					t.Fatal(err)
				}
				handler := s.Handler()
				reads := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					path := r.URL.Path
					allowed := false
					switch path {
					case "/api/bootstrap", "/api/account-directory", "/api/account-directory/summary",
						"/api/pool-monitor", "/api/inventory/targets/sub2api", "/api/inventory/targets/cpa", "/api/maintenance",
						"/api/account-insights/settings", "/api/account-insights/status", "/api/account-insights",
						"/api/account-quality/settings", "/api/account-quality", "/api/account-trash/settings",
						"/api/sub2api/monitor", "/api/cpa/settings", "/api/integration-settings/sms",
						"/api/integration-settings/mail", "/api/integration-settings/proxy", "/api/integration-settings/sub2api":
						allowed = r.Method == http.MethodGet
					case "/api/account-directory/query":
						allowed = r.Method == http.MethodPost && r.URL.RawQuery == ""
					default:
						allowed = r.Method == http.MethodGet && strings.HasPrefix(path, "/api/jobs/scale-") && strings.HasSuffix(path, "/logs")
					}
					if !allowed {
						t.Errorf("unexpected request outside read-only fixture: %s %s", r.Method, path)
						http.NotFound(w, r)
						return
					}
					handler.ServeHTTP(w, r)
				})
				inventoryBrowserScenarioWithBudget(t, assets, width, theme, reads, 35000)
				if len(s.jobs.List()) != 45 || len(s.jobs.ListTrash()) != 0 {
					t.Fatal("read-only test mutated account membership")
				}
				if current, err := os.ReadFile(s.poolMonitorFile()); err != nil || !bytes.Equal(current, savedPolicy) {
					t.Fatal("read-only test changed the monitor policy", err)
				}
			})
		}
	}
}
