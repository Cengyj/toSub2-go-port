package privatefile

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReadSizedRequiresExactLengthAndLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "public-metadata")
	for _, data := range [][]byte{nil, []byte("{}"), bytes.Repeat([]byte("a"), 128<<10)} {
		if err := Write(t.Context(), path, data); err != nil {
			t.Fatal(err)
		}
		size := int64(len(data))
		for _, tc := range []struct {
			expect int64
			limit  int
			ok     bool
		}{
			{size, len(data), true}, {size, len(data) + 2, true},
			{size - 1, len(data), false}, {size + 1, len(data) + 1, false},
			{size, len(data) - 1, false}, {-1, len(data), false}, {1 << 62, len(data), false},
		} {
			for _, scratch := range [][]byte{nil, make([]byte, 0, len(data)+3)} {
				f, err := os.Open(path)
				if err != nil {
					t.Fatal(err)
				}
				got, err := ReadSized(f, tc.expect, tc.limit, scratch)
				f.Close()
				if (err == nil) != tc.ok || tc.ok && !bytes.Equal(got, data) || !tc.ok && got != nil {
					t.Fatalf("size=%d case=%+v, got %d bytes, %v", size, tc, len(got), err)
				}
				if tc.ok && len(data) > 0 && scratch != nil && &got[0] != &scratch[:1][0] {
					t.Fatal("did not reuse scratch")
				}
			}
		}
	}
}
