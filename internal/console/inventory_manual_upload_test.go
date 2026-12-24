package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
	"tosub2-go-port/internal/testsupport"
)

func TestInventoryManualUploadAdmission(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	path := "/api/inventory/targets/cpa/manual-upload"
	pick := map[string]any{"id": strings.Repeat("a", 64), "revision": 1}
	request := map[string]any{
		"operationId": "manual-synthetic-selection", "policyRevision": 0,
		"configRevision": "fixture-connection", "ids": []any{pick},
	}
	w := frontendRequest(s, http.MethodPost, path, request, "wrong-token")
	var denied struct{ Code, Outcome string }
	if w.Code != http.StatusForbidden || json.Unmarshal(w.Body.Bytes(), &denied) != nil || denied.Code != "console_unauthorized" || denied.Outcome != "not_accepted" {
		t.Fatalf("unauthenticated upload returned %d, %+v", w.Code, denied)
	}
	for _, field := range []string{"operationId", "policyRevision", "configRevision", "ids"} {
		t.Run("missing_"+field, func(t *testing.T) {
			body := make(map[string]any)
			for k, v := range request {
				if k != field {
					body[k] = v
				}
			}
			if w := frontendRequest(s, http.MethodPost, path, body, "test"); w.Code != http.StatusBadRequest {
				t.Fatalf("invalid upload accepted, status %d", w.Code)
			}
		})
	}
	if w := frontendRequest(s, http.MethodPost, path, request, "test"); w.Code != http.StatusConflict {
		t.Fatalf("unconfigured target returned %d", w.Code)
	}
}

func newManualInventoryTestServer(t *testing.T) *Server {
	t.Helper()
	s, _ := newMonitorTestServer(t)
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.monitorVault = &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
	s.initializeInventory()
	return s
}

