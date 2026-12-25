package console

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/store"
)

func TestCPASettingsRestoredRevisionCannotWrap(t *testing.T) {
	const maxSafeInteger = 9_007_199_254_740_991
	s, _ := newMonitorTestServer(t)
	saveCPAFixture(t, s, "https://cpa.example.test")
	disk := &store.Store{Root: s.cfg.OutputRoot}
	var saved cpaStoredSettings
	if err := disk.ReadJSON(context.Background(), "cpa-settings.json", &saved); err != nil {
		t.Fatal(err)
	}
	saved.Revision = maxSafeInteger - 1
	if err := disk.WriteJSON(context.Background(), "cpa-settings.json", saved); err != nil {
		t.Fatal(err)
	}
	s.initializeCPA()
	request := map[string]any{"baseUrl": saved.BaseURL, "revision": int64(maxSafeInteger - 1), "priority": 7}
	w := frontendRequest(s, http.MethodPost, "/api/cpa/settings", request, "test")
	if w.Code != http.StatusOK || s.publicCPASettings()["revision"] != int64(maxSafeInteger) {
		t.Fatalf("last representable CPA revision was refused: status=%d", w.Code)
	}
	upload := httptest.NewRequest(http.MethodPost, "/api/cpa/upload", nil)
	upload.Header.Set(cpaRevisionHeader, "9007199254740991")
	if cfg, err := s.cpaUploadConfig(upload); err != nil || cfg.Priority != 7 || cfg.BaseURL != saved.BaseURL {
		t.Fatal("last saved revision could not be used by an upload", err)
	}
	path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	request["revision"], request["priority"] = int64(maxSafeInteger), 9
	w = frontendRequest(s, http.MethodPost, "/api/cpa/settings", request, "test")
	if w.Code != http.StatusConflict || s.publicCPASettings()["revision"] != int64(maxSafeInteger) || s.publicCPASettings()["priority"] != 7 {
		t.Fatalf("exhausted revision changed committed CPA settings: status=%d", w.Code)
	}
	request["revision"] = int64(maxSafeInteger + 1)
	if w = frontendRequest(s, http.MethodPost, "/api/cpa/settings", request, "test"); w.Code != http.StatusBadRequest {
		t.Fatalf("unsafe connection revision status=%d", w.Code)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected update changed durable CPA settings", err)
	}
	restored := &Server{cfg: s.cfg, monitorVault: s.monitorVault}
	restored.initializeCPA()
	cfg, err := restored.configuredCPA()
	if err != nil || cfg.BaseURL != saved.BaseURL || cfg.APIKey != "cpa-private-admin-canary" || cfg.Priority != 7 || restored.cpa.Revision != maxSafeInteger {
		t.Fatal("restart lost the last committed CPA configuration or credential reference", err)
	}
}
