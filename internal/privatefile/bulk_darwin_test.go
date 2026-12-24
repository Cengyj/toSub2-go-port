package privatefile

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDarwinMalformedBulkRecord(t *testing.T) {
	u := binary.LittleEndian
	valid := make([]byte, 104)
	u.PutUint32(valid, uint32(len(valid)))
	u.PutUint32(valid[4:], bulkCommonAttrs)
	u.PutUint32(valid[16:], bulkFileAttrs)
	u.PutUint32(valid[24:], 96-24)
	u.PutUint32(valid[28:], 6)
	u.PutUint32(valid[36:], 1)
	u.PutUint64(valid[64:], 9)
	u.PutUint32(valid[76:], 3)
	u.PutUint64(valid[80:], 4)
	copy(valid[96:], "stock")
	if name, v, rest, ok := bulkFile(valid); !ok || string(name) != "stock" || len(rest) != 0 || v.Generation != 3 || v.Inode != 4 {
		t.Fatal("invalid control fixture")
	}
	for size := range len(valid) {
		if _, _, _, ok := bulkFile(valid[:size]); ok {
			t.Fatalf("accepted truncated record length %d", size)
		}
	}
	for _, change := range []struct {
		field int
		value uint32
	}{
		{0, 0}, {0, 96}, {0, 103}, {0, 112}, {4, 0}, {16, 0}, {24, 0}, {24, 0xffffffff}, {28, 1}, {28, 0xffffffff}, {36, 2}, {64, 0}, {76, 0}, {80, 0},
	} {
		raw := bytes.Clone(valid)
		u.PutUint32(raw[change.field:], change.value)
		if _, _, _, ok := bulkFile(raw); ok {
			t.Fatalf("accepted malformed field %d=%d", change.field, change.value)
		}
	}
	valid[101] = 'x'
	if _, _, _, ok := bulkFile(valid); ok {
		t.Fatal("accepted unterminated name")
	}
}

type darwinFileVersion struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (v darwinFileVersion) Sys() any { return &v.stat }

func TestDarwinVersionRejectsCoarseTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := darwinFileVersion{info, *info.Sys().(*syscall.Stat_t)}
	entry.stat.Ctimespec.Nsec = 0
	if v := VersionOf(entry); v.Matches(v) {
		t.Fatal("accepted whole-second change time")
	}
	entry.stat.Ctimespec.Nsec = 1
	if v := VersionOf(entry); !v.Matches(v) {
		t.Fatal("stable high precision version never matched")
	}
}

func TestDarwinBulkWalkCancellationAndErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stop := errors.New("reader stopped")
	visit := func([]byte, BulkVersion) error { return stop }
	if err := WalkVersions(ctx, f, visit); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", err)
	}
	if err := WalkVersions(t.Context(), f, visit); !errors.Is(err, stop) && !errors.Is(err, ErrBulkUnsupported) {
		t.Fatal("lost visitor failure", err)
	}
}
