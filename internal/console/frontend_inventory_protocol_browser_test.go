package console

import (
	"context"
	"embed"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

type inventoryBrowserVault struct {
	*lockedSMSVault
	*credentials.MemoryStateProtector
}

// The only external participant is a loopback Sub2API protocol fixture.
// Requests from React pass through the production Host/origin/auth checks,
// inventory API, protected material store, application gate and scheduler.
func TestFrontendInventoryProtocolInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-protocol.jsx")
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	vault := &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
	jm := jobs.NewManager(context.Background(), 1, st, slog.Default())
	jm.SetCredentialStore(vault)
	app := NewServer(config.Config{Host: "127.0.0.1", OutputRoot: st.Root, StartupToken: "synthetic"}, jm, embed.FS{}, slog.Default(), vault)
	t.Cleanup(app.Close)
	var mutex sync.Mutex
	var lists, creates, schedules, performance, bad, imports int
	setObservedQuota := func(row map[string]any, id, remaining int) {
		now := time.Now().UTC()
		stamp := strconv.FormatInt(now.UnixNano(), 10)
		row["id"], row["status"], row["schedulable"], row["last_used_at"] = id, "active", true, now
		row["group_rate_multiplier"] = 1
		extra, _ := row["extra"].(map[string]any)
		if extra == nil {
			extra = map[string]any{}
			row["extra"] = extra
		}
		extra["codex_5h_used_percent"], extra["codex_7d_used_percent"] = 100-remaining, 100-remaining
		extra["codex_5h_window_minutes"], extra["codex_7d_window_minutes"] = 300, 10080
		extra["codex_usage_field_versions"] = map[string]string{
			"codex_5h_used_percent": stamp, "codex_7d_used_percent": stamp,
			"codex_5h_window_minutes": stamp, "codex_7d_window_minutes": stamp,
		}
	}
	var rows []map[string]any
	for index, remaining := range []int{5, 10, 8} {
		number := strconv.Itoa(index)
		row := map[string]any{"name": "external-" + number, "platform": "openai", "type": "oauth",
			"credentials": map[string]any{"email": "external-" + number + "@example.invalid", "client_id": protocol.DefaultCodexClientID,
				"chatgpt_account_id": "shared-workspace", "chatgpt_user_id": "external-" + number, "access_token": "test-access-" + number}}
		setObservedQuota(row, 31+index, remaining)
		rows = append(rows, row)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("x-api-key") != "fixture-key" {
			bad++
			http.Error(w, "denied", 403)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/ops/ai/policy":
			schedules++
			io.WriteString(w, `{"code":0,"data":{"accounts":[]}}`)
		case "POST /api/v1/admin/accounts/performance":
			var request struct {
				AccountIDs []int `json:"account_ids"`
			}
			if json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&request) != nil || len(request.AccountIDs) != len(rows) {
				bad++
				http.Error(w, "unexpected performance scope", 400)
				return
			}
			performance++
			data := map[int]any{}
			for _, row := range rows {
				id := row["id"].(int)
				// Once the two uploads have finished, the first uploaded identity
				// becomes paused before the scheduler's first automatic observation.
				data[id] = map[string]any{"account_id": id, "paused": creates == 2 && id == 41}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
		case "GET /api/v1/admin/accounts":
			if r.URL.Query().Get("page") != "1" || r.URL.Query().Get("page_size") != "100" || r.URL.Query().Get("platform") != "openai" {
				bad++
				http.Error(w, "invalid list", 400)
				return
			}
			lists++
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": rows, "page": 1, "pages": 1, "page_size": 100, "total": len(rows)}})
		case "POST /api/v1/admin/accounts":
			creates++
			var row map[string]any
			if json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&row) != nil || row["notes"] == nil || row["upstream_billing_probe_enabled"] != false || creates > 2 {
				bad++
				http.Error(w, "invalid create", 400)
				return
			}
			grant, _ := row["credentials"].(map[string]any)
			email, _ := grant["email"].(string)
			if grant["chatgpt_account_id"] != "shared-workspace" || grant["refresh_token"] == "" || !strings.HasPrefix(email, "browser-") {
				bad++
				http.Error(w, "incorrect item", 400)
				return
			}
			for _, existing := range rows {
				creds, _ := existing["credentials"].(map[string]any)
				if creds["email"] == email {
					bad++
					http.Error(w, "duplicate credential", http.StatusConflict)
					return
				}
			}
			setObservedQuota(row, 40+creates, 7)
			rows = append(rows, row)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
		default:
			bad++
			http.Error(w, "unsupported operation", 405)
		}
	}))
	defer api.Close()
	if err := app.configureMonitor(sub2api.Config{BaseURL: api.URL, APIKey: "fixture-key"}, false, true); err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()
	downloadDir := inventoryBrowserScenario(t, assets, 1280, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/inventory/imports" {
			mutex.Lock()
			imports++
			mutex.Unlock()
		}
		if r.URL.Path == "/fixture/counts" {
			mutex.Lock()
			defer mutex.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]int{
				"imports": imports, "targetRequests": lists + creates + schedules + performance + bad,
				"lists": lists, "creates": creates,
			})
			return
		}
		handler.ServeHTTP(w, r)
		if r.Method == http.MethodPut && r.URL.Path == "/api/inventory/targets/sub2api/policy" {
			// Start the production scheduler as soon as the scenario enables its
			// first policy. This avoids synchronizing browser time with a Go ticker.
			p, err := app.replenish.Status("sub2api")
			if err == nil && p.Policy.Enabled {
				app.StartInventory(t.Context())
			}
		}
	}))
	files, err := filepath.Glob(filepath.Join(downloadDir, "oauth-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one completed private download, found %d", len(files))
	}
	download, err := os.ReadFile(files[0])
	var source struct {
		Type     string `json:"type"`
		Accounts []struct {
			Credentials struct {
				RefreshToken string `json:"refresh_token"`
			} `json:"credentials"`
			AutoPause *bool `json:"auto_pause_on_expired"`
		} `json:"accounts"`
	}
	if err != nil || json.Unmarshal(download, &source) != nil || source.Type != "sub2api-data" || len(source.Accounts) != 1 ||
		!strings.HasPrefix(source.Accounts[0].Credentials.RefreshToken, "synthetic-browser-refresh-") ||
		source.Accounts[0].AutoPause == nil || *source.Accounts[0].AutoPause {
		t.Fatal("downloaded source did not preserve the selected protected account")
	}
	mutex.Lock()
	defer mutex.Unlock()
	if imports != 1 || bad != 0 || lists < 4 || creates != 2 || schedules == 0 || performance == 0 {
		t.Fatalf("inventory imports=%d, Sub2API list=%d create=%d schedule=%d performance=%d unexpected=%d", imports, lists, creates, schedules, performance, bad)
	}
}
