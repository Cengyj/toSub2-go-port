package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
)

func seedLegacyInventoryBinding(t *testing.T, s *Server, account map[string]any, target, instance, remoteID string) inventory.Item {
	t.Helper()
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s.inventory = inventory.New(s.cfg.OutputRoot, protector)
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
	job := savedManualUploadFixture(t, s, manager, "new-email-job")
	w := frontendRequest(s, http.MethodPost, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": cfg}, "test")
	if w.Code != http.StatusOK || writes.Load() != 1 {
		t.Fatalf("unrelated selected account: status=%d writes=%d response=%s", w.Code, writes.Load(), w.Body.String())
	}
	for _, test := range []struct {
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
			before := writes.Load()
			w := frontendRequest(s, http.MethodPost, "/api/sub2api/upload", map[string]any{"config": cfg, "payload": map[string]any{"accounts": []any{row}}}, "test")
			if !test.blocked {
				if w.Code != http.StatusOK || writes.Load() != before+1 {
					t.Fatalf("allowed account: status=%d writes=%d response=%s", w.Code, writes.Load()-before, w.Body.String())
				}
				return
			}
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusConflict || writes.Load() != before || out["outcome"] != "blocked" || out["qualityBlocked"] != false {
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
	w = frontendRequest(s, http.MethodPost, "/api/sub2api/upload", map[string]any{"ids": []string{job.ID}, "config": cfg}, "test")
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
	w := frontendRequest(s, http.MethodPost, "/api/cpa/upload", map[string]any{"ids": []string{j.ID}}, "test")
	if w.Code < 400 || writes.Load() != 0 {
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
			w.WriteHeader(http.StatusUnauthorized)
			return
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
	req := map[string]any{"config": cfg, "payload": map[string]any{"accounts": []any{account}}}
	post := func() int { return frontendRequest(s, http.MethodPost, "/api/sub2api/upload", req, "test").Code }
	if status := post(); status != http.StatusBadGateway || requests.Load() != 1 {
		t.Fatal("refusal", status, requests.Load())
	}
	got, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || got.State != "available" || !got.Actions.Upload || !got.Actions.Download {
		t.Fatal("inventory after refusal", got.State, err)
	}
	cfg["adminApiKey"] = rotatedScopedKey
	if status := post(); status != http.StatusOK || requests.Load() != 2 {
		t.Fatal("corrected configuration", status, requests.Load())
	}
	got, err = s.inventory.Get(t.Context(), item.ID)
	if err != nil || got.Code != "LEGACY_UPLOAD_SAVED" || !got.Actions.Upload || got.Actions.Activate {
		t.Fatal("confirmed legacy grant", got.State, got.Code, err)
	}
}
