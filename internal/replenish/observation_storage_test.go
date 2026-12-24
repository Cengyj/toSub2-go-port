package replenish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func TestObservationStorageSmallAndLarge(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "observation.json")
	in := storedObservation{Schema: 2, Revision: "synthetic-revision", Summary: Summary{At: time.Now().UTC(), Complete: true, Reason: "satisfied"},
		SelectionDigests: map[string]string{"42": "n:" + projectMarkerDigest("synthetic")}, ProjectMarkerDigests: map[string]string{}}
	if err := commit(ctx, path, in); err != nil {
		t.Fatal(err)
	}
	ordinary, err := os.ReadFile(path)
	want, mErr := json.Marshal(in)
	if err != nil || mErr != nil || !bytes.Equal(ordinary, want) {
		t.Fatal("changed existing format")
	}

	// Use one large synthetic value. The independent capacity test exercises
	// 100,000 genuine CPA and Sub2API row-shaped records with both encoders.
	in.Summary.Reason = strings.Repeat("a", maxMetadataSize)
	if err := commit(ctx, path, in); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(path)
	if err != nil || len(stored) > maxMetadataSize || !json.Valid(stored) {
		t.Fatal("unbounded envelope", err)
	}
	var env packedMetadata
	if err := json.Unmarshal(stored, &env); err != nil || env.Schema != packedObservationSchema || len(env.Data) == 0 {
		t.Fatal("missing envelope", err)
	}
	type legacyObservation storedObservation
	if json.Unmarshal(stored, new(legacyObservation)) == nil {
		t.Fatal("legacy reader could accept an incomplete listing")
	}
	var out storedObservation
	if err := read(path, &out); err != nil || out.Schema != 2 || out.Revision != in.Revision || !out.Summary.At.Equal(in.Summary.At) ||
		out.Summary.Reason != in.Summary.Reason || !out.Summary.Complete || out.SelectionDigests["42"] != in.SelectionDigests["42"] || out.ProjectMarkerDigests == nil {
		t.Fatal("observation round trip", err)
	}
	if !errors.Is(read(path, new(Run)), ErrStorage) {
		t.Fatal("compressed data reached ordinary journal decoder")
	}
	if err := commit(ctx, path, Run{Code: in.Summary.Reason}); !errors.Is(err, ErrWrite) {
		t.Fatal("journal size cap changed", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := commit(cancelled, path, in); !errors.Is(err, ErrWrite) {
		t.Fatal("cancelled write", err)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(stored, unchanged) {
		t.Fatal("failed replacement changed observation", err)
	}
	for _, kind := range []string{"version", "hash", "truncated", "checksum", "extra", "duplicate"} {
		t.Run(kind, func(t *testing.T) {
			bad := env
			bad.Data = bytes.Clone(env.Data)
			switch kind {
			case "version":
				bad.Schema = "observation-zstd-v2"
			case "hash":
				bad.SHA256 = strings.Repeat("0", 64)
			case "truncated":
				bad.Data = bad.Data[:len(bad.Data)-2]
			case "checksum":
				bad.Data[len(bad.Data)-1] ^= 1
			case "extra":
				bad.Data = append(bad.Data, 1)
			}
			if kind != "hash" {
				sum := sha256.Sum256(bad.Data)
				bad.SHA256 = hex.EncodeToString(sum[:])
			}
			data, err := json.Marshal(bad)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "duplicate" {
				data = append(data[:len(data)-1], []byte(`,"Data":"AA=="}`)...)
			}
			if err := privatefile.Write(ctx, path, data); err != nil {
				t.Fatal(err)
			}
			var got storedObservation
			if !errors.Is(read(path, &got), ErrStorage) || got.Summary.Complete {
				t.Fatal("accepted invalid observation")
			}
		})
	}
}

func TestObservationStorageRejectsUnsafeDeclaredSize(t *testing.T) {
	// A single-segment frame with a four-byte content size, checksum flag,
	// empty final block and bogus checksum. Even a matching envelope digest
	// cannot authorize allocation beyond the observation limit.
	for _, size := range []int{0, maxMetadataSize, maxExpandedMetadata + 1} {
		block := []byte{0x28, 0xb5, 0x2f, 0xfd, 0xa4, byte(size), byte(size >> 8), byte(size >> 16), byte(size >> 24), 1, 0, 0, 0, 0, 0, 0}
		sum := sha256.Sum256(block)
		data, err := json.Marshal(packedMetadata{packedObservationSchema, hex.EncodeToString(sum[:]), block})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := unpackMetadata(data, packedObservationSchema); !errors.Is(err, ErrStorage) || got != nil {
			t.Fatalf("accepted length %d", size)
		}
	}
}
