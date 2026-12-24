package privatefile

import (
	"os"
	"syscall"
	"time"
)

func VersionOf(info os.FileInfo) Version {
	st, ok := info.Sys().(*syscall.Stat_t)
	// Whole-second change times cannot distinguish repeated writes with
	// identical size and mtime on a coarse-grained volume.
	if !ok || !info.Mode().IsRegular() {
		return Version{}
	}
	return darwinVersion(st)
}

func darwinVersion(st *syscall.Stat_t) Version {
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Ctimespec.Nsec == 0 {
		return Version{}
	}
	return Version{uint64(st.Dev), st.Ino, st.Size, time.Unix(st.Mtimespec.Sec, st.Mtimespec.Nsec).UTC(), time.Unix(st.Ctimespec.Sec, st.Ctimespec.Nsec).UTC(), uint32(st.Mode)}
}
