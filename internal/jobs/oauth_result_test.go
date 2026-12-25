package jobs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func TestIndependentOAuthOperationCannotAdoptOlderIssuedResult(t *testing.T) {
	for _, action := range []string{"queue", "requeue"} {
		t.Run(action, func(t *testing.T) {
			st, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			m := NewManager(t.Context(), 1, st, nil)
			job, err := m.Submit(Spec{ID: "issued-result", Email: "owner@example.test", Operation: "relogin", Input: map[string]any{"authorizationMethod": "chatgpt"}})
			if err != nil {
				t.Fatal(err)
			}
			m.Cancel(job.ID)
			oldPath := OAuthGrantPath(st.Root, job)
			grant := issuedGrantFixture(job.Email, "chatgpt")
			if err := protocol.WriteSavedOAuthGrant(oldPath, grant); err != nil {
				t.Fatal(err)
			}
			legacyPath := filepath.Join(st.Root, job.ID, "oauth-grant.json")
			if err := protocol.WriteSavedOAuthGrant(legacyPath, grant); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(oldPath)
			assertInactiveInputRejected(t, m, job.ID, map[string]any{"password": "delayed-password"})
			var fresh *Job
			switch action {
			case "queue":
				fresh, err = m.QueueOperation(job.ID, "relogin", map[string]any{"authorizationMethod": "chatgpt"})
			case "requeue":
				fresh, err = m.Requeue(job.ID, "relogin")
			}
			if err != nil || fresh.OAuthResultID == "" || fresh.OAuthResultID == job.OAuthResultID || OAuthGrantPath(st.Root, fresh) == oldPath {
				t.Fatal("independent login reused the old issued-result path", err)
			}
			if err := m.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			// Restart between admission and network dispatch cannot convert the
			// older provider's grant into this new operation's completion.
			restored := NewManager(t.Context(), 1, st, nil)
			defer restored.Shutdown(context.Background())
			if err := restored.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			current, _ := restored.Get(job.ID)
			if current.OAuthResultID != fresh.OAuthResultID || current.Operation != "relogin" || current.Status == "resume_available" {
				t.Fatal("restart adopted an older issued result")
			}
			restored.Cancel(job.ID)
			retried, err := restored.Retry(job.ID)
			if err != nil || retried.Operation == "resume" || retried.OAuthResultID == fresh.OAuthResultID {
				t.Fatal("failed independent operation retried an older issued result", err)
			}
			for _, path := range []string{oldPath, legacyPath} {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatal("older issued tokens were deleted or overwritten")
				}
			}
		})
	}
}

func TestCurrentIssuedOAuthResultKeepsItsPathAcrossLocalCompletion(t *testing.T) {
	st, _ := store.New(t.TempDir())
	m := NewManager(t.Context(), 1, st, nil)
	job, err := m.Submit(Spec{ID: "current-issued", Email: "owner@example.test", Operation: "relogin"})
	if err != nil {
		t.Fatal(err)
	}
	m.Cancel(job.ID)
	path := OAuthGrantPath(st.Root, job)
	if err := protocol.WriteSavedOAuthGrant(path, issuedGrantFixture(job.Email, "chatgpt")); err != nil {
		t.Fatal(err)
	}
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	restored := NewManager(t.Context(), 1, st, nil)
	defer restored.Shutdown(context.Background())
	if err := restored.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, _ := restored.Get(job.ID)
	if current.Status != "resume_available" || OAuthGrantPath(st.Root, current) != path {
		t.Fatal("current issued tokens lost the local completion path")
	}
	retried, err := restored.Retry(job.ID)
	if err != nil || retried.Operation != "resume" || OAuthGrantPath(st.Root, retried) != path {
		t.Fatal("local completion created a new result or login", err)
	}
}

func TestUnboundOAuthGrantNeverBecomesAConsoleResult(t *testing.T) {
	const id, email = "unbound-result", "unbound@example.test"
	for _, live := range []bool{false, true} {
		for _, tc := range []struct {
			name, status string
			output       bool
		}{
			{"no-metadata", "", false},
			{"standalone-export", "", true},
			{"imported", StatusImported, false},
			{"failed", StatusFailed, false},
			{"stale-resume", "resume_available", false},
			{"stale-resume-with-download", "resume_available", true},
		} {
			t.Run(map[bool]string{false: "startup", true: "discovery"}[live]+"/"+tc.name, func(t *testing.T) {
				st, err := store.New(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				dir, err := store.New(st.Path(id))
				if err != nil {
					t.Fatal(err)
				}
				if tc.status != "" {
					row := map[string]any{"id": id, "email": email, "status": tc.status}
					if tc.status == "resume_available" {
						row["operation"] = "resume"
					}
					if err := dir.WriteJSON(t.Context(), "job-meta.json", jobMetadataFixture(row)); err != nil {
						t.Fatal(err)
					}
				}
				if tc.output {
					if err := dir.WriteJSON(t.Context(), "sub2api-import-oauth.json", map[string]any{
						"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]any{"email": email}}},
					}); err != nil {
						t.Fatal(err)
					}
				}
				path := dir.Path("oauth-grant.json")
				if err := protocol.WriteSavedOAuthGrant(path, issuedGrantFixture(email, "chatgpt")); err != nil {
					t.Fatal(err)
				}
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				m := NewManager(t.Context(), 1, st, nil)
				defer m.cancel()
				if live {
					err = m.SyncOutputs(t.Context(), true)
				} else {
					err = m.Restore(t.Context())
				}
				if err != nil {
					t.Fatal(err)
				}
				job, exists := m.Get(id)
				if tc.status == "" && !tc.output {
					if exists {
						t.Error("unbound grant alone created an account")
					}
				} else if !exists || job.Status == "resume_available" || job.Stage == "invalid_oauth_result" || job.ResultSaved != tc.output || m.QueuePosition(id) != 0 {
					t.Error("unbound grant changed the recovery route, account availability or prior export")
				} else if tc.status == StatusFailed {
					retried, err := m.Retry(id)
					if err != nil || retried.Operation == "resume" || retried.OAuthResultID == "" {
						t.Error("explicit retry selected the unbound grant", err)
					}
				} else if tc.status == StatusImported && job.Status != StatusImported {
					t.Error("imported account was invalidated")
				}
				if OAuthGrantPath(st.Root, &Job{ID: id}) != "" || savedOAuthGrantAvailable(st.Root, id, email, "") {
					t.Error("a result without an operation ID is addressable")
				}
				if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
					t.Error("unbound grant was modified or removed", err)
				}
			})
		}
	}
}
