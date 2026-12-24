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
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/testsupport"
)

type inventoryBrowserVault struct {
	*lockedSMSVault
	*credentials.MemoryStateProtector
}

// Both management services are isolated loopback protocol fixtures.
// Requests from React pass through the production Host/origin/auth checks,
// inventory API, protected material store, application gate and scheduler.
func TestFrontendInventoryProtocolInBrowser(t *testing.T) {
	t.Run("execute-review-interruption", testInventoryReviewInterruptionBrowser)
	t.Run("advance-lifecycle", testInventoryAdvanceBrowser)
	t.Run("sub2-eligible-count", testInventorySub2EligibleCountBrowser)
	t.Run("sub2-cleanup", testInventorySub2CleanupBrowser)
	t.Run("automatic-cycle", testInventoryAutomaticCycleBrowser)
	t.Run("historical-receipt", testInventoryHistoricalReceiptBrowser)
	t.Run("observe-with-removed-receipt", testInventoryHistoricalObservationBrowser)
	t.Run("import-reload", func(t *testing.T) { testInventoryImportReloadBrowser(t, true) })
	t.Run("import-reload-missing", func(t *testing.T) { testInventoryImportReloadBrowser(t, false) })
	for _, mode := range []string{"upload-reload", "interrupted-receipt", "maintenance-admission"} {
		t.Run(mode, func(t *testing.T) { testInventoryUploadRecoveryBrowser(t, mode) })
	}
	t.Run("saved-quota-unavailable", testInventorySavedQuotaBrowser)
	t.Run("activation-reload", testInventoryActivationRecoveryBrowser)
	t.Run("management-key-retry", testInventoryManagementKeyRetryBrowser)
	t.Run("inventory-workflow", testInventoryProtocolBrowser)
}

