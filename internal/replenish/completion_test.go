package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestCompletedJournalOwnsItsBytesAndRows(t *testing.T) {
	s := historyService(t, t.TempDir())
	ctx := t.Context()
	r := scheduledHistoryRun(5, 13)
	r.FinishedAt, r.NextInspectionAt = time.Time{}, time.Time{}
	r.CandidateSkips = []UploadResult{{ID: "synthetic", Code: "identity_conflict", Outcome: "not_sent"}}
	done, err := s.finishRun(ctx, r, 13)
	if err != nil || !done.NextInspectionAt.Equal(done.FinishedAt.Add(13*time.Minute)) {
		t.Fatal("completion did not preserve its schedule", err)
	}
	file := s.runPath(r.Target, r.OperationID)
	hint := s.path(r.Target, "last")
	want, err := json.Marshal(done)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, hint} {
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, want) {
			t.Fatal("both publications must contain the entire completion", err)
		}
	}
	check := func() {
		t.Helper()
		for _, running := range []bool{false, true} {
			got, err := s.recentRun(ctx, r.Target, running, nil)
			if err != nil || !got.FinishedAt.Equal(done.FinishedAt) || !slices.Equal(got.CandidateSkips, done.CandidateSkips) {
				t.Fatalf("incorrect recent run (active=%v): %v", running, err)
			}
			got.CandidateSkips[0].Code = "mutated by caller"
		}
	}
	check()
	// Keep the same operation ID, completion time, file length and row count.
	// The stale independently readable hint must never supply this result.
	done.CandidateSkips[0].ID = "different"
	writeHistoryRun(t, s, done)
	if info, err := os.Stat(file); err != nil || info.Size() != int64(len(want)) {
		t.Fatal("test must keep the same journal size")
	}
	check()
	if err := os.WriteFile(hint, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	check()
	if err := commit(ctx, hint, done); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(hint, 0644); err != nil {
			t.Fatal(err)
		}
		check()
		if err := os.Chmod(hint, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := s.recentRun(ctx, r.Target, false, nil); !errors.Is(err, ErrStorage) {
			t.Fatal("a private hint hid a non-private authoritative journal", err)
		}
	}
}

func TestCompletionFailureBeforeAndAfterJournalPublication(t *testing.T) {
	for _, failHint := range []bool{false, true} {
		s := historyService(t, t.TempDir())
		r := historyRun(6)
		journal, hint := s.runPath(r.Target, r.OperationID), s.path(r.Target, "last")
		badPath := journal
		if failHint {
			badPath = hint
		}
		if err := os.MkdirAll(badPath, 0700); err != nil {
			t.Fatal(err)
		}
		calls := 0
		s.deps.Completed = func(Run) { calls++ }
		done, err := s.finishRun(t.Context(), r, 0)
		if !failHint {
			if !errors.Is(err, ErrStorage) || calls != 0 || !done.FinishedAt.IsZero() {
				t.Fatal("unpublished journal reported complete", calls, err)
			}
			if _, err := os.Lstat(hint); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed journal published a hint", err)
			}
			continue
		}
		if !errors.Is(err, ErrRunIndex) || calls != 1 || done.FinishedAt.IsZero() {
			t.Fatal("missing hint invalidated a published journal", calls, err)
		}
		got, err := s.recentRun(t.Context(), r.Target, false, nil)
		if err != nil || !done.FinishedAt.Equal(got.FinishedAt) {
			t.Fatal("published journal was not recoverable", err)
		}
		if files, err := os.ReadDir(filepath.Dir(journal)); err != nil || len(files) != 1 {
			t.Fatal("unexpected retry artifacts", err)
		}
	}
}

func TestQueuedCompletionReadCancelsWithoutPublishing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := historyService(t, t.TempDir())
		r := historyRun(7)
		r.CandidateSkips = make([]UploadResult, 10000)
		if _, err := s.finishRun(t.Context(), r, 0); err != nil {
			t.Fatal(err)
		}
		gate := s.historyWalk[slices.Index(historyTargets[:], r.Target)]
		gate <- struct{}{}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() {
			_, err := s.recentRun(ctx, r.Target, false, nil)
			result <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) || len(s.history) != 0 {
			t.Fatal("queued reader returned a value or published an index", err)
		}
		<-gate
	})
}
