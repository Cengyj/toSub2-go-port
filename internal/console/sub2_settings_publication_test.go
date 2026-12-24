package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/settings"
)

// Fail only the private readback after a successful replacement. The next
// browser can read the file but must not confuse it with a durability receipt.
type failSub2Readback struct {
	credentials.StateProtector
	failAfterSeal atomic.Bool
	failNextRead  atomic.Bool
}

func (p *failSub2Readback) SealContext(ctx context.Context, identity string, plain, aad []byte) ([]byte, error) {
	sealed, err := p.StateProtector.SealContext(ctx, identity, plain, aad)
	if err == nil && p.failAfterSeal.Swap(false) {
		p.failNextRead.Store(true)
	}
	return sealed, err
}
func (p *failSub2Readback) OpenContext(ctx context.Context, identity string, sealed, aad []byte) ([]byte, error) {
	if p.failNextRead.Swap(false) {
		return nil, errors.New("synthetic readback failure")
	}
	return p.StateProtector.OpenContext(ctx, identity, sealed, aad)
}

func TestSub2SettingsPrivateReadReportsPendingPublication(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	p := &failSub2Readback{StateProtector: protector}
	root := t.TempDir()
	s.integrationSettings = settings.New(root, p)
	const endpoint = "/api/integration-settings/sub2api"
	file := filepath.Join(root, "console-settings", "sub2api.json")
	config := map[string]any{"baseUrl": "https://local.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}, "priority": "0"}
	saveSub2UploadSettings(t, s.integrationSettings, 0, config)
	if w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": 1}, s.token); w.Code != 200 {
		t.Fatal("seed runtime", w.Code)
	}
	read := func(revision int, applied, pending, repair bool) {
		t.Helper()
		w := frontendRequest(s, http.MethodGet, endpoint, nil, s.token)
		var data struct {
			Revision                                                int
			Applied, Verified, VerificationRequired, RepairRequired bool
			Config                                                  json.RawMessage
		}
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Revision != revision || data.Applied != applied || data.Verified || data.VerificationRequired != pending || data.RepairRequired != repair || (revision == 0) != (string(data.Config) == "null") {
			t.Fatalf("unexpected private read HTTP %d, revision=%d applied=%v verified=%v pending=%v repair=%v", w.Code, data.Revision, data.Applied, data.Verified, data.VerificationRequired, data.RepairRequired)
		}
	}
	read(1, true, false, false)
	old, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	p.failAfterSeal.Store(true)
	w := frontendRequest(s, http.MethodPut, endpoint, map[string]any{"revision": 1, "config": config}, s.token)
	if w.Code != 503 || !bytes.Contains(w.Body.Bytes(), []byte("SETTINGS_UNCERTAIN")) || bytes.Contains(w.Body.Bytes(), []byte(fixtureScopedKey)) {
		t.Fatal("missing synthetic publication failure", w.Code)
	}
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	read(2, false, true, false)
	read(2, false, true, false)
	if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
		t.Fatal("recovery read rewrote the stored generation")
	}
	if _, release, err := s.integrationSettings.HoldRevision(t.Context(), settings.Sub2API, 2); !errors.Is(err, settings.ErrUncertain) || release != nil {
		t.Fatal("a GET authorized the pending revision", err)
	}
	denied := postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"config": config, "ids": []string{"synthetic"}}, sub2TestHeader, "2")
	var refusal struct {
		Code, Outcome string
		Uncertain     *bool
	}
	if json.Unmarshal(denied.Body.Bytes(), &refusal) != nil || denied.Code != 503 || refusal.Code != "SETTINGS_UNCERTAIN" || refusal.Outcome != "failed" || refusal.Uncertain == nil || *refusal.Uncertain {
		t.Fatal("settings uncertainty changed the rejected operation's outcome", denied.Code)
	}
	if w := frontendRequest(s, http.MethodPost, endpoint+"/confirm", map[string]any{"revision": 2}, s.token); w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(`"verified":true`)) {
		t.Fatal("confirmation rejected", w.Code)
	}
	read(2, true, false, false)
	if err := privatefile.Write(t.Context(), file, old); err != nil {
		t.Fatal(err)
	}
	read(1, false, false, true)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	read(0, false, false, true)
	if w := frontendRequest(s, http.MethodPut, endpoint, map[string]any{"revision": 0, "config": config}, s.token); w.Code != 200 {
		t.Fatal("explicit repair rejected", w.Code)
	}
	read(1, true, false, false)
}
