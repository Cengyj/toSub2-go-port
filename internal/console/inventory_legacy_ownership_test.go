package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

func seedLegacyInventoryBinding(t *testing.T, s *Server, account map[string]any, target, instance, remoteID string) inventory.Item {
	t.Helper()
	raw, err := json.Marshal(account)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := s.inventory.Import(t.Context(), "binding-import", []inventory.File{{Name: "synthetic.json", Data: raw}})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
		t.Fatal("fixture import", err, batch.Status)
	}
	i, err := s.inventory.Get(t.Context(), batch.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := s.inventory.Activate(t.Context(), []inventory.Selection{{ID: i.ID, Revision: i.Revision}}, true)
	if err != nil || len(selection) != 1 || selection[0].State != "available" {
		t.Fatal("fixture activation", err)
	}
	i, err = s.inventory.Claim(t.Context(), target, instance, 1, 1, "binding-upload")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []inventory.Update{{State: "dispatching", Code: "upload_intent", Binding: "tosub2-stock-" + strings.Repeat("c", 64), Digest: strings.Repeat("d", 64)}, {State: "accepted", Code: "remote_accepted", RemoteID: remoteID}, {State: "verified", Code: "remote_verified"}} {
		i, err = s.inventory.Transition(t.Context(), i.ID, i.OperationID, u)
		if err != nil {
			t.Fatal(err)
		}
	}
	return i
}