func testInventoryProtocolBrowser(t *testing.T) {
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
	var lists, creates, sub2Creates, sub2Deletes, forwards, scopeChecks, optionReads, groupReads, bad, imports int
	var policySaves, legacyPolicyWrites atomic.Int32
	scopedRows := []map[string]any{
		{"id": 31, "name": "codex-123456@example.invalid", "platform": "openai", "type": "oauth", "status": "active", "schedulable": true, "group_ids": []int{7, 8}, "priority": 0, "concurrency": 3},
		{"id": 32, "platform": "openai", "type": "oauth", "status": "inactive", "schedulable": false, "group_ids": []int{8}},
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
			scopedRows = append(scopedRows, map[string]any{
				"id": 36, "name": material["email"], "platform": "openai", "type": "oauth", "status": "active", "schedulable": true,
				"group_ids": request.GroupIDs, "notes": request.Notes,
			})
			writeScopedReceipt(w, "created", 36)
		case "DELETE /api/v1/admin/accounts/36":
			if r.ContentLength != 0 || r.URL.RawQuery != "" || sub2Creates != 1 || sub2Deletes != 0 {
				bad++
				http.Error(w, "unexpected Sub2API deletion", http.StatusBadRequest)
				return
			}
			sub2Deletes++
			scopedRows = slices.DeleteFunc(scopedRows, func(row map[string]any) bool { return row["id"] == 36 })
			_, _ = io.WriteString(w, `{"code":0,"data":{"id":36,"status":"active"}}`)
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
	namesByIndex := map[string]string{}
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
				namesByIndex[row.user] = name
				item := map[string]any{"name": name, "auth_index": row.user, "type": "codex", "provider": "codex", "account_type": "oauth", "updated_at": time.Now().UTC(), "source": "file", "runtime_only": false, "status": "active", "disabled": disabled, "unavailable": false, "email": row.email, "id_token": map[string]any{"chatgpt_account_id": "shared-workspace", "plan_type": "plus"}}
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
			if json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&data) != nil || strings.TrimSuffix(name, ".json") != data["email"] || data["note"] == nil {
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
			row, ok := rows[namesByIndex[index]]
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
		if r.Method == http.MethodGet && r.URL.Path == "/api/pool-monitor/runs" {
			if target := r.URL.Query().Get("target"); target != "" && target != "cpa" && target != "sub2api" {
				t.Error("unified credential history requested an invalid destination")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/pool-monitor" {
			policySaves.Add(1)
		}
		if r.Method == http.MethodPut && (r.URL.Path == "/api/inventory/automatic-target" ||
			strings.HasPrefix(r.URL.Path, "/api/inventory/targets/") && strings.HasSuffix(r.URL.Path, "/policy")) {
			legacyPolicyWrites.Add(1)
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/inventory/imports" {
			mutex.Lock()
			imports++
			mutex.Unlock()
		}
		if r.URL.Path == "/fixture/counts" {
			mutex.Lock()
			defer mutex.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]int{
				"imports": imports, "targetRequests": lists + creates + sub2Creates + sub2Deletes + forwards + scopeChecks + optionReads + bad,
				"lists": lists, "creates": creates, "sub2Creates": sub2Creates, "sub2Deletes": sub2Deletes,
				"policySaves": int(policySaves.Load()),
			})
			return
		}
		handler.ServeHTTP(w, r)
		if r.Method == http.MethodPost && r.URL.Path == "/api/pool-monitor" {
			// Start the production scheduler as soon as the scenario enables its
			// first policy. This avoids synchronizing browser time with a Go ticker.
			p, err := app.replenish.Status("cpa")
			if err == nil && p.Policy.Enabled {
				app.StartInventory(t.Context())
			}
		}
	}))
	files, err := filepath.Glob(filepath.Join(downloadDir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one completed private download, found %d", len(files))
	}
	download, err := os.ReadFile(files[0])
	var source struct {
		Type       string `json:"type"`
		ExportedAt string `json:"exported_at"`
		Accounts   []struct {
			Credentials struct {
				Email        string `json:"email"`
				RefreshToken string `json:"refresh_token"`
			} `json:"credentials"`
			AutoPause *bool `json:"auto_pause_on_expired"`
		} `json:"accounts"`
	}
	if err != nil || json.Unmarshal(download, &source) != nil || source.Type != "" || source.ExportedAt != "2026-11-25T02:22:00Z" || len(source.Accounts) != 1 ||
		filepath.Base(files[0]) != source.Accounts[0].Credentials.Email+".json" ||
		!strings.HasPrefix(source.Accounts[0].Credentials.RefreshToken, "synthetic-browser-refresh-") ||
		source.Accounts[0].AutoPause == nil || *source.Accounts[0].AutoPause {
		t.Fatal("downloaded source did not preserve the selected protected account")
	}
	mutex.Lock()
	defer mutex.Unlock()
	if imports != 2 || bad != 0 || lists < 4 || creates != 2 || sub2Creates != 1 || sub2Deletes != 1 || forwards == 0 || scopeChecks != 0 || optionReads != 6 {
		t.Fatalf("inventory imports=%d, list=%d CPA create=%d CPA usage=%d Sub2API create=%d delete=%d scope=%d options=%d unexpected=%d", imports, lists, creates, forwards, sub2Creates, sub2Deletes, scopeChecks, optionReads, bad)
	}
	if policySaves.Load() != 8 || legacyPolicyWrites.Load() != 0 {
		t.Fatalf("expected eight single unified commits and no legacy policy writes: unified=%d legacy=%d", policySaves.Load(), legacyPolicyWrites.Load())
	}
}

func testInventoryManagementKeyRetryBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-key-retry.jsx")
	app := newManualInventoryTestServer(t)
	app.initializeIntegrationSettings()
	var rejected, saved, unexpected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			unexpected.Add(1)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Header.Get("x-api-key") {
		case fixtureScopedKey:
			rejected.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		case rotatedScopedKey:
			var request struct{ Content string }
			var grant map[string]any
			if json.NewDecoder(r.Body).Decode(&request) != nil || json.Unmarshal([]byte(request.Content), &grant) != nil ||
				(grant["refresh_token"] != "synthetic-refresh-key-retry" && grant["refresh_token"] != "synthetic-refresh-key-next") {
				t.Error("retry uploaded a different grant")
			}
			writeScopedReceipt(w, "created", int(saved.Add(1)))
		default:
			unexpected.Add(1)
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer target.Close()
	service := map[string]any{"baseUrl": target.URL, "adminApiKey": fixtureScopedKey}
	for _, call := range []struct {
		method, path string
		input        map[string]any
	}{
		{http.MethodPut, "/api/integration-settings/sub2api", map[string]any{"revision": 0, "config": service}},
		{http.MethodPost, "/api/sub2api/monitor", map[string]any{"protectedRevision": 1, "config": service}},
	} {
		if response := frontendRequest(app, call.method, call.path, call.input, "test"); response.Code != http.StatusOK {
			t.Fatal("fixture configuration", response.Code)
		}
	}
	retry := importManualSub2Credential(t, app, "key-retry")
	for n := 0; n < 24; n++ {
		importManualSub2Credential(t, app, "between-picks-"+strconv.Itoa(n))
	}
	next := importManualSub2Credential(t, app, "key-next")
	remove := importManualSub2Credential(t, app, "key-remove")
	testsupport.LegacyPendingStock(t, app.cfg.OutputRoot, retry.ID)
	testsupport.LegacyPendingStock(t, app.cfg.OutputRoot, remove.ID)
	// Reproduce a row left on disk by the old management-denial path.
	// The browser's first upload must start from the recovered pending row.
	const oldOp = "old-sub2api-denial"
	if _, err := app.inventory.ClaimSelected(t.Context(), "sub2api", target.URL, 1, 1, oldOp, inventory.Selection{ID: remove.ID, Revision: remove.Revision}); err != nil {
		t.Fatal(err)
	}
	for _, update := range []inventory.Update{
		{State: "dispatching", Code: "upload_intent", Binding: "old-upload", Digest: strings.Repeat("1", 64)},
		{State: "quarantined", Code: "management_denied"},
	} {
		if _, err := app.inventory.Transition(t.Context(), remove.ID, oldOp, update); err != nil {
			t.Fatal(err)
		}
	}
	// The previous process stopped after claiming this pending item, before
	// writing any send intent. Its original queue choice is recoverable.
	if _, err := app.inventory.ClaimSelected(t.Context(), "sub2api", target.URL, 1, 1, "interrupted-before-send", inventory.Selection{ID: retry.ID, Revision: retry.Revision}); err != nil {
		t.Fatal("interrupted claim", err)
	}
	app.initializePoolMonitor()
	dir := inventoryBrowserScenario(t, assets, 390, "dark", app.Handler())
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one downloaded authorization, got %d: %v", len(files), err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil || filepath.Base(files[0]) != retry.Email+".json" || !strings.Contains(string(data), "synthetic-refresh-key-retry") {
		t.Fatal("download lost original credential", err)
	}
	result, err := app.inventory.Get(t.Context(), retry.ID)
	if err != nil || result.State != "accepted" || result.RemoteID == "" {
		t.Fatalf("missing save receipt: state %s, err %v", result.State, err)
	}
	sibling, err := app.inventory.Get(t.Context(), next.ID)
	if err != nil || sibling.State != "accepted" || sibling.RemoteID == "" || sibling.RemoteID == result.RemoteID {
		t.Fatal("the previously unattempted selection lacks its own receipt", err)
	}
	deleted, err := app.inventory.Get(t.Context(), remove.ID)
	if err != nil || deleted.RemovedAt.IsZero() || rejected.Load() != 2 || saved.Load() != 2 || unexpected.Load() != 0 {
		t.Fatalf("wrong local or remote result: removed=%v denied=%d saved=%d unexpected=%d err=%v", !deleted.RemovedAt.IsZero(), rejected.Load(), saved.Load(), unexpected.Load(), err)
	}
}

func testInventoryImportReloadBrowser(t *testing.T, committed bool) {
	assets := inventoryBrowserAssets(t, "inventory-import-reload.jsx")
	app := newManualInventoryTestServer(t)
	var imports, reads atomic.Int32
	handler := app.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/inventory/imports" {
			if imports.Add(1) > 1 {
				handler.ServeHTTP(w, r)
				return
			}
			if !committed {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			// Commit through the production handler, then lose the reply.
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			if reply.Code != http.StatusOK {
				t.Errorf("import status %d", reply.Code)
			}
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/inventory/imports/") {
			reads.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	wantImports := int32(1)
	if !committed {
		wantImports++ // The operator explicitly starts a fresh batch after the 404.
	}
	if imports.Load() != wantImports || reads.Load() != 1 {
		t.Fatalf("import writes %d, receipt reads %d", imports.Load(), reads.Load())
	}
}
