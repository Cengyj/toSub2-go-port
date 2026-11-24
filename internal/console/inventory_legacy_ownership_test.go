package console

import (
	"context"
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
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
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

func TestLegacyUploadAndRepairGuardInventoryBindingAfterRemoteRename(t *testing.T) {
	s, jm, base := prepareSMSFlow(t, 2000)
	var reads, writes atomic.Int32
	email := "current@example.test"
	row := map[string]any{"id": 41, "platform": "openai", "type": "oauth", "name": email, "status": "error", "credentials": map[string]any{"email": email}}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
			w.WriteHeader(409)
			return
		}
		reads.Add(1)
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"items": []any{row}, "pages": 1, "total": 1}})
		case "/api/v1/admin/accounts/41":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": row})
		default:
			t.Errorf("unexpected lookup %s", r.URL.Path)
		}
	}))
	defer target.Close()
	account := map[string]any{"type": "codex", "email": "former@example.test", "client_id": protocol.DefaultCodexClientID,
		"access_token": "synthetic-old-access", "refresh_token": "synthetic-old-refresh", "chatgpt_user_id": "old-user", "account_id": "shared-workspace", "expired": "2099-01-01T00:00:00Z"}
	seedLegacyInventoryBinding(t, s, account, "sub2api", target.URL, "41")
	jm.SetRunner(func(ctx context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
		if err := writeFlowExport(s.cfg.OutputRoot, j.ID, j.Email); err != nil {
			return err
		}
		jm.UpdateResult(j.ID, true, "")
		return nil
	})
	jm.Start()
	j, err := jm.Submit(jobs.Spec{ID: "new-email-job", Email: email})
	if err != nil {
		t.Fatal(err)
	}
	waitConsoleState(t, jm, j.ID, func(j *jobs.Job) bool { return j.Status == jobs.StatusSucceeded })
	status, _ := consoleHTTPPost(t, base, "/api/sub2api/upload", map[string]any{"ids": []string{j.ID}, "config": map[string]any{"baseUrl": target.URL, "adminApiKey": "fixture-admin-key"}})
	if status < 400 || reads.Load() < 2 || writes.Load() != 0 {
		t.Fatalf("manual upload status=%d remote reads=%d writes=%d", status, reads.Load(), writes.Load())
	}
	hooks := s.monitorHooks(sub2api.Config{BaseURL: target.URL, APIKey: "fixture-admin-key"})
	renamed := []sub2api.RemoteAccount{{ID: 41, Email: email, Status: "error"}}
	decision, err := hooks.Evaluate(t.Context(), email, renamed)
	if err != nil || decision.Action != sub2api.ActionIneligible || decision.Reason != application.ErrInventoryOwned.Error() {
		t.Fatal("monitor admitted bound account", decision.Action, err)
	}
	if err := hooks.StartRepair(t.Context(), email, renamed); !errors.Is(err, application.ErrInventoryOwned) {
		t.Fatal("repair did not recheck resolved id", err)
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
