//go:build darwin || linux

package replenish

import (
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRunDirectoryUnavailableAndRestored(t *testing.T) {
	s := historyService(t, t.TempDir())
	row := historyRun(1)
	writeHistoryRun(t, s, row)
	dir := s.runDir(row.Target)
	load := func() {
		t.Helper()
		rows, total, err := s.Runs(row.Target, "", 1, 10)
		if err != nil || total != 1 || len(rows) != 1 || rows[0].OperationID != row.OperationID {
			t.Fatal("history unavailable", err, total)
		}
	}
	load()
	if err := os.Rename(dir, dir+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(dir, 0600); err != nil {
		t.Fatal(err)
	}
	// A directory can change after the initial Stat but before enumeration.
	// Test the platform walk directly as well as the public read paths.
	ctx := t.Context()
	done := make(chan error, 1)
	go func() { done <- walkRunFiles(ctx, dir, nil) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrStorage) {
			t.Fatal("expected a directory read failure", err)
		}
	case <-time.After(5 * time.Second):
		if f, err := os.OpenFile(dir, os.O_WRONLY|unix.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
		t.Fatal("enumeration blocked on a non-directory")
	}
	if rows, total, err := s.Runs("", "", 1, 10); !errors.Is(err, ErrStorage) || rows != nil || total != 0 {
		t.Fatal("served an old page", err, total)
	}
	if _, err := s.recentRun(ctx, row.Target, false, nil); !errors.Is(err, ErrStorage) {
		t.Fatal("served an old completion", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".saved", dir); err != nil {
		t.Fatal(err)
	}
	load()
}
