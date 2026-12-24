package recyclebin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func TestRetentionPolicyRequiresMatchingReadbackBeforeCleanup(t *testing.T) {
	for _, tc := range []struct{ name, replacement string }{
		{"truncated", "{"},
		{"wrong-schema", `{"schemaVersion":2,"revision":3,"retentionDays":0}`},
		{"wrong-revision", `{"schemaVersion":1,"revision":2,"retentionDays":0}`},
		{"wrong-days", `{"schemaVersion":1,"revision":3,"retentionDays":1}`},
		{"missing-days", `{"schemaVersion":1,"revision":3}`},
		{"null-days", `{"schemaVersion":1,"revision":3,"retentionDays":null}`},
		{"duplicate-days", `{"schemaVersion":1,"revision":3,"retentionDays":1,"retentionDays":0}`},
		{"two-revisions", `{"schemaVersion":1,"revision":2,"Revision":3,"retentionDays":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, r, now := fixedSweep(t, 2)
			r.entries[1].State = jobs.TrashStatePurging
			original := s.writeSettings
			writes := 0
			s.writeSettings = func(ctx context.Context, _ Settings) error {
				writes++
				return s.disk.WriteBytes(ctx, "recycle-bin-settings.json", []byte(tc.replacement))
			}
			value, err := s.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 2, RetentionDays: 0})
			if !errors.Is(err, ErrUncertain) || value.PersistenceWarning == "" || value.Revision != 3 {
				t.Fatalf("mismatched readback acknowledged: %+v %v", value, err)
			}
			if err := s.Sweep(t.Context(), now); !errors.Is(err, ErrUncertain) || len(r.calls) != 0 || writes != 1 {
				t.Fatalf("unexpected replay or cleanup during uncertainty: %v writes=%d purges=%v", err, writes, r.calls)
			}
			s.writeSettings = original
			confirmed, err := s.Update(t.Context(), value)
			if err != nil || confirmed != (Settings{SchemaVersion: 1, Revision: 4, RetentionDays: 0}) {
				t.Fatalf("explicit repair failed: %+v %v", confirmed, err)
			}
			if err := s.Sweep(t.Context(), now); err != nil || !slices.Equal(r.calls, []string{"item-02"}) {
				t.Fatalf("confirmed zero must resume only committed purges: %v %v", err, r.calls)
			}
		})
	}
}

func TestRetentionStartupCannotChooseBetweenContradictoryPolicies(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		reject    bool
	}{
		{"two-values", `{"schemaVersion":1,"revision":8,"retentionDays":0,"retentionDays":1}`, true},
		{"case-alias", `{"schemaVersion":1,"revision":8,"retentionDays":0,"RetentionDays":1}`, true},
		{"two-versions", `{"schemaVersion":1,"revision":1,"revision":8,"retentionDays":1}`, true},
		{"old-omitted", `{"schemaVersion":1,"revision":8}`, false},
		{"explicit-zero", `{"schemaVersion":1,"revision":8,"retentionDays":0}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, repo, now := fixedSweep(t, 1)
			if err := s.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := s.disk.WriteBytes(t.Context(), settingsFile, []byte(tc.raw)); err != nil {
				t.Fatal(err)
			}
			restarted, err := New(s.disk.Root, repo)
			if err == nil {
				defer restarted.Close(t.Context())
				if err := restarted.Sweep(t.Context(), now); err != nil {
					t.Fatal(err)
				}
			}
			if (err != nil) != tc.reject || len(repo.calls) != 0 {
				t.Fatalf("restart error=%v, attempted purges=%d", err, len(repo.calls))
			}
			if !tc.reject && restarted.Settings() != (Settings{SchemaVersion: 1, Revision: 8, RetentionDays: 0}) {
				t.Fatal("legacy disabled policy was changed")
			}
		})
	}
}

