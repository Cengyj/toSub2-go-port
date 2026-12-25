package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/modelprobe"
)

func TestAccountQualityAPIRepairRequiresReadableSettings(t *testing.T) {
	s, calls := qualityAPIFixture(t, nil)
	const path = "/api/account-quality/settings"
	original, err := s.quality.Service.Settings()
	if err != nil {
		t.Fatal(err)
	}
	update := original
	update.CooldownSeconds = 0
	update.Enabled = true
	update.Model = "synthetic-model"
	dir := filepath.Join(s.cfg.OutputRoot, "account-quality")
	// The initial policy is still the known disabled default, but this
	// process cannot create a private temp file in the displaced directory.
	if err := os.Rename(dir, dir+".held"); err != nil {
		t.Fatal(err)
	}
	put := func(value accountquality.Settings) *httptest.ResponseRecorder {
		t.Helper()
		return accountInsightAPIRequest(s, http.MethodPut, path, accountInsightJSON(t, value))
	}
	failure := put(update)
	if failure.Code != 503 || !bytes.Contains(failure.Body.Bytes(), []byte(`"settingsAvailable":false`)) {
		t.Fatalf("first failed write not reported: %d", failure.Code)
	}
	if err := os.Rename(dir+".held", dir); err != nil {
		t.Fatal(err)
	}
	check := func(canResave bool) {
		t.Helper()
		w := accountInsightAPIRequest(s, http.MethodGet, path, "")
		var data struct {
			Settings                     accountquality.Settings
			SettingsAvailable, CanResave *bool
		}
		if w.Code != 503 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.SettingsAvailable == nil || *data.SettingsAvailable ||
			data.CanResave == nil || *data.CanResave != canResave || data.Settings.Revision != original.Revision || data.Settings.PersistenceWarning == "" ||
			s.quality.Service.Status().SettingsAvailable {
			t.Fatalf("unsafe editor recovery (want %t): %d", canResave, w.Code)
		}
	}
	check(true)
	bad := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(bad, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	if w := put(update); w.Code != 503 {
		t.Fatal("invalid policy was replaced", w.Code)
	}
	if raw, err := os.ReadFile(bad); err != nil || string(raw) != "{}" {
		t.Fatal("unverified bytes changed", err)
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	check(true)
	if w := put(update); w.Code != 200 {
		t.Fatal("explicit recovery failed", w.Code)
	}
	got, err := accountquality.ReadSettings(s.cfg.OutputRoot)
	update.Revision++
	if err != nil || got != update || !s.quality.Service.Status().SettingsAvailable || calls.Load() != 0 {
		t.Fatal("recovery not committed or started a probe", err)
	}
}

func TestQualityAdmissionReleasesRecycleFenceBeforeResponse(t *testing.T) {
	s, _ := qualityAPIFixture(t, nil)
	// A missing model is a local rejection. Even an unresponsive client
	// must not hold up unrelated recycle requests after the decision.
	for _, tc := range []struct{ path, body string }{
		{"/api/account-quality/refresh", accountInsightJSON(t, selectedObservationRequest("normal-10"))},
		{"/api/account-quality/manual", accountInsightJSON(t, map[string]any{"id": "normal-10", "requestId": "0123456789abcdef0123456789abcdef", "task": modelprobe.PelicanTask, "accountVersion": "normal-10-row", "authorizationRevision": "r1"})},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			r.Host = "127.0.0.1"
			r.Header.Set("X-Console-Token", s.token)
			checked := false
			w := &poolPolicyResponseProbe{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
				select {
				case s.trashActionGate <- struct{}{}:
					<-s.trashActionGate
					checked = true
				default:
					t.Error("quality response still holds the recycle admission fence")
				}
			}}
			s.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusBadRequest || !checked {
				t.Errorf("expected completed admission refusal: %d", w.Code)
			}
		})
	}
}
