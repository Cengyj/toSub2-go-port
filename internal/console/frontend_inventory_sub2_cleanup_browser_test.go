package console

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

// The account's upstream response drives configured cleanup. A management
// response and a plain account error without a status code do not name a target.
func testInventorySub2CleanupBrowser(t *testing.T) {
	t.Run("local-absence", testInventorySub2AbsenceBrowser)
	t.Run("confirmed", testInventorySub2CleanupConfirmedBrowser)
	t.Run("response-lost", testInventorySub2CleanupLostResponseBrowser)
}

func testInventorySub2CleanupConfirmedBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-sub2-cleanup.jsx")
	s := newManualInventoryTestServer(t)
	local := importManualSub2Credential(t, s, "cleanup-keeps-local")
	now := time.Now().UTC()
	account := func(id int, status, message string) map[string]any {
		row := scopedErrorAccount(id, "cleanup-account-"+strconv.Itoa(id))
		row["status"], row["schedulable"] = status, true
		row["current_concurrency"], row["created_at"], row["updated_at"] = 0, now.Add(-time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)
		row["error_message"] = message
		row["credentials"] = map[string]any{"email": "cleanup-" + strconv.Itoa(id) + "@example.invalid"}
		return row
	}
	rows := []map[string]any{
		account(1, "error", "Authentication failed (401): synthetic-private-detail"),
		account(2, "error", "Payment required (402): synthetic-private-detail"),
		account(3, "error", "Access forbidden (403): synthetic-private-detail"),
		account(4, "active", ""),
		account(5, "active", ""),
		account(6, "error", "Authentication failed (401): outside-scope"),
	}
	setExhaustedSub2Window(rows[3])
	rows[4]["rate_limited_at"], rows[4]["rate_limit_reset_at"] = now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)
	rows[5]["group_ids"] = []int{19}
	var mu sync.Mutex
	deletes := make(map[int]int)
	var creates int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("incorrect cleanup management key")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts" {
			if r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "oauth" {
				t.Error("cleanup did not inspect the OAuth list")
			}
			writeScopedList(w, rows...)
			return
		}
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts/") {
			id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/admin/accounts/"))
			if err != nil || id < 1 || id > 4 || r.ContentLength != 0 || r.URL.RawQuery != "" {
				t.Error("cleanup selected an unrelated account", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			deletes[id]++
			rows = slices.DeleteFunc(rows, func(row map[string]any) bool { return row["id"] == id })
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message": "Account deleted successfully"}})
			return
		}
		if r.Method == http.MethodPost {
			creates++
		}
		t.Error("unexpected cleanup target request", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
		t.Fatal(err)
	}
	p := replenish.DefaultPolicy()
	p.ConfigRevision = s.inventoryConnection("sub2api").Revision
	response := frontendRequest(s, http.MethodPut, "/api/inventory/targets/sub2api/policy", p, "test")
	if response.Code != http.StatusOK {
		t.Fatal("cleanup policy setup", response.Code)
	}
	type cleanupResult struct {
		Code           string `json:"code"`
		RemoteID       string `json:"remoteId"`
		Email          string `json:"email"`
		AccountName    string `json:"accountName"`
		UpstreamStatus int    `json:"upstreamStatus"`
		Outcome        string `json:"outcome"`
	}
	type receipt struct {
		replenish.Run
		CleanupResults []cleanupResult `json:"cleanupResults"`
	}
	var runs []receipt
	var cleanupBody []byte
	s.initializePoolMonitor()
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 1280, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" {
			mu.Lock()
			defer mu.Unlock()
			count := 0
			for _, value := range deletes {
				count += value
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"deletes": count, "creates": creates, "visible": len(rows)})
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/inventory/targets/sub2api/") {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			var run receipt
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil {
				t.Error("cleanup operation failed", r.URL.Path, reply.Code)
			} else {
				mu.Lock()
				runs = append(runs, run)
				if run.Action == "cleanup" && run.Cleaned == 4 && cleanupBody == nil {
					cleanupBody = bytes.Clone(body)
				}
				mu.Unlock()
			}
			if strings.Contains(reply.Body.String(), "synthetic-private-detail") {
				t.Error("cleanup receipt exposed upstream error body")
			}
			for name, values := range reply.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(reply.Code)
			_, _ = w.Write(reply.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	}))
	mu.Lock()
	defer mu.Unlock()
	if creates != 0 || len(deletes) != 4 || len(rows) != 2 {
		t.Fatal("wrong cleanup totals", creates, deletes, len(rows))
	}
	for _, id := range []int{1, 2, 3, 4} {
		if deletes[id] != 1 {
			t.Fatal("cleanup was sent more than once", id, deletes[id])
		}
	}
	var preview, complete, empty int
	for _, run := range runs {
		if run.Action == "cleanup-preview" && run.Planned == 4 && run.CleanupDispatched == 0 {
			preview++
		}
		if run.Action == "cleanup" && run.Cleaned == 4 {
			complete++
			statuses := make(map[int]bool)
			for _, row := range run.CleanupResults {
				if row.RemoteID == "5" && row.Outcome == "retained" && row.Code == "cleanup_quota_unconfirmed" {
					continue
				}
				if row.Outcome != "deleted" || row.RemoteID == "" || row.Email != "cleanup-"+row.RemoteID+"@example.invalid" || row.AccountName != "cleanup-account-"+row.RemoteID {
					t.Fatal("missing individual cleanup result", row)
				}
				statuses[row.UpstreamStatus] = true
			}
			if len(statuses) != 4 || !statuses[401] || !statuses[402] || !statuses[403] || !statuses[429] {
				t.Fatal("cleanup receipt lost trigger codes", statuses)
			}
		}
		if run.Action == "cleanup" && run.Cleaned == 0 && run.CleanupDispatched == 0 {
			empty++
		}
	}
	if preview != 1 || complete != 2 || empty != 1 || len(cleanupBody) == 0 {
		t.Fatal("missing preview, original replay, or fresh empty cleanup", preview, complete, empty)
	}
	state, err := s.replenish.Status("sub2api")
	if err != nil || !state.Policy.CleanupEnabled {
		t.Fatal("cleanup switch was not persisted", err)
	}
	item, err := s.inventory.Get(t.Context(), local.ID)
	if err != nil || item.State != "available" {
		t.Fatal("remote cleanup changed local material", err)
	}
	if response := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+local.ID+"/download", nil, "test"); response.Code != http.StatusOK {
		t.Fatal("remote cleanup removed local download", response.Code)
	}
}

