package store

import (
	"errors"
	"io"
	"os"
	"syscall"
	"testing"
)

func TestAtomicTemporaryFileShortWriteOrDiskFull(t *testing.T) {
	for _, tc := range []struct {
		name        string
		cause, want error
	}{
		{"short", nil, io.ErrShortWrite}, {"no-space", syscall.ENOSPC, syscall.ENOSPC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newTestStore(t)
			const filename = "state.json"
			if err := st.WriteJSON(t.Context(), filename, map[string]int{"version": 1}); err != nil {
				t.Fatal(err)
			}
			directorySynced := false
			err := st.writeBytesWith(t.Context(), filename, []byte(`{"version":2}`), func(f *os.File, data []byte) (int, error) {
				n, err := f.Write(data[:len(data)/2])
				if err != nil {
					return n, err
				}
				return n, tc.cause
			}, func(string) error { directorySynced = true; return nil }, nil)
			if !errors.Is(err, tc.want) || errors.Is(err, ErrDurabilityUncertain) || directorySynced {
				t.Fatal("failure misclassified or reached replacement", err)
			}
			restored, err := New(st.Root)
			if err != nil {
				t.Fatal(err)
			}
			var state map[string]int
			if err := restored.ReadJSON(t.Context(), filename, &state); err != nil || state["version"] != 1 {
				t.Fatal("incomplete update replaced valid state", err)
			}
			assertNoTemporaryFiles(t, st)
			if err := restored.WriteJSON(t.Context(), filename, map[string]int{"version": 3}); err != nil {
				t.Fatal(err)
			}
			if err := st.ReadJSON(t.Context(), filename, &state); err != nil || state["version"] != 3 {
				t.Fatal("later valid write failed", err)
			}
		})
	}
}