func importManualSub2Credential(t *testing.T, s *Server, name string) inventory.Item {
	t.Helper()
	material, err := json.Marshal(map[string]any{
		"platform": "openai", "type": "oauth", "concurrency": 10, "priority": 50, "credentials": map[string]any{
			"client_id": protocol.DefaultCodexClientID, "email": name + "@example.test",
			"access_token": "synthetic-access-" + name, "refresh_token": "synthetic-refresh-" + name,
			"chatgpt_account_id": "manual-shared", "chatgpt_user_id": name, "expires_at": "2099-01-01T00:00:00Z",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	batch, err := s.inventory.Import(t.Context(), "manual-"+name, []inventory.File{{Name: "fixture.json", Data: material}})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
		t.Fatal("synthetic import failed", err)
	}
	item, err := s.inventory.Get(t.Context(), batch.Results[0].ID)
	if err != nil || item.State != "available" {
		t.Fatal("new credential was not available", err)
	}
	return item
}

func TestManualSub2UploadUsesSavedTargetDespiteAutomaticScope(t *testing.T) {
	s := newManualInventoryTestServer(t)

	const (
		selectedEmail = "selected-oauth@example.test"
		accessToken   = "synthetic-access-selected-oauth"
		refreshToken  = "synthetic-refresh-selected-oauth"
		remoteID      = 42
	)
	var lists, scopes, writes atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != fixtureScopedKey || r.Header.Get("Authorization") != "" {
			t.Error("incorrect scoped management authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			lists.Add(1)
			if r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "oauth" {
				t.Error("inventory did not request OpenAI OAuth accounts")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			rows := make([]map[string]any, 0, 2)
			for _, id := range []int{11, 12} {
				row := scopedErrorAccount(id, "visible OAuth")
				row["status"], row["schedulable"] = "inactive", false
				rows = append(rows, row)
			}
			writeScopedList(w, rows...)
		case "GET /api/v1/admin/ops/account-availability":
			scopes.Add(1)
			ids := []int{11, 12}
			switch r.URL.Query().Get("group_id") {
			case "":
				ids = append(ids, 13, 14, 15)
			case "7":
			default:
				t.Error("unexpected availability group")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			accounts := make(map[string]any, len(ids))
			for _, id := range ids {
				accounts[strconv.Itoa(id)] = map[string]any{"account_id": id, "platform": "openai"}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"enabled": true, "timestamp": time.Now().UTC(), "account": accounts,
				"platform": map[string]any{"openai": map[string]any{"platform": "openai", "total_accounts": len(ids)}},
			}})
		case "POST " + scopedImportEndpoint:
			writes.Add(1)
			var request struct {
				UpdateExisting *bool  `json:"update_existing"`
				GroupIDs       []int  `json:"group_ids"`
				Notes          string `json:"notes"`
				Content        string `json:"content"`
			}
			var grant map[string]any
			if json.NewDecoder(r.Body).Decode(&request) != nil || request.UpdateExisting == nil || *request.UpdateExisting ||
				!slices.Equal(request.GroupIDs, []int{19}) || request.Notes == "" ||
				json.Unmarshal([]byte(request.Content), &grant) != nil || grant["email"] != selectedEmail ||
				grant["access_token"] != accessToken || grant["refresh_token"] != refreshToken {
				t.Error("selected grant was not sent as a new account in the saved service group")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			writeScopedReceipt(w, "created", remoteID)
		default:
			t.Error("unexpected Sub2API request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	cfg := sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}
	if err := s.configureMonitor(cfg, false, true); err != nil {
		t.Fatal(err)
	}
	const path = "/api/inventory/targets/sub2api/"
	policy := replenish.DefaultPolicy()
	policy.Enabled, policy.TargetCount, policy.TotalLimit = true, 1, 1
	policy.ConfigRevision = s.inventoryConnection("sub2api").Revision
	resp := frontendRequest(s, http.MethodPut, path+"policy", policy, "test")
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &policy) != nil {
		t.Fatalf("policy save status=%d", resp.Code)
	}
	item := importManualSub2Credential(t, s, "selected-oauth")
	request := map[string]any{"operationId": "mixed-sub2-automatic-execute", "configRevision": policy.ConfigRevision, "policyRevision": policy.Revision}
	resp = frontendRequest(s, http.MethodPost, path+"execute", request, "test")
	var automatic replenish.Run
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &automatic) != nil ||
		automatic.Code != "total_limit" || automatic.Dispatched != 0 || len(automatic.Claims) != 0 || writes.Load() != 0 {
		t.Fatalf("automatic count rule ignored total limit including disabled records, status=%d code=%s", resp.Code, automatic.Code)
	}
	if o := automatic.Observation; o == nil || !o.Complete || o.ObservedRecords == nil || *o.ObservedRecords != 2 ||
		o.Abnormal != 2 || o.Normal != 0 || !o.CountLow || o.EligibleRecords == nil || *o.EligibleRecords != 0 || !o.CountComplete || o.CountBasis != "eligible_oauth_records" || o.QuotaComplete || o.ScopeMismatch != nil || scopes.Load() != 0 {
		t.Fatal("expected two disabled OAuth records in the selected group, independent of platform-wide monitoring")
	}
	listCount, scopeCount := lists.Load(), scopes.Load()
	request["operationId"] = "mixed-sub2-explicit-upload"
	request["ids"] = []inventory.Selection{{ID: item.ID, Revision: item.Revision}}

	// The saved upload group can change independently of the automatic policy.
	cfg.GroupIDs = []int{19}
	if err := s.configureMonitor(cfg, false, false); err != nil {
		t.Fatal(err)
	}
	if resp := frontendRequest(s, http.MethodPost, path+"manual-upload", request, "test"); resp.Code != http.StatusConflict || writes.Load() != 0 {
		t.Fatalf("stale service configuration was accepted, status=%d writes=%d", resp.Code, writes.Load())
	}
	request["configRevision"] = s.inventoryConnection("sub2api").Revision
	for range 2 {
		resp = frontendRequest(s, http.MethodPost, path+"manual-upload", request, "test")
		var manual replenish.Run
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &manual) != nil ||
			manual.Code != "manual_upload_complete" || manual.Dispatched != 1 || manual.Accepted != 1 || manual.Pending != 1 ||
			len(manual.Results) != 1 || manual.Results[0].ID != item.ID || manual.Results[0].State != "accepted" ||
			lists.Load() != listCount || scopes.Load() != scopeCount || writes.Load() != 1 {
			t.Fatalf("manual receipt status=%d code=%s lists=%d scopes=%d writes=%d", resp.Code, manual.Code, lists.Load(), scopes.Load(), writes.Load())
		}
		for _, secret := range []string{accessToken, refreshToken, fixtureScopedKey} {
			if strings.Contains(resp.Body.String(), secret) {
				t.Fatal("manual upload receipt exposed protected material")
			}
		}
	}
	current, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || current.State != "accepted" || current.Target != "sub2api" || current.RemoteID != strconv.Itoa(remoteID) ||
		current.Binding == "" || current.UploadedAt.IsZero() || current.UploadTimeSource != "receipt" {
		t.Fatal("the accepted receipt and remote ID were not persisted", err)
	}
	request["operationId"] = "mixed-sub2-second-explicit-upload"
	request["ids"] = []inventory.Selection{{ID: current.ID, Revision: current.Revision}}
	resp = frontendRequest(s, http.MethodPost, path+"manual-upload", request, "test")
	var repeated replenish.Run
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &repeated) != nil ||
		len(repeated.Results) != 1 || repeated.Accepted != 1 || repeated.Results[0].State != "accepted" || writes.Load() != 2 {
		t.Fatalf("explicit new upload did not receive a second receipt, status=%d code=%s writes=%d", resp.Code, repeated.Code, writes.Load())
	}
}

func TestManualSub2UploadAmbiguousReceiptStopsNamedBatch(t *testing.T) {
	s := newManualInventoryTestServer(t)
	first := importManualSub2Credential(t, s, "sub2-first")
	second := importManualSub2Credential(t, s, "sub2-second")
	var writes atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint || r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("unexpected scoped endpoint or authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		writes.Add(1)
		// A receipt that reports an update cannot confirm the requested creation.
		writeScopedReceipt(w, "updated", 51)
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey}, false, true); err != nil {
		t.Fatal(err)
	}
	request := map[string]any{
		"operationId": "sub2-explicit-uncertain-create", "policyRevision": 0, "configRevision": s.inventoryConnection("sub2api").Revision,
		"ids": []inventory.Selection{{ID: first.ID, Revision: first.Revision}, {ID: second.ID, Revision: second.Revision}},
	}
	for range 2 {
		resp := frontendRequest(s, http.MethodPost, "/api/inventory/targets/sub2api/manual-upload", request, "test")
		var run replenish.Run
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &run) != nil ||
			run.Code != "upload_result_unknown" || run.Dispatched != 1 || run.Accepted != 0 || run.Pending != 1 ||
			len(run.Results) != 2 || run.Results[0].State != "upload_unknown" || run.Results[1].State != "not_attempted" || writes.Load() != 1 {
			t.Fatalf("manual receipt status=%d code=%s writes=%d", resp.Code, run.Code, writes.Load())
		}
	}
	current, err := s.inventory.Get(t.Context(), first.ID)
	if err != nil || current.State != "upload_unknown" || current.RemoteID != "" || current.Binding == "" || !current.UploadedAt.IsZero() {
		t.Fatal("ambiguous creation did not preserve the unresolved intent", err)
	}
	current, err = s.inventory.Get(t.Context(), second.ID)
	if err != nil || current.State != "available" || current.Revision != second.Revision {
		t.Fatal("second selected credential was touched", err)
	}
}

