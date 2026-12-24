package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/store"
)

func inventoryGuardFixture(t *testing.T) (*Manager, string) {
	t.Helper()
	disk, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, disk, nil)
	t.Cleanup(m.cancel)
	m.jobs["old"] = &Job{ID: "old", Email: "USER@example.test", CreatedAt: time.Unix(1, 0)}
	m.jobs["new"] = &Job{ID: "new", Email: "user@example.test", CreatedAt: time.Unix(2, 0)}
	m.jobs["other"] = &Job{ID: "other", Email: "other@example.test"}
	dir := filepath.Join(disk.Root, "old")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return m, filepath.Join(dir, refreshRecoveryFilename)
}

func TestCheckRefreshRecoveryRetainedSibling(t *testing.T) {
	m, marker := inventoryGuardFixture(t)
	const email = "user@example.test"
	if err := m.CheckRefreshRecovery(email); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("invalid synthetic grant"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{email, "USER@EXAMPLE.TEST", "uſer@example.test"} {
		// Unicode simple folding includes a long s, unlike lowercasing.
		if err := m.CheckRefreshRecovery(account); err == nil || err.Error() != "授权刷新有未完成的恢复记录" {
			t.Fatal("missing or unsafe recovery warning", err)
		}
	}
	for _, account := range []string{"other@example.test", "absent@example.test"} {
		if err := m.CheckRefreshRecovery(account); err != nil {
			t.Fatal("unrelated account was blocked", err)
		}
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "invalid synthetic grant" {
		t.Fatal("read-only admission changed recovery evidence", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := m.CheckRefreshRecovery(email); err != nil {
		t.Fatal("cleared evidence still blocks a new admission", err)
	}
	if err := os.Mkdir(marker, 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.CheckRefreshRecovery(email); err == nil {
		t.Fatal("an unreadable recovery document was treated as absent")
	}
}

func TestCheckRefreshRecoveryUsesNormalizedAccount(t *testing.T) {
	m, marker := inventoryGuardFixture(t)
	if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ saved, requested string }{
		{" user@example.test ", "user@example.test"},
		{"USER@example.test", "\tuser@example.test\n"},
		{"\u00a0UsEr@example.test", "USER@example.test\u3000"},
		{"İd@example.test", "id@example.test"},
	} {
		m.jobs["old"].Email = tc.saved
		if emailKey(tc.saved) != emailKey(tc.requested) {
			t.Fatal("fixture is not a same-account pair")
		}
		if _, ok := m.FindByEmail(tc.requested); !ok {
			t.Fatal("retained job missing from account lookup")
		}
		if err := m.CheckRefreshRecovery(tc.requested); err == nil {
			t.Error("recovery marker on a normalized sibling was ignored")
		}
	}
}

func TestCheckRefreshRecoveryConcurrentReplacement(t *testing.T) {
	m, marker := inventoryGuardFixture(t)
	if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Go(func() {
		<-start
		for i := range 100 {
			m.mu.Lock()
			m.jobs["old"].Email = []string{"user@example.test", "USER@example.test"}[i%2]
			m.jobs["new"] = &Job{ID: "new", Email: "user@example.test", CreatedAt: time.Unix(int64(i+2), 0)}
			m.mu.Unlock()
		}
	})
	close(start)
	for range 100 {
		if err := m.CheckRefreshRecovery("user@example.test"); err == nil {
			t.Error("an unchanged historical marker was masked by a newer job")
			break
		}
	}
	wg.Wait()
}

func TestCheckInventoryAccountHistoricalActivity(t *testing.T) {
	for _, scenario := range []string{"queued", "pending-input", "active", "canceling", "unrelated", "idle"} {
		t.Run(scenario, func(t *testing.T) {
			m, _ := inventoryGuardFixture(t)
			m.SetCredentialStore(credentials.NewMemoryStore())
			old := m.jobs["old"]
			old.Email = "  uſer@example.test\n"
			switch scenario {
			case "queued":
				old.Status = StatusQueued
			case "pending-input":
				old.Status = "working"
				m.pending = append(m.pending, old)
			case "active", "canceling":
				old.Status = StatusRunning
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				m.active[old.ID] = &executionAttempt{ctx: ctx, cancel: cancel}
				if scenario == "canceling" {
					cancel()
					old.Status = StatusCanceled
				}
			case "unrelated":
				m.pending = append(m.pending, m.jobs["other"])
			}
			busy, err := m.CheckInventoryAccount(t.Context(), "user@example.test")
			if err != nil || busy != (scenario != "idle" && scenario != "unrelated") {
				t.Fatal("wrong inventory admission for retained job", busy, err)
			}
			if err := m.CheckRefreshRecovery("user@example.test"); err != nil {
				t.Fatal("activity alone was misreported as recovery evidence", err)
			}
		})
	}
}

func TestCheckInventoryAccountRetainsExportBoundary(t *testing.T) {
	m, _ := inventoryGuardFixture(t)
	m.jobs["old"].Status = StatusQueued
	m.jobs["old"].TOTPRecoveryPending = true
	m.SetCredentialStore(credentials.NewMemoryStore())
	if busy, err := m.CheckInventoryAccount(t.Context(), "user@example.test"); busy || !errors.Is(err, ErrTOTPRecoveryPending) {
		t.Fatal("busy status hid an account export quarantine", busy, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if busy, err := m.CheckInventoryAccount(ctx, "absent@example.test"); busy || !errors.Is(err, context.Canceled) {
		t.Fatal("canceled admission accepted an external account", busy, err)
	}
}

func TestCheckRefreshRecoveryUnreadableParent(t *testing.T) {
	m, marker := inventoryGuardFixture(t)
	dir := filepath.Dir(marker)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	// A loop in an ancestor makes Lstat fail, even as a privileged user.
	if err := os.Symlink(filepath.Base(dir), dir); err != nil {
		t.Skip("cannot create a synthetic symlink loop on this platform")
	}
	if _, err := os.Lstat(marker); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Skip("filesystem does not report an indeterminate lookup for this loop")
	}
	if err := m.CheckRefreshRecovery("user@example.test"); err == nil {
		t.Fatal("an indeterminate recovery lookup was treated as absent")
	}
}

func TestInventoryTOTPGuardRechecksNormalizedPeers(t *testing.T) {
	m, _ := inventoryGuardFixture(t)
	vault := &exportCapturedVault{Store: credentials.NewMemoryStore(), entered: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(vault.finish)
	m.SetCredentialStore(vault)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- m.CheckTOTPExportEmailContext(ctx, " USER@EXAMPLE.TEST ") }()
	select {
	case <-vault.entered:
	case <-time.After(time.Second):
		t.Fatal("did not reach the protected read")
	}
	m.mu.Lock()
	m.jobs["old"].TOTPRecoveryPending = true
	m.mu.Unlock()
	vault.finish()
	if err := <-done; !errors.Is(err, ErrCredentialReadSuperseded) {
		t.Fatal("changed historical job was accepted", err)
	}
	if err := m.CheckTOTPExportEmailContext(t.Context(), " user@example.test "); !errors.Is(err, ErrTOTPRecoveryPending) {
		t.Fatal("pending peer was ignored at initial admission", err)
	}
}

func TestCheckInventoryAccountAfterVaultRead(t *testing.T) {
	for _, scenario := range []string{"changed-overrides-busy", "late-pending", "late-marker"} {
		t.Run(scenario, func(t *testing.T) {
			m, marker := inventoryGuardFixture(t)
			// Legacy folding covers ownership and refresh evidence. It is
			// intentionally wider than the scheduler's TOTP generation.
			m.jobs["old"].Email = " uſer@example.test "
			vault := &exportCapturedVault{Store: credentials.NewMemoryStore(), entered: make(chan struct{}), release: make(chan struct{})}
			t.Cleanup(vault.finish)
			m.SetCredentialStore(vault)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			type result struct {
				busy bool
				err  error
			}
			done := make(chan result, 1)
			go func() {
				busy, err := m.CheckInventoryAccount(ctx, "USER@example.test")
				done <- result{busy, err}
			}()
			select {
			case <-vault.entered:
			case <-time.After(time.Second):
				t.Fatal("did not enter protected read")
			}
			if scenario == "late-marker" {
				if err := os.WriteFile(marker, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				m.mu.Lock()
				m.pending = []*Job{m.jobs["old"]}
				if scenario == "changed-overrides-busy" {
					m.jobs["new"].TOTPRecoveryPending = true
				}
				m.mu.Unlock()
			}
			vault.finish()
			got := <-done
			if vault.calls.Load() != 1 {
				t.Fatal("unexpected protected read count")
			}
			switch scenario {
			case "changed-overrides-busy":
				if got.busy || !errors.Is(got.err, ErrCredentialReadSuperseded) {
					t.Fatal("busy hid a changed TOTP generation", got.err)
				}
			case "late-pending":
				if !got.busy || got.err != nil {
					t.Fatal("late queued owner was ignored", got.err)
				}
			case "late-marker":
				if got.busy || got.err == nil || got.err.Error() != "授权刷新有未完成的恢复记录" {
					t.Fatal("late historical recovery marker was ignored", got.err)
				}
			}
		})
	}
}
