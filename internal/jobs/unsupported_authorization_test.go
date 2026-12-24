package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func TestUnsupportedAuthorizationKeptInDirectoryWithoutGrantReuse(t *testing.T) {
	for _, where := range []string{"metadata", "metadata-with-codex-client", "client", "extra", "persisted-default-with-foreign-client"} {
		t.Run(where, func(t *testing.T) {
			st, _ := store.New(t.TempDir())
			const email = "old@example.test"
			method, client, extra := "", "", map[string]any{}
			switch where {
			case "metadata":
				method = "retired"
			case "metadata-with-codex-client":
				method, client = "retired", protocol.DefaultCodexClientID
			case "client":
				client = "unknown-client"
			case "extra":
				extra["client_id"] = "unknown-client"
			case "persisted-default-with-foreign-client":
				method = "chatgpt"
				client = "unknown-client"
			}
			j := &Job{ID: "old", Email: email, Status: StatusSucceeded, AuthorizationMethod: method, ResultSaved: true}
			good := &Job{ID: "unrelated", Email: "other@example.test", Status: StatusImported, AuthorizationMethod: "chatgpt"}
			if err := st.WriteJSON(t.Context(), "job-meta.json", map[string]any{"version": 1, "jobs": []any{jobMetadata(j), jobMetadata(good)}}); err != nil {
				t.Fatal(err)
			}
			artifacts, _ := store.New(st.Path(j.ID))
			if err := artifacts.WriteJSON(t.Context(), "sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]string{"email": email, "client_id": client}, "extra": extra}}}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				m := NewManager(t.Context(), 1, st, nil)
				defer m.cancel()
				if err := m.Restore(t.Context()); err != nil {
					t.Fatal(err)
				}
				if valid, ok := m.Get(good.ID); !ok || valid.AuthorizationMethod != "chatgpt" {
					t.Fatal("unrelated account lost")
				}
				old, ok := m.Get(j.ID)
				if !ok || old.AuthorizationMethod != "unsupported" || old.ResultSaved || len(m.pending) != 0 {
					t.Fatal("unsupported grant became eligible")
				}
				requested := map[string]any{"authorizationMethod": "chatgpt"}
				if _, err := m.QueueAutoRepair(j.ID, []int{1}, "backend"); err == nil {
					t.Fatal("automatic re-login admitted")
				}
				if _, err := m.RetryWithValues(j.ID, requested); err == nil {
					t.Fatal("retry relabeled unknown grant")
				}
				if _, err := m.QueueOperation(j.ID, "refresh", requested); err == nil {
					t.Fatal("refresh relabeled unknown grant")
				}
				if _, err := m.Update(j.ID, requested); err == nil {
					t.Fatal("metadata update relabeled unknown grant")
				}
				if m.Input(j.ID, requested) {
					t.Fatal("compatibility input relabeled unknown grant")
				}
				if after, _ := m.Get(j.ID); !reflect.DeepEqual(old, after) {
					t.Fatal("rejected action modified persisted identity")
				}
				fresh, err := m.QueueOperation(j.ID, "relogin", nil)
				if err != nil || fresh.ResultSaved || fresh.AuthorizationMethod != "chatgpt" || fresh.OAuthResultID == "" {
					t.Fatal("independent re-login not available", err)
				}
				m.Cancel(j.ID)
				if canceled, _ := m.Get(j.ID); canceled.AuthorizationMethod != "unsupported" || canceled.ResultSaved {
					t.Fatal("canceled login advertised a usable grant")
				}
				if _, err := m.QueueAutoRepair(j.ID, []int{1}, "backend"); err == nil {
					t.Fatal("canceled login made old authorization eligible for automatic repair")
				}
				if _, err := m.QueueOperation(j.ID, "refresh", nil); err == nil {
					t.Fatal("canceled login made old authorization eligible for refresh")
				}
			}
		})
	}
}