func TestManualSub2ManagementFailureAllowsLocalManagementAndRetry(t *testing.T) {
	s := newManualInventoryTestServer(t)
	var attempts, saved, deletes atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
		}
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		attempts.Add(1)
		if r.Header.Get("x-api-key") != rotatedScopedKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeScopedReceipt(w, "created", int(saved.Add(1)))
	}))
	defer target.Close()
	configure := func(key string) {
		t.Helper()
		if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: key}, false, true); err != nil {
			t.Fatal(err)
		}
	}
	upload := func(op string, picks []inventory.Selection) replenish.Run {
		t.Helper()
		input := map[string]any{"operationId": op, "configRevision": s.inventoryConnection("sub2api").Revision, "policyRevision": 0, "ids": picks}
		resp := frontendRequest(s, http.MethodPost, "/api/inventory/targets/sub2api/manual-upload", input, "test")
		var run replenish.Run
		if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &run) != nil {
			t.Fatalf("upload receipt HTTP %d", resp.Code)
		}
		return run
	}
	for _, state := range []string{"pending", "available", "paused"} {
		t.Run(state, func(t *testing.T) {
			configure(fixtureScopedKey)
			item := importManualSub2Credential(t, s, "wrong-key-"+state)
			if state == "pending" {
				testsupport.LegacyPendingStock(t, s.cfg.OutputRoot, item.ID)
			}
			pick := []inventory.Selection{{ID: item.ID, Revision: item.Revision}}
			if state != "pending" {
				changes, err := s.inventory.Activate(t.Context(), pick, true)
				if err != nil || changes[0].State != "available" {
					t.Fatal("fixture activation", err)
				}
				pick[0].Revision = changes[0].Revision
				if state == "paused" {
					changes, err = s.inventory.Activate(t.Context(), pick, false)
					if err != nil || changes[0].State != "paused" {
						t.Fatal("fixture pause", err)
					}
					pick[0].Revision = changes[0].Revision
				}
			}
			before := attempts.Load()
			failed := upload("bad-"+state, pick)
			item, err := s.inventory.Get(t.Context(), item.ID)
			if err != nil || item.State != state || len(failed.Results) != 1 || failed.Accepted != 0 || attempts.Load() != before+1 {
				t.Fatalf("401 lost initial state %s or sent incorrect requests: state %s, code %s, requests %d, err %v", state, item.State, failed.Code, attempts.Load()-before, err)
			}
			pick[0].Revision = item.Revision
			response := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+item.ID+"/download", nil, "test")
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "synthetic-refresh-wrong-key-"+state) {
				t.Fatal("local material unavailable after rejected upload", response.Code)
			}
			if state == "paused" {
				response = frontendRequest(s, http.MethodPost, "/api/inventory/removal", map[string]any{"ids": pick}, "test")
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "LOCAL_REMOVED") || attempts.Load() != before+1 || deletes.Load() != 0 {
					t.Fatal("local deletion did not complete independently", response.Code)
				}
				return
			}
			configure(rotatedScopedKey)
			for range 2 {
				run := upload("retry-"+state, pick)
				if run.Accepted != 1 || len(run.Results) != 1 || run.Results[0].ID != item.ID || attempts.Load() != before+2 {
					t.Fatalf("corrected key or replay error: code %s, attempts %d", run.Code, attempts.Load()-before)
				}
			}
			response = frontendRequest(s, http.MethodGet, "/api/inventory/items/"+item.ID+"/download", nil, "test")
			if response.Code != http.StatusOK {
				t.Fatal("local material unavailable after remote save", response.Code)
			}
		})
	}
}

