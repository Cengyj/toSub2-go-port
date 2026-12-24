package recyclebin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"tosub2-go-port/internal/jobs"
)

func fixedSweep(t *testing.T, size int) (*Service, *fakeRepository, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	r := &fakeRepository{}
	for i := 1; i <= size; i++ {
		r.entries = append(r.entries, &jobs.TrashEntry{
			ID: fmt.Sprintf("item-%02d", i), State: jobs.TrashStateTrashed, DeletedAt: now.Add(-24 * time.Hour),
		})
	}
	s := newService(t, r)
	if _, err := s.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 1, RetentionDays: 1}); err != nil {
		t.Fatal(err)
	}
	return s, r, now
}

func TestRetentionSingleStartupAndWakeAfterMaintenance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before, r, _ := fixedSweep(t, 21)
		if err := before.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		s, err := New(before.disk.Root, r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		for _, entry := range r.entries {
			entry.DeletedAt = time.Now().Add(-24 * time.Hour)
		}
		r.purge = func(context.Context, string) (int, error) { return 0, jobs.ErrTrashBusy }
		check := func(step string, want int) []string {
			t.Helper()
			synctest.Wait()
			r.mu.Lock()
			defer r.mu.Unlock()
			if len(r.calls) != want {
				t.Fatalf("%s: %d purge attempts, want %d", step, len(r.calls), want)
			}
			return slices.Clone(r.calls)
		}
		// Console startup applies the saved maintenance state before Start.
		s.PauseAutomatic(false)
		s.Start(t.Context())
		check("startup", 20)
		s.PauseAutomatic(false)
		check("same state", 20)
		s.PauseAutomatic(true)
		time.Sleep(time.Minute)
		check("paused tick", 20)
		s.PauseAutomatic(false)
		if calls := check("resume", 40); calls[20] != "item-21" {
			t.Fatal("maintenance reset progress")
		}
		time.Sleep(time.Minute)
		check("next tick", 60)
	})
}

func TestRetentionSweepProgressAcrossBusyPrefix(t *testing.T) {
	for _, busy := range []int{19, 20} {
		t.Run(fmt.Sprintf("busy-%d", busy), func(t *testing.T) {
			s, r, now := fixedSweep(t, 21)
			var lastPurged int
			r.purge = func(_ context.Context, id string) (int, error) {
				if id <= fmt.Sprintf("item-%02d", busy) {
					return 0, jobs.ErrTrashBusy
				}
				if id == "item-21" {
					lastPurged++
				}
				r.entries = slices.DeleteFunc(r.entries, func(e *jobs.TrashEntry) bool { return e.ID == id })
				return 1, nil
			}
			for round := 1; round <= 5; round++ {
				start := len(r.calls)
				if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) {
					t.Fatalf("round %d failed to report deferred work: %v", round, err)
				}
				calls := r.calls[start:]
				if len(calls) > 20 || len(slices.Compact(slices.Sorted(slices.Values(calls)))) != len(calls) {
					t.Fatalf("round %d exceeded the attempt budget or repeated an ID: %v", round, calls)
				}
				t.Logf("round %d: %d attempts, purged %d, item-21 completions %d", round, len(calls), s.Status().LastPurged, lastPurged)
			}
			if lastPurged != 1 || len(r.entries) != busy {
				t.Fatalf("%d attempts, item-21 completions %d, remaining %d (want %d)", len(r.calls), lastPurged, len(r.entries), busy)
			}
		})
	}
}

func TestRetentionSweepResumesAtSuccessorOnChangedList(t *testing.T) {
	s, r, now := fixedSweep(t, 43)
	r.purge = func(context.Context, string) (int, error) { return 0, jobs.ErrTrashBusy }
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || len(r.calls) != 20 {
		t.Fatalf("first sweep = %v, calls %v", err, r.calls)
	}
	// A manual action removes both sides of the boundary. A newer eligible
	// record also arrives ahead of the old snapshot, which shifts all offsets.
	r.entries = slices.Delete(r.entries, 19, 21)
	r.entries = append([]*jobs.TrashEntry{{ID: "incoming", State: jobs.TrashStatePurging, DeletedAt: now}}, r.entries...)
	for round, first := range []string{"item-22", "item-42"} {
		r.calls = nil
		if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || len(r.calls) != 20 || r.calls[0] != first {
			t.Fatalf("round %d, want %s first: %v, %v", round+2, first, err, r.calls)
		}
	}
	if !slices.Equal(r.calls[:4], []string{"item-42", "item-43", "incoming", "item-01"}) {
		t.Fatalf("sweep did not wrap once in repository order: %v", r.calls)
	}
}