func TestUnsupportedAuthorizationBeforeAdmission(t *testing.T) {
	m, _, j, request := automaticChildFixture(t)
	m.jobs[j.ID].AuthorizationMethod = "retired"
	request.Values = map[string]any{"authorizationMethod": "chatgpt"}
	if state, err := m.QueueAutomaticChild(t.Context(), request); err == nil || state.Admitted {
		t.Fatal("new automatic intent overrode unknown method")
	}
	if _, err := m.AutomaticChild(t.Context(), request.Ref); !errors.Is(err, ErrAutomaticChildNotFound) {
		t.Fatal("persisted an intent for an unsupported account", err)
	}
}

func TestUnknownAuthorizationRejectedBeforePromptMutation(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	defer m.cancel()
	j := &Job{ID: "old", Email: "old@example.test", Status: "phone", AuthorizationMethod: "chatgpt"}
	m.jobs[j.ID] = j
	bad := map[string]any{"authorizationMethod": "retired"}
	if m.Input(j.ID, bad) {
		t.Fatal("inactive input accepted unsupported authorization")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.active[j.ID] = &executionAttempt{cancel: cancel}
	if _, err := m.SwitchOperation(ctx, j.ID, "setup-2fa", bad); err == nil || ctx.Err() != nil {
		t.Fatal("unsupported request canceled active prompt")
	}
}

func TestUnsupportedOldExportCannotSuppressFreshGrantRecovery(t *testing.T) {
	st, _ := store.New(t.TempDir())
	j := &Job{ID: "renewed", Email: "new@example.test", Status: StatusRunning, Operation: "relogin", AuthorizationMethod: "chatgpt"}
	beginOAuthResult(j)
	if err := st.WriteJSON(t.Context(), "job-meta.json", map[string]any{"version": 1, "jobs": []any{jobMetadata(j)}}); err != nil {
		t.Fatal(err)
	}
	artifacts, _ := store.New(st.Path(j.ID))
	if err := artifacts.WriteJSON(t.Context(), "sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]string{"email": j.Email, "client_id": "unknown-client"}}}}); err != nil {
		t.Fatal(err)
	}
	if err := protocol.WriteSavedOAuthGrant(OAuthGrantPath(st.Root, j), issuedGrantFixture(j.Email, "chatgpt")); err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	defer m.cancel()
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, ok := m.Get(j.ID)
	if !ok || current.AuthorizationMethod != "chatgpt" || current.ResultSaved || current.Status != "resume_available" {
		t.Fatal("fresh local recovery lost or old grant exposed")
	}
	local, err := m.Retry(j.ID)
	if err != nil || local.Operation != "resume" || local.OAuthResultID != j.OAuthResultID || local.ResultSaved {
		t.Fatal("current grant recovery was not isolated from old output", err)
	}
	if err := artifacts.WriteJSON(t.Context(), "sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]string{"email": j.Email, "client_id": protocol.DefaultCodexClientID}}}}); err != nil {
		t.Fatal(err)
	}
	m.UpdateResult(j.ID, true, "")
	m.Cancel(j.ID)
	if err := os.Remove(OAuthGrantPath(st.Root, j)); err != nil {
		t.Fatal(err)
	}
	next := NewManager(t.Context(), 1, st, nil)
	defer next.cancel()
	if err := next.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	ready, _ := next.Get(j.ID)
	if !ready.ResultSaved || ready.AuthorizationMethod != "chatgpt" {
		t.Fatal("confirmed replacement stayed blocked")
	}
}

func TestUnsupportedAuthorizationInputShapes(t *testing.T) {
	for _, method := range []any{"retired", AuthorizationMethodUnsupported, "", " ChatGPT ", "CHATGPT", nil, true, 1, map[string]any{}, []any{}} {
		values := map[string]any{"authorizationMethod": method}
		if _, err := AuthorizationMethodForValues("", values); err == nil {
			t.Fatalf("explicit invalid method accepted: %T", method)
		}
	}
	for _, values := range []map[string]any{nil, {}, {"authorizationMethod": "chatgpt"}} {
		if got, err := AuthorizationMethodForValues("", values); err != nil || got != "chatgpt" {
			t.Fatal("default or explicit supported method rejected", err)
		}
	}
}

func TestUnsupportedAuthorizationFreshExportSurvivesInterruptedCompletion(t *testing.T) {
	for _, outcome := range []string{"confirmed", "failed", "unconfirmed"} {
		t.Run(outcome, func(t *testing.T) {
			st, _ := store.New(t.TempDir())
			j := &Job{ID: "renewed", Email: "new@example.test", Status: StatusRunning, Operation: "relogin", AuthorizationMethod: AuthorizationMethodChatGPT, unsupportedOutput: true}
			beginOAuthResult(j)
			m := NewManager(t.Context(), 1, st, nil)
			defer m.cancel()
			m.jobs[j.ID] = j
			if err := m.persistLocked(); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(st.Path(j.ID), "sub2api-import-oauth.json")
			grant := issuedGrantFixture(j.Email, "chatgpt")
			options := protocol.FlowOptions{Email: j.Email, GrantPath: OAuthGrantPath(st.Root, j), OutputPath: output, CommitExport: m.OAuthReplacementCommit(j)}
			if err := protocol.WriteSavedOAuthGrant(options.GrantPath, grant); err != nil {
				t.Fatal(err)
			}
			if outcome != "confirmed" {
				injected := errors.New("injected rejection")
				if outcome == "unconfirmed" {
					injected = store.ErrDurabilityUncertain
				}
				m.metadataWriter = func(ctx context.Context, name string, value any) error {
					if _, err := os.Stat(output); err != nil {
						t.Fatal("metadata commit preceded the export write")
					}
					if outcome == "unconfirmed" {
						if err := st.WriteJSON(ctx, name, value); err != nil {
							t.Fatal(err)
						}
					}
					return injected
				}
				if _, err := protocol.FinalizeSavedOAuthGrant(t.Context(), grant, options); !errors.Is(err, injected) || !j.unsupportedOutput || j.ResultSaved {
					t.Fatal("failed commit incorrectly acknowledged the replacement", err)
				}
				if saved, err := protocol.ReadSavedOAuthGrant(options.GrantPath); err != nil || saved != grant {
					t.Fatal("failed commit lost recovery evidence")
				}
				recovered := NewManager(t.Context(), 1, st, nil)
				defer recovered.cancel()
				if err := recovered.Restore(t.Context()); err != nil {
					t.Fatal(err)
				}
				current, _ := recovered.Get(j.ID)
				if current.Status != "resume_available" || current.OAuthResultID != j.OAuthResultID || len(recovered.pending) != 0 {
					t.Fatal("local completion unavailable after restart")
				}
				resumed, err := recovered.Retry(j.ID)
				if err != nil || resumed.Operation != "resume" || OAuthGrantPath(st.Root, resumed) != options.GrantPath {
					t.Fatal("local completion would start a new login", err)
				}
				options.CommitExport = recovered.OAuthReplacementCommit(resumed)
			}
			if _, err := protocol.FinalizeSavedOAuthGrant(t.Context(), grant, options); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(options.GrantPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("confirmed replacement did not retire the issued grant")
			}
			// The process exits before the worker can call UpdateResult.
			next := NewManager(t.Context(), 1, st, nil)
			defer next.cancel()
			if err := next.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			ready, _ := next.Get(j.ID)
			if !ready.ResultSaved || ready.AuthorizationMethod != AuthorizationMethodChatGPT || ready.Status == "resume_available" || len(next.pending) != 0 {
				t.Fatal("fresh durable export became inaccessible after grant retirement")
			}
		})
	}
}

func TestUnsupportedAuthorizationReplacementBelongsToOneOperation(t *testing.T) {
	st, _ := store.New(t.TempDir())
	m := NewManager(t.Context(), 1, st, nil)
	defer m.cancel()
	j := &Job{ID: "renewed", Email: "new@example.test", Operation: "relogin", AuthorizationMethod: AuthorizationMethodChatGPT}
	if m.OAuthReplacementCommit(j) != nil {
		t.Fatal("ordinary jobs should need no additional write")
	}
	j.unsupportedOutput = true
	m.jobs[j.ID] = j
	beginOAuthResult(j)
	commit := m.OAuthReplacementCommit(j)
	beginOAuthResult(j)
	if err := commit(); err == nil || !j.unsupportedOutput {
		t.Fatal("late callback unblocked another attempt")
	}
}