// The account upload API reads the selected job's committed grant.
func inventoryUploadAccountID(t *testing.T, s *Server, id string, account map[string]any) string {
	t.Helper()
	job, err := s.jobs.Submit(jobs.Spec{ID: id, Email: sub2api.AccountEmail(account), ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := store.New(filepath.Join(s.cfg.OutputRoot, job.ID))
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{account}}
	if err := dir.WriteJSON(t.Context(), "sub2api-import-oauth.json", doc); err != nil {
		t.Fatal(err)
	}
	s.jobs.UpdateResult(job.ID, true, "")
	s.jobs.Emit(jobs.JobEvent{JobID: job.ID, Status: jobs.StatusSucceeded})
	return job.ID
}

func TestSub2AccountSyncWithBoundInventory(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	var writes, updatedID atomic.Int32
	var rebound atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveActiveScopedAccount(w, r, int(updatedID.Load())) {
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			t.Error("unexpected management request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["update_existing"] != true || r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("unexpected upload settings", err)
		}
		id := 42 + writes.Add(1)
		if rebound.Load() {
			id = 41
		}
		updatedID.Store(id)
		writeScopedReceipt(w, "updated", int(id))
	}))
	defer target.Close()
	account := map[string]any{"type": "codex", "email": "former@example.test", "client_id": protocol.DefaultCodexClientID,
		"access_token": "synthetic-old-access", "refresh_token": "synthetic-old-refresh", "chatgpt_user_id": "old-user", "account_id": "shared-workspace", "expired": "2099-01-01T00:00:00Z"}
	item := seedLegacyInventoryBinding(t, s, account, "sub2api", target.URL, "41")
	// A second confirmed inventory upload changes the current owner projection.
	// The first target still owns #41 and can return it in an upsert receipt.
	item, err := s.inventory.ClaimSelected(t.Context(), "cpa", "https://later.example.invalid", 2, 1, "second-upload",
		inventory.Selection{ID: item.ID, Revision: item.Revision})
	if err != nil {
		t.Fatal(err)
	}
	for _, update := range []inventory.Update{
		{State: "dispatching", Code: "upload_intent", Binding: "second-binding", Digest: strings.Repeat("e", 64)},
		{State: "accepted", Code: "remote_accepted", RemoteID: "second.json"},
	} {
		if _, err := s.inventory.Transition(t.Context(), item.ID, item.OperationID, update); err != nil {
			t.Fatal(err)
		}
	}

	// The ordinary account-management selection reads the job's committed
	// export and retains upsert behavior even after this target owns stock.
	cfg := map[string]any{"baseUrl": target.URL, "adminApiKey": fixtureScopedKey}
	if w := applyTestSub2Connection(t, s, cfg); w.Code != http.StatusOK {
		t.Fatalf("save Sub2API settings: HTTP %d", w.Code)
	}
	post := func(id string) *httptest.ResponseRecorder {
		return postWithUploadRevision(s, "/api/sub2api/upload", map[string]any{"ids": []string{id}, "config": cfg}, sub2TestHeader, "1")
	}
	job := savedManualUploadFixture(t, s, manager, "new-email-job")
	w := post(job.ID)
	if w.Code != http.StatusOK || writes.Load() != 1 {
		t.Fatalf("unrelated selected account: status=%d writes=%d response=%s", w.Code, writes.Load(), w.Body.String())
	}
	for index, test := range []struct {
		name, workspace, user, email string
		access, refresh              string
		blocked                      bool
	}{
		{"shared workspace different user", "shared-workspace", "another-user", "other@example.test", "second-access", "second-refresh", false},
		{"same email different workspace", "other-workspace", "old-user", "former@example.test", "third-access", "third-refresh", false},
		{"same member renamed and rotated", "shared-workspace", "old-user", "renamed@example.test", "new-access", "new-refresh", true},
		{"workspace-only fallback", "shared-workspace", "", "unrelated@example.test", "fourth-access", "fourth-refresh", true},
		{"different access-only grant", "shared-workspace", "", "unrelated@example.test", "fifth-access", "", false},
		{"same access-only grant", "", "", "unrelated@example.test", "synthetic-old-access", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			creds := map[string]any{"access_token": test.access, "refresh_token": test.refresh, "email": test.email, "account_id": test.workspace, "user_id": test.user}
			row := map[string]any{"platform": "openai", "type": "oauth", "credentials": creds}
			id := inventoryUploadAccountID(t, s, "ownership-"+strconv.Itoa(index), row)
			before := writes.Load()
			w := post(id)
			if !test.blocked {
				if w.Code != http.StatusOK || writes.Load() != before+1 {
					t.Fatalf("allowed account: status=%d writes=%d response=%s", w.Code, writes.Load()-before, w.Body.String())
				}
				return
			}
			var out map[string]any
			binding := (&sub2api.AuthorizationGateError{Reason: "inventory_binding"}).Error()
			grant := (&sub2api.AuthorizationGateError{Reason: "inventory_grant"}).Error()
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusConflict || writes.Load() != before ||
				out["outcome"] != "blocked" || out["qualityBlocked"] != false || out["error"] != binding && out["error"] != grant {
				t.Fatalf("conflicting account: status=%d writes=%d response=%s", w.Code, writes.Load()-before, w.Body.String())
			}
		})
	}
	if check := application.CheckInventoryOwnership(t.Context(), s.inventory, "sub2api", target.URL, "renamed@example.test", "41"); !errors.Is(check, application.ErrInventoryOwned) {
		t.Fatal("remote binding lost after account rename", check)
	}

	// Another client rebound an existing numbered row to the outgoing
	// identity. Only the committed receipt reveals what the server updated.
	rebound.Store(true)
	before := writes.Load()
	w = post(job.ID)
	var result struct {
		OK              bool
		InventoryNotice string
		Result          struct{ Updated int }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || !result.OK || result.Result.Updated != 1 || writes.Load() != before+1 || !strings.Contains(result.InventoryNotice, "#41") {
		t.Fatalf("post-write binding notice lost confirmed receipt: %+v, %v", result, err)
	}
	workflow := savedManualUploadFixture(t, s, manager, "after-authorization")
	workflow, err = manager.QueueOperation(workflow.ID, "relogin", map[string]any{"uploadAfterRelogin": true, "sub2apiConfig": cfg})
	if err != nil {
		t.Fatal(err)
	}
	before = writes.Load()
	if err := application.UploadSavedAuthorizationAtOrigin(t.Context(), s.cfg.OutputRoot, target.URL, manager, workflow, nil); err != nil || writes.Load() != before+1 {
		t.Fatalf("sync after authorization was blocked by unrelated inventory: writes=%d error=%v", writes.Load()-before, err)
	}
	saved, _ := manager.Get(workflow.ID)
	if !strings.Contains(saved.Prompt, "#41") {
		t.Fatal("post-authorization sync lost the overlapping remote ID")
	}
}