func TestRetentionSweepPausesBetweenAttempts(t *testing.T) {
	s, r, now := fixedSweep(t, 2)
	r.purge = func(_ context.Context, id string) (int, error) {
		if id == "item-01" {
			s.PauseAutomatic(true)
			if !s.Status().Running {
				t.Fatal("pause declared an in-flight cleanup drained")
			}
		}
		r.entries = r.entries[1:]
		return 1, nil
	}
	for i := range 2 {
		if err := s.Sweep(t.Context(), now); err != nil || !slices.Equal(r.calls, []string{"item-01"}) || s.Status().LastPurged != 1 || s.Status().Running {
			t.Fatalf("pause %d did not drain just the admitted item: %v calls=%v status=%+v", i, err, r.calls, s.Status())
		}
	}
	s.PauseAutomatic(false)
	if err := s.Sweep(t.Context(), now); err != nil || !slices.Equal(r.calls, []string{"item-01", "item-02"}) {
		t.Fatalf("failed to resume after maintenance: %v, %v", err, r.calls)
	}
}

func TestRetentionSweepRechecksPolicyAfterBusyBatch(t *testing.T) {
	s, r, now := fixedSweep(t, 22)
	r.entries[21].State = jobs.TrashStatePurging
	r.purge = func(context.Context, string) (int, error) { return 0, jobs.ErrTrashBusy }
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || len(r.calls) != 20 {
		t.Fatalf("failed to fill first batch: %v, %v", err, r.calls)
	}
	setDays := func(days int) {
		t.Helper()
		settings := s.Settings()
		settings.RetentionDays = days
		if _, err := s.Update(t.Context(), settings); err != nil {
			t.Fatal(err)
		}
	}
	setDays(0)
	r.calls = nil
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || !slices.Equal(r.calls, []string{"item-22"}) {
		t.Fatalf("zero-day policy resumed an uncommitted deletion or skipped purging: %v, %v", err, r.calls)
	}
	setDays(2)
	r.calls = nil
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || !slices.Equal(r.calls, []string{"item-22"}) {
		t.Fatalf("extension ignored: %v, %v", err, r.calls)
	}
	setDays(1)
	r.calls = nil
	if err := s.Sweep(t.Context(), now.Add(-time.Nanosecond)); !errors.Is(err, jobs.ErrTrashBusy) || !slices.Equal(r.calls, []string{"item-22"}) {
		t.Fatalf("deleted before new expiry: %v, %v", err, r.calls)
	}
	r.calls = nil
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || len(r.calls) != 20 {
		t.Fatalf("shorter policy did not apply at original deletion + 24h: %v, %v", err, r.calls)
	}
}

func TestRetentionSweepStorageFailureAtResumeStopsRound(t *testing.T) {
	s, r, now := fixedSweep(t, 22)
	r.purge = func(context.Context, string) (int, error) { return 0, jobs.ErrTrashBusy }
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || len(r.calls) != 20 {
		t.Fatalf("failed to fill first batch: %v, %v", err, r.calls)
	}
	r.calls = nil
	r.purge = func(context.Context, string) (int, error) {
		return 0, errors.Join(jobs.ErrTrashBusy, jobs.ErrTrashPersistence)
	}
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashPersistence) || !slices.Equal(r.calls, []string{"item-21"}) || s.Status().LastError != jobs.ErrTrashPersistence.Error() {
		t.Fatalf("storage failure was bypassed: %v calls=%v status=%+v", err, r.calls, s.Status())
	}
	r.calls = nil
	r.purge = nil
	if err := s.Sweep(t.Context(), now); err != nil || len(r.calls) != 20 || !slices.Equal(r.calls[:3], []string{"item-21", "item-22", "item-01"}) || s.Status().LastError != "" {
		t.Fatalf("failed to retry the interrupted batch after repair: %v calls=%v status=%+v", err, r.calls, s.Status())
	}
}

func TestRetentionSweepBusyDoesNotOverrideConcreteFailure(t *testing.T) {
	for _, stage := range []error{
		jobs.ErrTrashConflict, jobs.ErrTrashInsightCleanup, jobs.ErrTrashQualityCleanup, jobs.ErrTrashSMSCleanup,
		jobs.ErrTrashDirectoryCleanup, jobs.ErrTrashCredentialCleanup,
	} {
		t.Run(stage.Error(), func(t *testing.T) {
			s, r, now := fixedSweep(t, 2)
			r.purge = func(context.Context, string) (int, error) {
				return 0, errors.Join(jobs.ErrTrashBusy, stage)
			}
			if err := s.Sweep(t.Context(), now); !errors.Is(err, stage) || len(r.calls) != 1 || s.Status().LastError != stage.Error() {
				t.Fatalf("concrete failure overridden: %v calls=%v status=%+v", err, r.calls, s.Status())
			}
		})
	}
}

