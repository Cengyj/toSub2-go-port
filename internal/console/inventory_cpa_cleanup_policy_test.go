package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/replenish"
)

// A real CPA upload establishes the inventory binding. A quota-blocked list
// entry does not contain the HTTP status. The cleanup adapter must read the
// current grant's response during both selection and the final delete check.
func TestInventoryCPAOptInCleanupRoundTrip(t *testing.T) {
	for _, action := range []string{"cleanup", "auto-maintain"} {
		t.Run(action, func(t *testing.T) { testCPAOptInCleanup(t, action) })
	}
}

func testCPAOptInCleanup(t *testing.T, cleanupAction string) {
	s := newManualInventoryTestServer(t)
	const endpoint = "/v8/management/credentials"
	var mu sync.Mutex
	var file map[string]any
	var name string
	var probes, uploads, deletes int
	exhausted := false
	fileTime := time.Now().UTC().Add(-time.Hour)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer cpa-private-admin-canary" {
			t.Error("unexpected CPA management authorization")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		out := json.NewEncoder(w)
		switch r.Method + " " + r.URL.Path {
		case "GET " + endpoint:
			rows := []map[string]any{}
			if file != nil {
				rows = append(rows, map[string]any{"name": name, "id": name, "note": file["note"], "auth_index": "owned", "type": "codex", "modtime": fileTime,
					"provider": "codex", "source": "file", "runtime_only": false, "account_type": "oauth", "email": file["email"],
					"id_token": map[string]any{"chatgpt_account_id": "manual-shared"}, "status": "active", "disabled": false, "quota_blocked": true})
			}
			_ = out.Encode(map[string]any{"files": rows, "total": len(rows), "page": 1, "page_size": 100, "has_more": false, "observed_at": time.Now().UTC()})
		case "GET " + endpoint + "/download":
			if file == nil || r.URL.Query().Get("name") != name {
				w.WriteHeader(404)
				_ = out.Encode(map[string]string{"error": "file not found"})
				return
			}
			_ = out.Encode(file)
		case "POST " + endpoint:
			name = r.URL.Query().Get("name")
			if err := json.NewDecoder(r.Body).Decode(&file); err != nil || strings.TrimSuffix(name, ".json") != file["email"] || file["note"] == nil {
				t.Error("unbound upload")
				w.WriteHeader(400)
				return
			}
			uploads++
			_ = out.Encode(map[string]string{"status": "ok"})
		case "POST /v8/management/requests/api-call":
			probes++
			body := `{"error":{"code":"rate_limit_exceeded","message":"synthetic-private-diagnostic"}}`
			if exhausted {
				body = `{"error":{"type":"usage_limit_reached","message":"synthetic-private-diagnostic"}}`
			}
			_ = out.Encode(map[string]any{"status_code": 429, "header": map[string][]string{"Date": {time.Now().UTC().Format(http.TimeFormat)}}, "body": body})
		case "DELETE " + endpoint:
			if file == nil || r.URL.Query().Get("name") != name || len(r.URL.Query()) != 1 {
				t.Error("wrong deletion target")
				w.WriteHeader(400)
				return
			}
			deletes++
			file = nil
			_ = out.Encode(map[string]string{"status": "ok"})
		default:
			t.Error("unexpected CPA request", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer target.Close()
	saveCPAFixture(t, s, target.URL)
	stock := importManualSub2Credential(t, s, "cpa-cleanup")
	const api = "/api/inventory/targets/cpa/"
	connection := s.inventoryConnection("cpa").Revision
	policy := replenish.DefaultPolicyForTarget("cpa")
	policy.ConfigRevision = connection
	policy.CleanupEnabled = true // Existing cleanup operator, replenishment disabled.
	save := func() {
		t.Helper()
		policy = saveInventoryPolicyV3(t, s, "cpa", cleanupAction == "auto-maintain", policy)
	}
	action := func(action, id string, selections []inventory.Selection) replenish.Run {
		t.Helper()
		req := map[string]any{"operationId": id, "configRevision": connection, "policyRevision": policy.Revision}
		if selections != nil {
			req["ids"] = selections
		}
		reply := frontendRequest(s, http.MethodPost, api+action, req, "test")
		var run replenish.Run
		if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &run) != nil || run.OperationID != id {
			t.Fatalf("%s returned %d", action, reply.Code)
		}
		if strings.Contains(reply.Body.String(), "synthetic-refresh-") || strings.Contains(reply.Body.String(), "cpa-private-admin-canary") ||
			strings.Contains(reply.Body.String(), "synthetic-private-diagnostic") {
			t.Fatal("receipt exposed protected material")
		}
		return run
	}
	if got := action("manual-upload", "owned-cpa-upload", []inventory.Selection{{ID: stock.ID, Revision: stock.Revision}}); got.Accepted != 1 {
		t.Fatal("CPA did not confirm the original upload", got.Code)
	}
	save()
	if got := action("cleanup", "original-terminal-policy", nil); policy.CPACleanupMode != replenish.CPACleanupTerminal || got.CleanupDispatched != 0 {
		t.Fatal("existing policy unexpectedly deleted a recoverable grant", got.Code)
	}
	policy.CPACleanupMode = replenish.CPACleanupUpstream
	save()
	// Missing cleanup mode must reject the entire edit. An explicit change
	// to the limit must preserve the opted-in upstream status check.
	body := pipelinePoolPolicyBody(t, s, "cpa", cleanupAction == "auto-maintain")
	incomplete := policy
	incomplete.CPACleanupMode, incomplete.CleanupLimit = "", 1
	body["inventoryPolicy"] = incomplete
	if reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token); reply.Code != http.StatusBadRequest {
		t.Fatal("incomplete cleanup settings accepted", reply.Code)
	}
	if current, err := s.replenish.ExportPolicy("cpa"); err != nil || current != policy {
		t.Fatal("incomplete settings changed the active CPA policy", err)
	}
	policy.CleanupLimit = 1
	save()
	if policy.CPACleanupMode != replenish.CPACleanupUpstream || policy.CleanupLimit != 1 {
		t.Fatal("editing the cleanup limit lost the opted-in policy")
	}
	for _, method := range []string{"cleanup-preview", "cleanup"} {
		got := action(method, "ordinary-rate-limit-"+method, nil)
		if got.Planned != 0 || got.CleanupDispatched != 0 || len(got.CleanupResults) != 1 ||
			got.CleanupResults[0].Outcome != "retained" || got.CleanupResults[0].Code != "cpa_cleanup_rate_limited" {
			t.Fatal("ordinary rate limit authorized cleanup", method, got.CleanupResults)
		}
	}
	mu.Lock()
	exhausted = true
	mu.Unlock()
	if got := action("cleanup-preview", "preview-cpa-error", nil); got.Planned != 1 || got.CleanupDispatched != 0 ||
		len(got.CleanupResults) != 1 || got.CleanupResults[0].UpstreamStatus != 429 || got.CleanupResults[0].Outcome != "planned" {
		t.Fatal("preview did not identify observed 429", got)
	}
	for range 2 {
		var got replenish.Run
		if cleanupAction == "auto-maintain" {
			var err error
			got, err = s.replenish.Act(t.Context(), "cpa", cleanupAction, "delete-cpa-error", policy.Revision, connection)
			if err != nil || got.Code != "automatic_complete" || got.CleanupStage == nil || got.ReplenishStage == nil ||
				got.CleanupStage.Code != "cleanup_complete" || got.ReplenishStage.Code != "automatic_disabled" {
				t.Fatal("automatic cleanup stage", got.Code, err)
			}
		} else {
			got = action("cleanup", "delete-cpa-error", nil)
		}
		if got.Cleaned != 1 || got.CleanupDispatched != 1 || got.Pending != 0 || len(got.CleanupResults) != 1 || got.CleanupResults[0].Email != stock.Email ||
			got.CleanupResults[0].UpstreamStatus != 429 || got.CleanupResults[0].Outcome != "deleted" {
			t.Fatal("missing exact deletion receipt", got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if uploads != 1 || deletes != 1 || probes != 5 {
		t.Fatalf("uploaded %d, deleted %d, upstream probes %d", uploads, deletes, probes)
	}
}
