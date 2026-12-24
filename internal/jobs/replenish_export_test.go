package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
)

func TestReplenishExportChecksMaterialAndRestoresOnlySavedBinding(t *testing.T) {
	old := []byte(`{"type":"sub2api-data","accounts":[{"credentials":{"email":"pipeline-child@example.test","access_token":"synthetic-access-a","refresh_token":"synthetic-refresh-a","chatgpt_account_id":"fixture-workspace","plan_type":"plus"}}]}`)
	same := bytes.ReplaceAll(old, []byte("-a\""), []byte("-b\""))
	for _, tc := range []struct {
		name     string
		previous []byte
		match    bool
	}{
		{"fresh", old, true},
		{"metadata only", bytes.Replace(same, []byte("plus"), []byte("free"), 1), false},
		{"case variants", bytes.Replace(same, []byte(`"plan_type":"plus"`), []byte(`"ACCESS_TOKEN":"extension","REFRESH_TOKEN":"extension"`), 1), false},
		{"format only", append([]byte("\n"), same...), false},
		{"old access", bytes.Replace(old, []byte("access-a"), []byte("access-b"), 1), false},
		{"old refresh", bytes.Replace(old, []byte("refresh-a"), []byte("refresh-b"), 1), false},
		{"truncated at save", old, false},
		{"replaced at save", old, false},
		{"saved flag only", old, false},
		{"other operation", old, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := tc.previous
			m, disk, job, request := automaticChildFixture(t)
			path := filepath.Join(disk.Root, job.ID, "sub2api-import-oauth.json")
			if err := privatefile.EnsureDir(filepath.Dir(path)); err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Write(t.Context(), path, previous); err != nil {
				t.Fatal(err)
			}
			if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			queued, _ := m.Get(job.ID)
			if err := m.BeginReplenishExport(queued, previous); !errors.Is(err, ErrAutomaticChildChanged) {
				t.Fatal("a queued child admitted export evidence")
			}
			m.SetRunner(func(ctx context.Context, worker *Job, _ func(JobEvent)) error {
				stale := *worker
				stale.OAuthResultID = "previous-operation"
				if err := m.BeginReplenishExport(&stale, previous); !errors.Is(err, ErrAutomaticChildChanged) {
					return errors.New("a different operation supplied the preflight")
				}
				priorAttempt := *worker
				priorAttempt.Attempts--
				if err := m.BeginReplenishExport(&priorAttempt, previous); !errors.Is(err, ErrAutomaticChildChanged) {
					return errors.New("an earlier attempt supplied the preflight")
				}
				if err := m.BeginReplenishExport(worker, previous); err != nil {
					return err
				}
				if err := m.BeginReplenishExport(worker, nil); !errors.Is(err, ErrAutomaticChildChanged) {
					return errors.New("the original preflight could be discarded")
				}
				grant := issuedGrantFixture(worker.Email, "chatgpt")
				grant.Tokens.AccessToken, grant.Tokens.RefreshToken = "synthetic-access-b", "synthetic-refresh-b"
				grantPath := OAuthGrantPath(disk.Root, worker)
				if tc.name == "other operation" {
					grantPath = OAuthGrantPath(disk.Root, &stale)
				}
				if err := protocol.WriteSavedOAuthGrant(grantPath, grant); err != nil {
					return err
				}
				result, err := protocol.FinalizeSavedOAuthGrant(ctx, grant, protocol.FlowOptions{Email: worker.Email, GrantPath: grantPath, OutputPath: path})
				if err != nil {
					return err
				}
				fresh, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if err := m.UpdateReplenishResult(&stale, result.VerifiedExport(), "stale"); !errors.Is(err, ErrAutomaticChildChanged) {
					return errors.New("a different operation could announce a saved file")
				}
				if err := m.UpdateReplenishResult(&priorAttempt, result.VerifiedExport(), "stale"); !errors.Is(err, ErrAutomaticChildChanged) {
					return errors.New("an earlier attempt could announce a saved file")
				}
				if tc.name == "truncated at save" || tc.name == "replaced at save" {
					changed := fresh[:len(fresh)/2]
					if tc.name == "replaced at save" {
						changed = bytes.ReplaceAll(fresh, []byte("-b\""), []byte("-c\""))
					}
					if err := privatefile.Write(ctx, path, changed); err != nil {
						return err
					}
				}
				if tc.name == "saved flag only" {
					m.UpdateResult(job.ID, true, "saved")
				} else if err := m.UpdateReplenishResult(worker, result.VerifiedExport(), "saved"); err != nil {
					return err
				}
				if !tc.match {
					// A late notification cannot replace an inconclusive or stale
					// first save with an unrelated file that now looks fresh.
					if err := privatefile.Write(ctx, path, fresh); err != nil {
						return err
					}
					return m.UpdateReplenishResult(worker, result.VerifiedExport(), "duplicate")
				}
				return nil
			})
			m.Start()
			state := waitAutomaticChild(t, m, request.Ref, func(state AutomaticChildState) bool { return state.ConfirmedTerminal() })
			if !state.AuthorizationSaved || state.Status != "succeeded" {
				t.Fatal("login receipt was lost", state.Status)
			}
			fresh, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			check := func(manager *Manager, want bool) {
				t.Helper()
				lease := accountQueryLease(t, manager, t.Context(), job.ID)
				defer lease.Release()
				if lease.MatchesReplenishExport(sha256.Sum256(fresh)) != want || lease.MatchesReplenishExport(sha256.Sum256(previous)) {
					t.Fatal("the private binding did not identify exactly the confirmed export")
				}
				if lease.Job().replenishExportBinding != "" {
					t.Fatal("private binding escaped to a public job")
				}
			}
			check(m, tc.match)
			if err := m.Shutdown(t.Context()); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(disk.Path("job-meta.json"))
			if err != nil || bytes.Contains(data, []byte("synthetic-access-")) || bytes.Contains(data, []byte("synthetic-refresh-")) ||
				bytes.Contains(data, []byte("replenish_export_binding")) != tc.match {
				t.Fatal("unexpected private job metadata", err)
			}
			restored := NewManager(t.Context(), 1, disk, nil)
			defer restored.cancel()
			if err := restored.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			check(restored, tc.match)
		})
	}
}