func testInventorySub2CleanupLostResponseBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-sub2-cleanup.jsx")
	s := newManualInventoryTestServer(t)
	var mu sync.Mutex
	deletes := 0
	now := time.Now().UTC()
	row := scopedErrorAccount(1, "lost-delete")
	row["schedulable"], row["current_concurrency"] = true, 0
	row["created_at"], row["updated_at"] = now.Add(-time.Hour).Format(time.RFC3339), now.Format(time.RFC3339)
	row["error_message"] = "Authentication failed (401): synthetic-private-detail"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("wrong cleanup key")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			writeScopedList(w, row)
		case "DELETE /api/v1/admin/accounts/1":
			deletes++
			// The connection dies without an acknowledgement. The visible row
			// remains, so the next scheduled-style attempt must use the fence.
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		default:
			t.Error("unexpected unknown-delete request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
		t.Fatal(err)
	}
	p := replenish.DefaultPolicy()
	p.ConfigRevision = s.inventoryConnection("sub2api").Revision
	if reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/sub2api/policy", p, "test"); reply.Code != http.StatusOK {
		t.Fatal(reply.Code)
	}
	s.initializePoolMonitor()
	handler := s.Handler()
	var runs []replenish.Run
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" {
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "lost", "deletes": deletes, "creates": 0, "visible": 1})
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/inventory/targets/sub2api/") {
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			var run replenish.Run
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil {
				t.Error("unknown cleanup receipt", reply.Code)
			} else {
				mu.Lock()
				runs = append(runs, run)
				mu.Unlock()
			}
			for name, values := range reply.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(reply.Code)
			_, _ = w.Write(reply.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	}))
	mu.Lock()
	defer mu.Unlock()
	if deletes != 1 {
		t.Fatal("unknown deletion was resent", deletes)
	}
	unknown, fenced := 0, 0
	for _, run := range runs {
		if run.Action == "cleanup" && run.Code == "delete_unknown" && run.Pending == 1 && run.CleanupDispatched == 1 {
			unknown++
		}
		if run.Action == "cleanup" && run.Code == "cleanup_verification_pending" && run.CleanupDispatched == 0 {
			fenced++
		}
	}
	if unknown != 2 || fenced != 1 {
		t.Fatal("missing unknown receipt replay or next-run fence", unknown, fenced)
	}
}

// Exercise the original expanded inspection and the per-account outcomes
// against actual Go receipts. Browsing may not send another request upstream.
func testInventorySub2AbsenceBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "monitor-sub2-absence.jsx")
	s := newMissingSub2Pool(t)
	importManualSub2Credential(t, s, "protected")
	missing, protected := missingSub2Row(), missingSub2Row()
	missing["notes"] = "tosub2-stock-" + strings.Repeat("a", 64)
	protected["notes"] = "tosub2-upload-v1-" + strings.Repeat("b", 64)
	protected["id"] = 62
	creds := protected["credentials"].(map[string]any)
	creds["email"], creds["chatgpt_user_id"] = "protected@example.test", "protected"
	var deletes, requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			if deletes.Load() == 0 {
				writeScopedList(w, protected, missing)
			} else {
				writeScopedList(w, protected)
			}
		case "DELETE /api/v1/admin/accounts/61":
			deletes.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"id":61,"status":"error"}}`))
		default:
			t.Error("unexpected request", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer remote.Close()
	setMissingSub2Policy(t, s, remote.URL, false)
	if err := s.poolPipeline.Tick(t.Context()); err != nil || deletes.Load() != 1 {
		t.Fatal("unexpected deletion count", deletes.Load(), err)
	}
	before := requests.Load()
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 1280, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("history dispatched a write", r.URL.Path)
			w.WriteHeader(405)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	if requests.Load() != before {
		t.Error("history viewing reached target service")
	}
}