func TestManualCPAUploadLostReceiptStopsNamedBatch(t *testing.T) {
	s := newManualInventoryTestServer(t)
	var writes atomic.Int32
	const endpoint = "/v8/management/credentials"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cpa-private-admin-canary" {
			t.Error("incorrect management credentials")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + endpoint:
			_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC(), "files": []any{}})
		case "GET " + endpoint + "/download":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "file not found"})
		case "POST " + endpoint:
			writes.Add(1)
			var file map[string]any
			if json.NewDecoder(r.Body).Decode(&file) != nil || file["email"] != "one@example.test" || r.URL.Query().Get("name") != "one@example.test.json" || file["note"] == nil {
				t.Error("wrong credential or remote binding")
			}
			w.WriteHeader(http.StatusOK) // The target accepted the request but lost its JSON receipt.
		default:
			t.Error("unexpected target request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	saveCPAFixture(t, s, target.URL)
	var selected []inventory.Selection
	for _, name := range []string{"one", "two"} {
		account := map[string]any{"type": "codex", "email": name + "@example.test", "client_id": protocol.DefaultCodexClientID,
			"access_token": "synthetic-access-" + name, "refresh_token": "synthetic-refresh-" + name, "chatgpt_user_id": name,
			"account_id": "shared-manual-cpa", "expired": "2099-01-01T00:00:00Z"}
		data, err := json.Marshal(account)
		if err != nil {
			t.Fatal(err)
		}
		batch, err := s.inventory.Import(t.Context(), "fixture-"+name, []inventory.File{{Name: name + ".json", Data: data}})
		if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
			t.Fatal("synthetic import failed", err)
		}
		item, err := s.inventory.Get(t.Context(), batch.Results[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		selected = append(selected, inventory.Selection{ID: item.ID, Revision: item.Revision})
	}
	request := map[string]any{"operationId": "manual-cpa-receipt", "configRevision": s.inventoryConnection("cpa").Revision, "policyRevision": 0, "ids": selected}
	for range 2 {
		res := frontendRequest(s, http.MethodPost, "/api/inventory/targets/cpa/manual-upload", request, "test")
		var run replenish.Run
		if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &run) != nil || len(run.Results) != 2 ||
			run.Code != "upload_result_unknown" || run.Results[0].State != "upload_unknown" || run.Results[1].State != "not_attempted" || writes.Load() != 1 {
			t.Fatalf("status=%d result=%s writes=%d", res.Code, run.Code, writes.Load())
		}
		if strings.Contains(res.Body.String(), "synthetic-access-") || strings.Contains(res.Body.String(), "synthetic-refresh-") || strings.Contains(res.Body.String(), "cpa-private-admin-canary") {
			t.Fatal("manual upload receipt exposed protected material")
		}
	}
	item, err := s.inventory.Get(t.Context(), selected[1].ID)
	if err != nil || item.State != "available" || item.Revision != selected[1].Revision {
		t.Fatal("second available credential was touched", err)
	}
}

