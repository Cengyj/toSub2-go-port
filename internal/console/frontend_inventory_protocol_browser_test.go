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
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

type inventoryBrowserVault struct {
	*lockedSMSVault
	*credentials.MemoryStateProtector
}

// Both management services are isolated loopback protocol fixtures.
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
	var lists, creates, sub2Creates, forwards, scopeChecks, optionReads, groupReads, bad, imports int
	scopedRows := []map[string]any{
		{"id": 31, "name": "codex-123456@example.invalid", "platform": "openai", "type": "oauth", "status": "active", "schedulable": true, "group_ids": []int{7, 8}, "priority": 0, "concurrency": 3},
		{"id": 32, "platform": "openai", "type": "oauth", "status": "active", "schedulable": true, "group_ids": []int{8}},
		{"id": 40, "platform": "openai", "type": "oauth", "status": "active", "schedulable": true, "group_ids": []int{9}},
		{"id": 41, "platform": "openai", "type": "oauth", "status": "active", "schedulable": true, "group_ids": []int{}},
	}
	for id := 33; id <= 35; id++ {
		scopedRows = append(scopedRows, map[string]any{"id": id, "platform": "openai", "type": "apikey", "status": "active", "schedulable": true, "group_ids": []int{7}})
	}

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			bad++
			http.Error(w, "unexpected Sub2API request", 403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			lists++
			query := r.URL.Query()
			if query.Get("platform") != "openai" || query.Get("type") != "oauth" || query.Has("group_id") || query.Has("group_ids") {
				bad++
			}
			var visible []map[string]any
			for _, row := range scopedRows {
				if (query.Get("type") == "" || row["type"] == query.Get("type")) && row["platform"] == query.Get("platform") {
					visible = append(visible, row)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": visible, "total": len(visible), "page": 1, "page_size": 100}})
		case "GET /api/v1/admin/ops/account-availability":
			scopeChecks++
			http.Error(w, "scope excludes operations", http.StatusForbidden)
		case "GET /api/v1/admin/groups/all":
			optionReads++
			groupReads++
			groups := []any{map[string]any{"id": 7, "name": "Pool A"}}
			if groupReads != 2 {
				groups = append(groups, map[string]any{"id": 8, "name": "Pool B"})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": groups})
		case "GET /api/v1/admin/proxies":
			optionReads++
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"items": []any{}, "page": 1, "page_size": 100, "total": 0,
			}})
		case "POST /api/v1/admin/accounts/import/codex-session":
			var request struct {
				UpdateExisting *bool  `json:"update_existing"`
				Notes          string `json:"notes"`
				Content        string `json:"content"`
				GroupIDs       []int  `json:"group_ids"`
				Priority       *int   `json:"priority"`
				Concurrency    int    `json:"concurrency"`
			}
			var material map[string]any
			if sub2Creates != 0 || json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&request) != nil ||
				!slices.Equal(request.GroupIDs, []int{7, 8}) || request.Priority == nil || *request.Priority != 0 || request.Concurrency != 6 ||
				request.UpdateExisting == nil || *request.UpdateExisting || request.Notes == "" ||
				json.Unmarshal([]byte(request.Content), &material) != nil || material["email"] != "browser-3@example.invalid" ||
				material["chatgpt_user_id"] != "user-3" {
				bad++
				http.Error(w, "unexpected Sub2API credential", 400)
				return
			}
			sub2Creates++
			writeScopedReceipt(w, "created", 36)
		default:
			bad++
			http.Error(w, "unexpected Sub2API route", 404)
		}
	}))
	defer api.Close()
	app.initializeIntegrationSettings()
	configBody := map[string]any{"baseUrl": api.URL, "adminApiKey": fixtureScopedKey, "groupIds": []string{}, "concurrency": "6", "priority": "0"}
	if response := frontendRequest(app, http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": 0, "config": configBody}, "synthetic"); response.Code != http.StatusOK {
		t.Fatalf("Sub2API settings save returned HTTP %d", response.Code)
	}
	if response := frontendRequest(app, http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": 1, "config": configBody}, "synthetic"); response.Code != http.StatusOK {
		t.Fatalf("Sub2API settings apply returned HTTP %d", response.Code)
	}
	type cpaAccount struct {
		email, user string
		file        map[string]any
		remaining   int
	}
	rows := map[string]cpaAccount{}
	for i, amount := range []int{5, 10, 8} {
		id := strconv.Itoa(i)
		rows["external-"+id+".json"] = cpaAccount{email: "ext-" + id + "@example.invalid", user: "ext-" + id, remaining: amount}
	}
	const credentialsPath = "/v8/management/credentials"
	var firstUpload string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mutex.Lock()
		defer mutex.Unlock()
		if r.Header.Get("Authorization") != "Bearer synthetic-cpa" {
			bad++
			http.Error(w, "bad key", 403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + credentialsPath:
			lists++
			files := []any{}
			for name, row := range rows {
				disabled := creates == 2 && name == firstUpload
				item := map[string]any{"name": name, "auth_index": strings.TrimSuffix(name, ".json"), "type": "codex", "provider": "codex", "account_type": "oauth", "updated_at": time.Now().UTC(), "source": "file", "runtime_only": false, "status": "active", "disabled": disabled, "unavailable": false, "email": row.email, "id_token": map[string]any{"chatgpt_account_id": "shared-workspace", "plan_type": "plus"}}
				if row.file != nil {
					item["note"] = row.file["note"]
				}
				files = append(files, item)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"files": files, "total": len(files), "page": 1, "page_size": 100, "has_more": false, "observed_at": time.Now().UTC()})
		case "GET " + credentialsPath + "/download":
			row, ok := rows[r.URL.Query().Get("name")]
			if !ok {
				w.WriteHeader(404)
				io.WriteString(w, `{"error":"file not found"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(row.file)
		case "POST " + credentialsPath:
			name := r.URL.Query().Get("name")
			var data map[string]any
			if json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&data) != nil || name == "" || data["note"] != strings.TrimSuffix(name, ".json") {
				bad++
				http.Error(w, "bad binding", 400)
				return
			}
			email, _ := data["email"].(string)
			user, _ := data["chatgpt_user_id"].(string)
			if _, exists := rows[name]; exists || email == "" || user == "" {
				bad++
				http.Error(w, "duplicate or invalid account", 409)
				return
			}
			rows[name] = cpaAccount{email: email, user: user, remaining: 7, file: data}
			creates++
			if firstUpload == "" {
				firstUpload = name
			}
			io.WriteString(w, `{"status":"ok"}`)
		case "POST /v8/management/requests/api-call":
			forwards++
			var q map[string]any
			if json.NewDecoder(r.Body).Decode(&q) != nil || q["method"] != "GET" || q["url"] != "https://chatgpt.com/backend-api/wham/usage" {
				bad++
				http.Error(w, "bad usage request", 400)
				return
			}
			index, _ := q["auth_index"].(string)
			row, ok := rows[index+".json"]
			if !ok {
				bad++
				http.Error(w, "unknown", 400)
				return
			}
			window := func(seconds int) map[string]any {
				return map[string]any{"limit_window_seconds": seconds, "used_percent": 100 - row.remaining}
			}
			upstream, _ := json.Marshal(map[string]any{"user_id": row.user, "account_id": "shared-workspace", "email": row.email, "plan_type": "plus", "rate_limit": map[string]any{"allowed": true, "limit_reached": false, "primary_window": window(18000), "secondary_window": window(604800)}})
			_ = json.NewEncoder(w).Encode(map[string]any{"status_code": 200, "body": string(upstream), "header": map[string][]string{"Date": {time.Now().UTC().Format(http.TimeFormat)}}})
		default:
			bad++
			http.Error(w, "unexpected CPA route", 404)
		}
	}))
	defer target.Close()
	w := frontendRequest(app, http.MethodPost, "/api/cpa/settings", map[string]any{"baseUrl": target.URL, "adminApiKey": "synthetic-cpa", "revision": 0}, "synthetic")
	if w.Code != 200 {
		t.Fatalf("CPA fixture %d", w.Code)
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
				"imports": imports, "targetRequests": lists + creates + sub2Creates + forwards + scopeChecks + optionReads + bad,
				"lists": lists, "creates": creates, "sub2Creates": sub2Creates,
			})
			return
		}
		handler.ServeHTTP(w, r)
		if r.Method == http.MethodPut && r.URL.Path == "/api/inventory/targets/cpa/policy" {
			// Start the production scheduler as soon as the scenario enables its
			// first policy. This avoids synchronizing browser time with a Go ticker.
			p, err := app.replenish.Status("cpa")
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
		Type       string `json:"type"`
		ExportedAt string `json:"exported_at"`
		Accounts   []struct {
			Credentials struct {
				RefreshToken string `json:"refresh_token"`
			} `json:"credentials"`
			AutoPause *bool `json:"auto_pause_on_expired"`
		} `json:"accounts"`
	}
	if err != nil || json.Unmarshal(download, &source) != nil || source.Type != "" || source.ExportedAt != "2026-11-25T02:22:00Z" || len(source.Accounts) != 1 ||
		!strings.HasPrefix(source.Accounts[0].Credentials.RefreshToken, "synthetic-browser-refresh-") ||
		source.Accounts[0].AutoPause == nil || *source.Accounts[0].AutoPause {
		t.Fatal("downloaded source did not preserve the selected protected account")
	}
	mutex.Lock()
	defer mutex.Unlock()
	if imports != 2 || bad != 0 || lists < 4 || creates != 2 || sub2Creates != 1 || forwards == 0 || scopeChecks != 0 || optionReads != 6 {
		t.Fatalf("inventory imports=%d, list=%d CPA create=%d CPA usage=%d Sub2API create=%d scope=%d options=%d unexpected=%d", imports, lists, creates, forwards, sub2Creates, scopeChecks, optionReads, bad)
	}
}
