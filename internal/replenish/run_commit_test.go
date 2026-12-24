package replenish

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func TestRunCommitDistinguishesPublishedFromRejected(t *testing.T) {
	for _, tc := range []struct{ cause, want error }{
		{nil, nil}, {io.ErrShortWrite, ErrWrite}, {os.ErrPermission, ErrWrite},
		{errors.Join(privatefile.ErrDurabilityUncertain, errors.New("synthetic-private-path")), ErrStorage},
	} {
		err := journalWriteError(tc.cause)
		if !errors.Is(err, tc.want) || errors.Is(err, privatefile.ErrDurabilityUncertain) != errors.Is(tc.cause, privatefile.ErrDurabilityUncertain) {
			t.Fatalf("wrong publication boundary: %v", err)
		}
		if err != nil && strings.Contains(err.Error(), "synthetic-private-path") {
			t.Fatal("private diagnostic escaped the journal")
		}
	}
}

func TestRunCommitEncodingRejectedBeforeReplacement(t *testing.T) {
	s := historyService(t, t.TempDir())
	r := historyRun(1)
	writeHistoryRun(t, s, r)
	path := s.runPath(r.Target, r.OperationID)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r.At = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	err = commit(t.Context(), path, r)
	after, readErr := os.ReadFile(path)
	if !errors.Is(err, ErrWrite) || errors.Is(err, privatefile.ErrDurabilityUncertain) || readErr != nil || !bytes.Equal(before, after) {
		t.Fatal("invalid journal reached publication or was misclassified", err)
	}
}

func TestRunCommitRetryPreservesUnconfirmedPublication(t *testing.T) {
	for _, mode := range []string{"cancel", "reject", "confirm"} {
		t.Run(mode, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			calls := 0
			err := retryLocalRecord(ctx, func() error {
				calls++
				if calls == 1 {
					if mode == "cancel" {
						stop()
					}
					return journalWriteError(privatefile.ErrDurabilityUncertain)
				}
				if mode == "confirm" {
					return nil
				}
				return ErrWrite
			})
			if mode == "confirm" {
				if err != nil || calls != 2 {
					t.Fatal("a confirmed local retry remained uncertain", err, calls)
				}
				return
			}
			if !errors.Is(err, privatefile.ErrDurabilityUncertain) || mode == "cancel" && (!errors.Is(err, context.Canceled) || calls != 1) || mode == "reject" && calls != 3 {
				t.Fatal("lost prior publication while finishing local records", err, calls)
			}
			for _, stage := range []error{ErrStorage, ErrRunIndex} {
				final := journalFailure(stage, err)
				if !errors.Is(final, stage) || !errors.Is(final, privatefile.ErrDurabilityUncertain) || errors.Is(final, ErrWrite) {
					t.Fatal("post-admission failure reported as a new rejection", final)
				}
			}
		})
	}
}
