package console

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func TestInventoryGuardRetainedAccountJobs(t *testing.T) {
	const email = "user@example.test"
	for _, tc := range []struct {
		name, firstEmail string
		queued, newer    bool
	}{
		{"older queued", email, true, true},
		{"older marker", " USER@example.test ", false, true},
		{"folded marker", "uſer@example.test", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := localReadConsole(t, 0, 0)
			first, err := s.jobs.Submit(jobs.Spec{ID: "first", Email: tc.firstEmail, ImportOnly: !tc.queued, Operation: "refresh"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.newer {
				if _, err := s.jobs.Submit(jobs.Spec{ID: "second", Email: email, ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.queued {
				dir := filepath.Join(s.cfg.OutputRoot, first.ID)
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, recoverySidecar), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = s.inventoryGuard(t.Context(), inventory.Item{Email: email})
			if err == nil || errors.Is(err, replenish.ErrBusy) != tc.queued {
				t.Fatal("missing or misclassified account gate", err)
			}
			if err := s.inventoryGuard(t.Context(), inventory.Item{Email: "other@example.test"}); err != nil {
				t.Fatal("other inventory identity blocked", err)
			}
		})
	}
}
