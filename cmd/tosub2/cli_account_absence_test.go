package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

func TestCLIAdmissionSharesOutputRootWithAbsenceCheck(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	const owner = "shared@example.test"
	ctx := t.Context()
	root := t.TempDir()
	st, err := store.New(root)
	if err != nil {
		t.Fatal(err)
	}
	m := jobs.NewManager(ctx, 1, st, nil)
	configureAccountOperationLease(config.Config{ChatGPTBase: "https://console.synthetic.invalid"}, m)
	if err := m.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	release, err := m.HoldAbsentAccount(ctx, jobs.AccountSubject{Email: owner})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	run := func(outputRoot, email string, blocked bool) {
		t.Helper()
		cfg, err := config.Parse([]string{"--email=" + email, "--output-root=" + outputRoot, "--sub2api-out=" + filepath.Join(outputRoot, "out.json")})
		if err != nil {
			t.Fatal(err)
		}
		cfg.ChatGPTBase = "https://other.synthetic.invalid"
		var starts atomic.Int32
		handled, err := runCLIWithRunnerFactory(ctx, cfg, nil, strings.NewReader(""), io.Discard, func(config.Config, *jobs.Manager, *slog.Logger) jobs.Runner {
			return func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
				starts.Add(1)
				return errors.New("stop after synthetic admission")
			}
		})
		if !handled || blocked != errors.Is(err, accountlock.ErrBusy) || blocked && starts.Load() != 0 || !blocked && starts.Load() != 1 {
			t.Errorf("blocked=%v starts=%d err=%v", blocked, starts.Load(), err)
		}
	}
	run(root, "SHARED@Example.test", true)
	run(root, "other@example.test", false)
	run(t.TempDir(), owner, false)
	release()
	run(root, owner, false)
	if end, err := m.HoldAbsentAccount(ctx, jobs.AccountSubject{Email: owner}); end != nil || err == nil {
		t.Error("published CLI owner was not visible")
	}
}

func TestCLIAdmissionAndTrashExcludeEachOtherAcrossOrigins(t *testing.T) {
	clearCLISensitiveEnvironment(t)
	ctx, root := t.Context(), t.TempDir()
	const owner = "shared@example.test"
	st, err := store.New(root)
	if err != nil {
		t.Fatal(err)
	}
	m := jobs.NewManager(ctx, 1, st, nil)
	configureAccountOperationLease(config.Config{ChatGPTBase: "https://console.synthetic.invalid"}, m)
	for id, email := range map[string]string{"existing": owner, "other": "other@example.test"} {
		if _, err := m.Submit(jobs.Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Parse([]string{"--email=SHARED@Example.test", "--output-root=" + root})
	if err != nil {
		t.Fatal(err)
	}
	cfg.ChatGPTBase = "https://other.synthetic.invalid"
	var starts atomic.Int32
	run := func(expected error, during func()) {
		t.Helper()
		before := starts.Load()
		handled, err := runCLIWithRunnerFactory(ctx, cfg, nil, strings.NewReader(""), io.Discard, func(config.Config, *jobs.Manager, *slog.Logger) jobs.Runner {
			return func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
				starts.Add(1)
				if during != nil {
					during()
				}
				return errors.New("stop after synthetic admission")
			}
		})
		if !handled || expected != nil && (!errors.Is(err, expected) || starts.Load() != before) || expected == nil && starts.Load() != before+1 {
			t.Errorf("starts=%d err=%v expected block=%v", starts.Load()-before, err, expected)
		}
	}
	run(nil, func() {
		if n, err := m.TrashAccounts(ctx, []string{"other"}); n != 1 || err != nil {
			t.Errorf("unrelated trash blocked: %d %v", n, err)
		}
		if n, err := m.TrashAccounts(ctx, []string{"existing"}); n != 0 || !errors.Is(err, jobs.ErrTrashBusy) {
			t.Errorf("active CLI raced trash: %d %v", n, err)
		}
	})
	if _, ok := m.Get("existing"); !ok {
		t.Fatal("active CLI lost the visible account")
	}
	m.SetTrashPauseHook(func(context.Context, []*jobs.Job) error {
		run(accountlock.ErrBusy, nil)
		return nil
	})
	trash := func() string {
		t.Helper()
		if n, err := m.TrashAccounts(ctx, []string{"existing"}); err != nil || n != 1 {
			t.Fatal("trash after CLI exit", n, err)
		}
		for _, entry := range m.ListTrash() {
			if entry.Email == owner {
				return entry.ID
			}
		}
		t.Fatal("missing trash record")
		return ""
	}
	id := trash()
	m.SetTrashPauseHook(nil)
	run(jobs.ErrAccountInTrash, nil)
	if n, err := m.RestoreTrash(ctx, []string{id}); n != 1 || err != nil {
		t.Fatal("restore", n, err)
	}
	run(nil, nil)
	id = trash()
	m.SetTrashPurgeHook(func(context.Context, *jobs.TrashEntry) error { return errors.New("pause committed purge") })
	if n, err := m.PurgeTrash(ctx, []string{id}); n != 0 || err == nil {
		t.Fatal("expected pending purge")
	}
	run(jobs.ErrAccountInTrash, nil)
	m.SetTrashPurgeHook(nil)
	if n, err := m.PurgeTrash(ctx, []string{id}); n != 1 || err != nil {
		t.Fatal("resume purge", n, err)
	}
	run(nil, nil)
}
