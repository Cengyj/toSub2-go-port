package replenish

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Exercise source conversion, the CPA v8 envelope, on-disk identity binding,
// and the forwarded quota observation using only a loopback target.
func TestManualUploadCPAProtocol(t *testing.T) {
	x := setup(t)
	items := x.add(t, 2, false)
	selected := items[1]
	var mu sync.Mutex
	var filename string
	var stored map[string]any
	writes, quotaReads := 0, 0
	const credentials = "/v8/management/credentials"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer fixture-cpa" {
			t.Error("missing configured management key")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + credentials:
			rows := []map[string]any{}
			if stored != nil {
				rows = append(rows, map[string]any{"name": filename, "note": stored["note"], "auth_index": "fixture-index",
					"type": "codex", "provider": "codex", "account_type": "oauth", "status": "active", "disabled": false, "unavailable": false,
					"source": "file", "email": stored["email"], "id_token": map[string]any{"chatgpt_account_id": stored["account_id"]}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": len(rows), "has_more": false, "observed_at": time.Now().UTC(), "files": rows})
		case "GET " + credentials + "/download":
			if filename == "" || r.URL.Query().Get("name") != filename {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "file not found"})
				return
			}
			_ = json.NewEncoder(w).Encode(stored)
		case "POST " + credentials:
			writes++
			var body map[string]any
			name := r.URL.Query().Get("name")
			err := json.NewDecoder(r.Body).Decode(&body)
			note, _ := body["note"].(string)
			if writes != 1 || err != nil || !strings.HasPrefix(name, "tosub2-stock-") ||
				name != note+".json" || body["email"] != selected.Email || body["chatgpt_user_id"] != selected.UserID || body["account_id"] != selected.Workspace {
				t.Error("unexpected CPA upload or binding")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			filename, stored = name, body
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		case "POST /v8/management/requests/api-call":
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["method"] != "GET" || req["url"] != "https://chatgpt.com/backend-api/wham/usage" {
				t.Error("unexpected forwarded observation")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			quotaReads++
			wham, _ := json.Marshal(map[string]any{"user_id": selected.UserID, "account_id": selected.Workspace, "email": selected.Email, "plan_type": "plus",
				"rate_limit": map[string]any{"allowed": true, "limit_reached": false,
					"primary_window":   map[string]any{"limit_window_seconds": 18000, "used_percent": 20},
					"secondary_window": map[string]any{"limit_window_seconds": 604800, "used_percent": 80}}})
			_ = json.NewEncoder(w).Encode(map[string]any{"status_code": 200, "body": string(wham), "header": map[string][]string{"Date": {time.Now().UTC().Format(http.TimeFormat)}}})
		default:
			t.Errorf("unexpected fixture path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	x.c.BaseURL = server.URL
	var err error
	x.c.Adapter, err = remote.NewCPA(cpa.Config{BaseURL: server.URL, APIKey: "fixture-cpa"})
	if err != nil {
		t.Fatal(err)
	}
	x.p.Enabled, x.p.CountEnabled, x.p.QuotaEnabled = false, false, false
	saveSource(t, x, SourceProject)
	r := x.manual(t, "cpa", newID(), selections(selected))
	mu.Lock()
	defer mu.Unlock()
	if writes != 1 || quotaReads != 1 || r.Accepted != 1 || r.Code != "manual_upload_complete" || r.Results[0].State != "verified" ||
		r.Observation.Normal != 1 || r.Observation.Percent != 20 {
		t.Fatal("CPA confirmation", r, writes, quotaReads)
	}
}
