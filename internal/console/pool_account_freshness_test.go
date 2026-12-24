package console

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func TestPoolAccountSourceDoesNotStarveOtherAccountsAfterUnsentLogin(t *testing.T) {
	s, request, calls := newPoolAccountSourceFixture(t, "sub2api")
	request.Limit = 1
	older := importPoolSourceAccount(t, s, "older", nil)
	newer := importPoolSourceAccount(t, s, "newer", nil)
	check := func(want string) {
		t.Helper()
		got, err := s.poolAccountCandidates(t.Context(), request)
		if err != nil || len(got) != 1 || got[0].JobID != want {
			t.Fatal("the most recent preparation took the only slot again", err)
		}
	}
	check(newer.ID)
	first := preparePoolSourceAccount(t, s, request, accountSourceCandidate(newer), "first-unsent")
	if calls.Load() != 1 || !first.AuthorizationSaved {
		t.Fatal("fixture did not save a login without uploading it")
	}
	// Neither a preview nor a lost upload slot is another login. The
	// touched account remains eligible once it is the only choice.
	request.OperationID = "later-operation"
	check(older.ID)
	check(older.ID)
	request.Limit = 2
	got, err := s.poolAccountCandidates(t.Context(), request)
	if err != nil || len(got) != 2 || got[0].JobID != older.ID || got[1].JobID != newer.ID || calls.Load() != 1 {
		t.Fatal("an earlier unsent login was excluded permanently or performed twice", err)
	}
}

func TestPoolAccountSourceBindsNewOutputToLogin(t *testing.T) {
	for _, scenario := range []string{"fresh", "old-output", "no-proof", "replaced-before-notification", "rollback-after-save"} {
		t.Run(scenario, func(t *testing.T) {
			s, request, _ := newPoolAccountSourceFixture(t, "sub2api")
			j := importPoolSourceAccount(t, s, "prior-grant", nil)
			path := filepath.Join(s.cfg.OutputRoot, j.ID, "sub2api-import-oauth.json")
			var calls atomic.Int32
			s.jobs.SetRunner(func(ctx context.Context, worker *jobs.Job, _ func(jobs.JobEvent)) error {
				if worker.Operation != "relogin" || worker.UploadAfterRelogin {
					t.Error("account source must only request a new login")
				}
				second := calls.Add(1) == 2
				if second && scenario == "replaced-before-notification" {
					// The writer verified B. A different complete same-owner
					// export C replaces B before the saved notification. Both
					// differ from the prior A, but this job only issued B.
					return runPoolSourceAccountCommit(ctx, s, worker, func() error {
						issued, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						replacement := bytes.Replace(issued, []byte("synthetic-refresh-"+worker.OAuthResultID), []byte("synthetic-replacement"), 1)
						if bytes.Equal(issued, replacement) {
							return errors.New("fixture did not replace the verified output")
						}
						return privatefile.Write(ctx, path, replacement)
					})
				}
				if second && (scenario == "old-output" || scenario == "no-proof") {
					// A saved flag and a fresh admission ID alone must not
					// make a previously untransferred export dispatchable.
					if scenario == "old-output" {
						old, err := os.ReadFile(path)
						if err != nil {
							return err
						}
						if err := s.jobs.BeginReplenishExport(worker, old); err != nil {
							return err
						}
					}
					s.jobs.UpdateResult(worker.ID, true, "synthetic saved flag")
					return nil
				}
				return runPoolSourceAccount(ctx, s, worker)
			})
			first := preparePoolSourceAccount(t, s, request, accountSourceCandidate(j), "prior-login")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := s.poolAccountCandidates(t.Context(), request)
			if err != nil || len(rows) != 1 || rows[0].AuthorizationID != first.AuthorizationID {
				t.Fatal("untransferred earlier authorization lost its account", err)
			}
			p, err := s.preparePoolAccount(t.Context(), request, rows[0], "next-login")
			if err != nil {
				t.Fatal(err)
			}
			for until := time.Now().Add(8 * time.Second); !p.Settled && time.Now().Before(until); {
				time.Sleep(5 * time.Millisecond)
				p, err = s.inspectPoolAccount(t.Context(), request, p)
				if err != nil {
					t.Fatal(err)
				}
			}
			if !p.Settled || p.AuthorizationID == first.AuthorizationID || calls.Load() != 2 {
				t.Fatal("second child did not finish a separate login")
			}
			if scenario == "rollback-after-save" {
				if err := privatefile.Write(t.Context(), path, before); err != nil {
					t.Fatal(err)
				}
			}
			lease, err := s.acquirePoolAccount(t.Context(), request, p)
			if lease != nil {
				lease.Release()
			}
			if scenario == "fresh" {
				if lease == nil || err != nil || !p.AuthorizationSaved {
					t.Fatal("fresh authorization failed the ownership check", err)
				}
			} else if lease != nil || !errors.Is(err, replenish.ErrAccountAuthorizationUnconfirmed) {
				t.Fatal("unverified export was admitted as the second child's grant", err)
			}
			if !s.jobs.ActivitySnapshot().Drained {
				t.Fatal("authorization check leaked ownership")
			}
		})
	}
}