func TestRetentionSweepRechecksIDsWithoutRebuildingSnapshot(t *testing.T) {
	s, r, now := fixedSweep(t, 3)
	r.purge = func(_ context.Context, id string) (int, error) {
		switch id {
		case "item-01":
			r.entries = r.entries[1:]
			return 0, jobs.ErrTrashNotFound
		case "item-02":
			return 0, jobs.ErrTrashBusy
		default:
			r.entries = r.entries[:1]
			return 1, nil
		}
	}
	if err := s.Sweep(t.Context(), now); !errors.Is(err, jobs.ErrTrashBusy) || len(r.calls) != 3 {
		t.Fatalf("missing snapshot entry stopped unrelated work: %v calls=%v", err, r.calls)
	}
	if status := s.Status(); status.LastPurged != 1 || status.LastError == "" {
		t.Fatalf("busy entry lost: %+v", status)
	}
	r.entries = nil
	if status := s.Status(); status.LastPurged != 1 || status.LastError != "" || r.lists != 1 {
		t.Fatalf("status reconciliation: %+v lists=%d, want 1", status, r.lists)
	}
}

func TestRetentionAutomaticDeadlineStopsFurtherAttempts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, r, _ := fixedSweep(t, 2)
		for _, entry := range r.entries {
			entry.State = jobs.TrashStatePurging
		}
		r.purge = func(ctx context.Context, id string) (int, error) {
			<-ctx.Done()
			return 0, jobs.ErrTrashBusy
		}
		s.Start(t.Context())
		synctest.Wait()
		time.Sleep(30*time.Second - time.Nanosecond)
		synctest.Wait()
		if !s.Status().Running {
			t.Fatal("sweep ended before the 30 second budget")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		status := s.Status()
		r.mu.Lock()
		defer r.mu.Unlock()
		if status.Running || status.LastPurged != 0 || !strings.Contains(status.LastError, "超时") || !slices.Equal(r.calls, []string{"item-01"}) {
			t.Fatalf("sweep continued or hid deadline: status=%+v calls=%v", status, r.calls)
		}
	})
}

func TestRetentionSweepEligibilityByStateAndAge(t *testing.T) {
	now := time.Date(2026, 12, 24, 2, 30, 0, 0, time.FixedZone("synthetic", 8*3600))
	for _, days := range []int{0, 1, 3650} {
		t.Run(fmt.Sprintf("%d-days", days), func(t *testing.T) {
			boundary := now.Add(-time.Duration(max(days, 1)) * 24 * time.Hour)
			r := &fakeRepository{entries: []*jobs.TrashEntry{
				{ID: "before", State: jobs.TrashStateTrashed, DeletedAt: boundary.Add(time.Nanosecond)},
				{ID: "equal", State: jobs.TrashStateTrashed, DeletedAt: boundary},
				{ID: "after", State: jobs.TrashStateTrashed, DeletedAt: boundary.Add(-time.Nanosecond)},
				{ID: "no-time", State: jobs.TrashStateTrashed},
				{ID: "no-state", DeletedAt: boundary},
				{ID: "committed", State: jobs.TrashStatePurging, DeletedAt: now},
			}}
			s := newService(t, r)
			if _, err := s.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 1, RetentionDays: days}); err != nil {
				t.Fatal(err)
			}
			want := []string{"committed"}
			if days != 0 {
				want = append(want, "equal", "after")
			}
			if err := s.Sweep(t.Context(), now); err != nil || !slices.Equal(r.calls, want) {
				t.Fatalf("%v calls=%v, want %v", err, r.calls, want)
			}
		})
	}
}

func TestRetentionTickWhilePolicyCommitsUsesOneNewBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, r, _ := fixedSweep(t, 21)
		for _, entry := range r.entries {
			entry.DeletedAt = time.Now().Add(-24 * time.Hour)
		}
		r.purge = func(context.Context, string) (int, error) { return 0, jobs.ErrTrashBusy }
		if _, err := s.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 2, RetentionDays: 2}); err != nil {
			t.Fatal(err)
		}
		s.Start(t.Context())
		synctest.Wait()
		write := s.writeSettings
		started, release := make(chan struct{}), make(chan struct{})
		s.writeSettings = func(ctx context.Context, next Settings) error {
			close(started)
			<-release
			return write(ctx, next)
		}
		done := make(chan error, 1)
		go func() {
			_, err := s.Update(t.Context(), Settings{SchemaVersion: 1, Revision: 3, RetentionDays: 1})
			done <- err
		}()
		<-started
		time.Sleep(time.Minute)
		synctest.Wait()
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.calls) != 20 {
			t.Fatalf("pending tick and policy wake caused %d attempts, want one batch of 20", len(r.calls))
		}
	})
}
