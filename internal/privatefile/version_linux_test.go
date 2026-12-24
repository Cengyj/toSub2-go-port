package privatefile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

type linuxFileVersion struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (v linuxFileVersion) Sys() any { return &v.stat }

func TestLinuxVersionRefusesAmbiguousTimestampTicks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture")
	if err := os.WriteFile(path, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := linuxFileVersion{info, *info.Sys().(*syscall.Stat_t)}
	entry.stat.Ctim = syscall.NsecToTimespec(time.Now().Add(time.Hour).UnixNano())
	if got := VersionOf(entry); got.Matches(got) {
		t.Fatal("future change time reused")
	}
	entry.stat.Ctim = syscall.NsecToTimespec(time.Now().Add(-time.Minute).Truncate(time.Second).UnixNano())
	if got := VersionOf(entry); got.Matches(got) {
		t.Fatal("whole-second precision reused")
	}
	entry.stat.Ctim.Nsec++
	verified := VersionOf(entry)
	if !verified.Matches(VersionOf(entry)) {
		t.Fatal("stable version never reused")
	}
	entry.stat.Ctim.Nsec++
	if verified.Matches(VersionOf(entry)) {
		t.Fatal("same-size replacement hidden")
	}
}
