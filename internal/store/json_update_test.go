package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
)

func TestJSONUpdateChecksSourceBeforeRename(t *testing.T) {
	const file = "state.json"
	first := []byte(" \n{\"revision\":1}\n")
	second := []byte(" \n{\"revision\":2}\n")
	for _, mode := range []string{"new", "normal", "create-during-read", "replace-after-sync", "cancel", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			st := newTestStore(t)
			ctx := t.Context()
			if mode != "new" && mode != "create-during-read" {
				if err := st.WriteBytes(ctx, file, first); err != nil {
					t.Fatal(err)
				}
			}
			var parsed map[string]int
			version, err := st.ReadJSONForUpdate(ctx, file, &parsed, int64(len(first)))
			if err != nil || (parsed == nil) != (mode == "new" || mode == "create-during-read") {
				t.Fatal("read", err)
			}
			want := second
			var failure error
			switch mode {
			case "create-during-read":
				if err := st.WriteBytes(ctx, file, first); err != nil {
					t.Fatal(err)
				}
				want, failure = first, ErrSourceChanged
				err = version.Commit(ctx, second)
			case "replace-after-sync":
				synced := false
				// Change the source after the candidate has been written.
				err = st.writeBytesWith(ctx, file, second, func(f *os.File, data []byte) (int, error) {
					n, err := f.Write(data)
					if err == nil {
						err = f.Sync()
					}
					if err == nil {
						err = st.WriteBytes(ctx, file, []byte("{}"))
					}
					return n, err
				}, func(string) error { synced = true; return nil }, version)
				if synced {
					t.Fatal("conflict reached directory sync")
				}
				want, failure = []byte("{}"), ErrSourceChanged
			case "cancel":
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				err = version.Commit(canceled, second)
				want, failure = first, context.Canceled
			case "oversize":
				err = version.Commit(ctx, append(bytes.Clone(second), '\n'))
				want, failure = first, ErrJSONTooLarge
			default:
				err = version.Commit(ctx, second)
			}
			if !errors.Is(err, failure) || errors.Is(err, ErrDurabilityUncertain) {
				t.Fatal("wrong outcome", err)
			}
			data, err := os.ReadFile(st.Path(file))
			if err != nil || !bytes.Equal(data, want) {
				t.Fatal("wrong persisted version", err)
			}
			assertNoTemporaryFiles(t, st)
		})
	}
}