func TestRetentionRepairCannotOverwriteNewlyVisibleVersion(t *testing.T) {
	s, repo, now := fixedSweep(t, 1)
	write := s.writeSettings
	s.writeSettings = func(context.Context, Settings) error { return nil }
	unconfirmed, err := s.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 2, RetentionDays: 2})
	if !errors.Is(err, ErrUncertain) || unconfirmed.Revision != 3 {
		t.Fatal("fixture did not enter policy recovery", err)
	}
	s.writeSettings = write
	newer := Settings{SchemaVersion: 1, Revision: 6, RetentionDays: 0}
	if err := write(t.Context(), newer); err != nil {
		t.Fatal(err)
	}
	unconfirmed.RetentionDays = 1
	current, err := s.Update(t.Context(), unconfirmed)
	if !errors.Is(err, ErrConflict) || current.Revision != 6 || current.RetentionDays != 0 || current.PersistenceWarning == "" {
		t.Fatalf("stale confirmation replaced a later policy: %+v %v", current, err)
	}
	var stored Settings
	if err := s.disk.ReadJSON(t.Context(), settingsFile, &stored); err != nil || stored != newer {
		t.Fatal("newer policy was overwritten", err)
	}
	if err := s.Sweep(t.Context(), now); !errors.Is(err, ErrUncertain) || len(repo.calls) != 0 {
		t.Fatal("conflict lifted the local pause", err)
	}
	current.RetentionDays = 1
	if saved, err := s.Update(t.Context(), current); err != nil || saved.Revision != 7 || saved.PersistenceWarning != "" {
		t.Fatal("reviewed policy could not be explicitly confirmed", err)
	}
	if err := s.Sweep(t.Context(), now); err != nil || !slices.Equal(repo.calls, []string{"item-01"}) {
		t.Fatalf("confirmed policy did not resume: calls=%v error=%v", repo.calls, err)
	}
}

func TestRetentionOnlyFirstConcurrentPolicySaveApplies(t *testing.T) {
	for _, winner := range []int{0, 1} {
		t.Run(fmt.Sprintf("first-%d-days", winner), func(t *testing.T) {
			s, r, now := fixedSweep(t, 1)
			current, err := s.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 2, RetentionDays: 2})
			if err != nil {
				t.Fatal(err)
			}
			write := s.writeSettings
			started, release := make(chan struct{}), make(chan struct{})
			writes := 0
			s.writeSettings = func(ctx context.Context, next Settings) error {
				writes++
				if writes == 1 {
					close(started)
					<-release
				}
				return write(ctx, next)
			}
			submit := func(days int) <-chan error {
				result := make(chan error, 1)
				go func() {
					request := current
					request.RetentionDays = days
					_, err := s.Update(t.Context(), request)
					result <- err
				}()
				return result
			}
			first := submit(winner)
			<-started
			second := submit(1 - winner)
			close(release)
			if err := <-first; err != nil {
				t.Fatal(err)
			}
			if err := <-second; !errors.Is(err, ErrConflict) || writes != 1 {
				t.Fatalf("stale update: %v writes=%d", err, writes)
			}
			if err := s.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			restarted, err := New(s.disk.Root, r)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = restarted.Close(context.Background()) })
			if got := restarted.Settings(); got != (Settings{SchemaVersion: 1, Revision: 4, RetentionDays: winner}) {
				t.Fatalf("wrong policy after restart: %+v", got)
			}
			expected := []string{}
			if winner == 1 {
				expected = []string{"item-01"}
			}
			if err := restarted.Sweep(t.Context(), now); err != nil || !slices.Equal(r.calls, expected) {
				t.Fatalf("restart applied losing policy: %v calls=%v", err, r.calls)
			}
		})
	}
}

func TestRetentionDisconnectAfterCommitDoesNotReplayPolicy(t *testing.T) {
	s, r, now := fixedSweep(t, 1)
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	writes := 0
	original := s.writeSettings
	s.writeSettings = func(ctx context.Context, next Settings) error {
		writes++
		err := original(ctx, next)
		disconnect()
		return err
	}
	request := Settings{SchemaVersion: 1, Revision: 2, RetentionDays: 0}
	got, err := s.Update(ctx, request)
	if err != nil || got != (Settings{SchemaVersion: 1, Revision: 3, RetentionDays: 0}) {
		t.Fatalf("committed policy not confirmed locally: %+v %v", got, err)
	}
	if _, err := s.Update(t.Context(), request); !errors.Is(err, ErrConflict) || writes != 1 {
		t.Fatalf("stale retry: %v writes=%d", err, writes)
	}
	if err := s.Sweep(t.Context(), now); err != nil || len(r.calls) != 0 {
		t.Fatalf("confirmed disable was lost: %v purges=%v", err, r.calls)
	}
}