func TestManualUploadFinalIndexFailureKeepsReadableReceipt(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "index-failure")
	var creates atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			t.Error("unexpected request", r.Method, r.URL.Path)
		}
		writeScopedReceipt(w, "created", int(creates.Add(1)))
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey}, false, true); err != nil {
		t.Fatal(err)
	}
	// Only the update to the last-run index fails, after the numbered receipt.
	if err := os.MkdirAll(filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "last.json"), 0700); err != nil {
		t.Fatal(err)
	}
	const op = "manual-final-index"
	input := map[string]any{"operationId": op, "policyRevision": 0, "configRevision": s.inventoryConnection("sub2api").Revision,
		"ids": []inventory.Selection{{ID: item.ID, Revision: item.Revision}}}
	resp := frontendRequest(s, http.MethodPost, "/api/inventory/targets/sub2api/manual-upload", input, "test")
	var failure struct {
		Code, Outcome string
		Uncertain     bool
	}
	if resp.Code != http.StatusServiceUnavailable || json.Unmarshal(resp.Body.Bytes(), &failure) != nil || failure.Code != "run_index_unconfirmed" || failure.Outcome != "accepted" || !failure.Uncertain {
		t.Fatalf("post-commit failure reported as %#v (HTTP %d)", failure, resp.Code)
	}
	resp = frontendRequest(s, http.MethodGet, "/api/inventory/runs?target=sub2api&operationId="+op, nil, "test")
	var page struct{ Items []replenish.Run }
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &page) != nil || len(page.Items) != 1 ||
		page.Items[0].OperationID != op || page.Items[0].Accepted != 1 || len(page.Items[0].Results) != 1 ||
		page.Items[0].Results[0].Outcome != "saved" || page.Items[0].Results[0].RemoteID != "1" || creates.Load() != 1 {
		t.Fatalf("numbered receipt not readable after index failure: status=%d creates=%d", resp.Code, creates.Load())
	}
}
