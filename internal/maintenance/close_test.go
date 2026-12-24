package maintenance

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMaintenanceCloseIsTerminalAndDoesNotRewriteMode(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(map[bool]string{false: "running", true: "drained"}[paused], func(t *testing.T) {
			root := t.TempDir()
			c := New(root)
			if paused {
				if err := c.Change(t.Context(), true, 0); err != nil {
					t.Fatal(err)
				}
				if ok, err := c.HoldDrained(true); err != nil || !ok {
					t.Fatal("cannot drain", err)
				}
			}
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			for _, enter := range []func() (func(), error){c.Enter, c.Continue} {
				release, err := enter()
				if release != nil {
					release()
				}
				if !errors.Is(err, ErrPaused) {
					t.Error("closed coordinator granted admission")
				}
			}
			if ok, err := c.HoldDrained(true); ok || err != nil {
				t.Error("status acquired a new lease after close")
			}
			if err := c.Change(t.Context(), !paused, c.Status().Revision); !errors.Is(err, ErrUnavailable) {
				t.Error("mode written through a closed coordinator")
			}
			restored := New(root)
			defer restored.Close()
			if restored.Status().Enabled != paused || c.Status().ActiveRequests != 0 {
				t.Error("closing changed durable mode or retained a request")
			}
			if !paused {
				if _, err := os.Stat(filepath.Join(root, "maintenance.json")); !errors.Is(err, os.ErrNotExist) {
					t.Error("closing created a mode file")
				}
			}
		})
	}
}

func TestMaintenanceCloseOwnsExactlyOneRelease(t *testing.T) {
	c := New(t.TempDir())
	calls := 0
	failure := errors.New("synthetic release")
	c.drainRelease = func() error { calls++; return failure }
	for range 3 {
		if err := c.Close(); !errors.Is(err, failure) {
			t.Error("repeat close lost release failure")
		}
	}
	if calls != 1 {
		t.Fatal("released the same exclusive lease twice")
	}
}