func TestLegacyCPAUploadCannotRedispatchInventoryGrantAcrossTargets(t *testing.T) {
	s, jm := newMonitorTestServer(t)
	var writes atomic.Int32
	cpaTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}))
	defer cpaTarget.Close()
	saveCPAFixture(t, s, cpaTarget.URL)
	j := cpaAccountFixture(t, s, jm, "legacy-grant", protocol.DefaultCodexClientID)
	account := map[string]any{"type": "codex", "email": j.Email, "client_id": protocol.DefaultCodexClientID,
		"access_token": "cpa-private-access-canary", "refresh_token": "cpa-private-refresh-canary", "chatgpt_user_id": "separate-user", "account_id": "account-" + j.ID}
	seedLegacyInventoryBinding(t, s, account, "sub2api", "https://first.example.invalid", "41")
	w := postWithCPARevision(s, "/api/cpa/upload", map[string]any{"ids": []string{j.ID}}, "1")
	var refusal map[string]any
	if w.Code != http.StatusConflict || writes.Load() != 0 || json.Unmarshal(w.Body.Bytes(), &refusal) != nil ||
		refusal["outcome"] != "blocked" || refusal["qualityBlocked"] != false || refusal["error"] != inventory.ErrGrantOwned.Error() {
		t.Fatalf("cross-target inventory grant was dispatched: status=%d writes=%d", w.Code, writes.Load())
	}
}

func TestLegacySub2RefusalLeavesInventoryAvailableForRetry(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "legacy-refusal")
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if requests.Add(1) == 1 {
			if r.Header.Get("x-api-key") != fixtureScopedKey {
				t.Error("initial request did not use the first saved key")
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("x-api-key") != rotatedScopedKey {
			t.Error("retry did not use the replacement key")
		}
		writeScopedReceipt(w, "created", 42)
	}))
	defer target.Close()
	material, err := s.inventory.Material(t.Context(), item.ID, item.Generation)
	if err != nil {
		t.Fatal(err)
	}
	account, err := material.Account()
	if err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{"baseUrl": target.URL, "adminApiKey": fixtureScopedKey}
	id := inventoryUploadAccountID(t, s, "retry-refused-upload", account)
	req := map[string]any{"config": cfg, "ids": []string{id}}
	post := func(revision string) *httptest.ResponseRecorder {
		return postWithUploadRevision(s, "/api/sub2api/upload", req, sub2TestHeader, revision)
	}
	if w := applyTestSub2Connection(t, s, cfg); w.Code != http.StatusOK {
		t.Fatal("initial settings", w.Code)
	}
	if w := post("1"); w.Code != http.StatusBadGateway || requests.Load() != 1 {
		t.Fatal("refusal", w.Code, requests.Load())
	}
	got, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || got.State != "available" || !got.Actions.Upload || !got.Actions.Download {
		t.Fatal("inventory after refusal", got.State, err)
	}
	cfg["adminApiKey"] = rotatedScopedKey
	if w := applyTestSub2Connection(t, s, cfg); w.Code != http.StatusOK {
		t.Fatal("corrected settings", w.Code)
	}
	assertSub2UploadDenied(t, post("1"), "SETTINGS_CONFLICT")
	if requests.Load() != 1 {
		t.Fatal("stale revision reached the remote")
	}
	if w := post("2"); w.Code != http.StatusOK || requests.Load() != 2 {
		t.Fatal("corrected configuration", w.Code, requests.Load())
	}
	got, err = s.inventory.Get(t.Context(), item.ID)
	if err != nil || got.Code != "LEGACY_UPLOAD_SAVED" || !got.Actions.Upload || got.Actions.Activate {
		t.Fatal("confirmed legacy grant", got.State, got.Code, err)
	}
}
