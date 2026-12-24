package console

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/store"
)

// The fixture has no running scheduler. Only these two local commands can
// reach the handler, each once, on the isolated set of 45 synthetic records.
func TestFrontendAccountReturnInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "account-return.jsx")
	for _, width := range []int{320, 390, 1280, 1440} {
		for _, theme := range []string{"light", "dark"} {
			t.Run(fmt.Sprintf("%d/%s", width, theme), func(t *testing.T) {
				s := localReadConsole(t, 20, 45)
				protector, err := credentials.NewMemoryStateProtector()
				if err != nil {
					t.Fatal(err)
				}
				s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
				savedMonitor, err := os.ReadFile(s.poolMonitorFile())
				if err != nil {
					t.Fatal(err)
				}
				handler := s.Handler()
				var mu sync.Mutex
				var documents [][]byte
				commands := []string{"/api/account-trash/move", "/api/account-trash/restore"}
				fixture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// The typed directory may carry an email filter in a POST.
					// It is a read, not one of the two acknowledged commands.
					if r.Method == http.MethodPost && r.URL.Path == "/api/account-directory/query" {
						handler.ServeHTTP(w, r)
						return
					}
					if r.Method == http.MethodGet {
						switch r.URL.Path {
						case "/api/bootstrap", "/api/account-directory", "/api/account-directory/summary", "/api/account-trash", "/api/account-trash/settings",
							"/api/account-insights/settings", "/api/account-insights/status", "/api/account-insights",
							"/api/account-quality/settings", "/api/account-quality", "/api/maintenance",
							"/api/inventory/targets/cpa", "/api/inventory/targets/sub2api",
							"/api/sub2api/monitor", "/api/pool-monitor", "/api/pool-monitor/runs", "/api/cpa/settings", "/api/integration-settings/sms",
							"/api/integration-settings/mail", "/api/integration-settings/proxy", "/api/integration-settings/sub2api":
							handler.ServeHTTP(w, r)
							return
						}
						t.Errorf("unexpected fixture read %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if r.Method != http.MethodPost || len(documents) >= len(commands) || r.URL.Path != commands[len(documents)] {
						t.Error("duplicate or unexpected command")
						w.WriteHeader(http.StatusConflict)
						return
					}
					result := httptest.NewRecorder()
					handler.ServeHTTP(result, r)
					raw, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "job-meta.json"))
					if err != nil || result.Code != http.StatusOK {
						t.Errorf("synthetic command %d was not committed, HTTP %d", len(documents), result.Code)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					documents = append(documents, raw)
					for k, v := range result.Header() {
						w.Header()[k] = v
					}
					w.WriteHeader(result.Code)
					_, _ = w.Write(result.Body.Bytes())
				})
				inventoryBrowserScenarioWithBudget(t, assets, width, theme, fixture, 55000)
				currentMonitor, err := os.ReadFile(s.poolMonitorFile())
				if err != nil || !bytes.Equal(savedMonitor, currentMonitor) {
					t.Fatal("browsing changed the saved monitor policy", err)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(documents) != 2 || len(s.jobs.List()) != 45 || len(s.jobs.ListTrash()) != 0 {
					t.Fatal("unexpected number of commands or lost membership", len(documents))
				}
				for i, data := range documents {
					restartBrowserDocument(t, data, 1-i)
				}
			})
		}
	}
}

// Restore a private copy of the document as it looked at each acknowledgement.
func restartBrowserDocument(t *testing.T, data []byte, archived int) {
	t.Helper()
	disk, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.WriteBytes(t.Context(), "job-meta.json", data); err != nil {
		t.Fatal(err)
	}
	m := jobs.NewManager(t.Context(), 1, disk, nil)
	m.SetCredentialStore(credentials.NewMemoryStore())
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal("cannot restore synthetic document", err)
	}
	defer func() {
		if err := m.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	active, trash := m.List(), m.ListTrash()
	if len(active) != 45-archived || len(trash) != archived {
		t.Fatal("restart lost active or retained records")
	}
	if archived == 1 {
		if len(trash[0].Jobs) != 1 || !trash[0].Jobs[0].RecoveryPaused || !trash[0].Jobs[0].AutoRepairSyncPaused {
			t.Fatal("restart lost retained history or pause flags")
		}
		active = append(active, trash[0].Jobs[0])
	}
	ids := make(map[string]bool)
	for _, j := range active {
		if ids[j.ID] || len(j.Logs) != 20 || j.Attempts != 0 || j.Status != jobs.StatusImported {
			t.Fatal("duplicate, changed or resumed record")
		}
		ids[j.ID] = true
	}
}
