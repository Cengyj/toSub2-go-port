package privatefile

import (
	"os"
	"syscall"
	"time"
)

func VersionOf(info os.FileInfo) Version {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() {
		return Version{}
	}
	return linuxVersion(st, info.ModTime())
}

// LstatVersion resolves the complete current path without following its leaf.
// Keep regularity separate: a recent regular file has no reusable version.
func LstatVersion(path string) (Version, bool, error) {
	var st syscall.Stat_t
	for {
		err := syscall.Lstat(path, &st)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG {
			return Version{}, false, err
		}
		return linuxVersion(&st, time.Unix(st.Mtim.Unix())), true, nil
	}
}

func linuxVersion(st *syscall.Stat_t, modified time.Time) Version {
	changed := time.Unix(int64(st.Ctim.Sec), int64(st.Ctim.Nsec)).UTC()
	// Two successive writes can share the kernel's timestamp tick. A
	// recent observation must never become reusable just by aging in a
	// cache. Reopen it after a full second, and keep verifying files on
	// volumes that only report changes at whole-second precision.
	if changed.Nanosecond() == 0 || time.Since(changed) < time.Second {
		return Version{}
	}
	return Version{uint64(st.Dev), st.Ino, st.Size, modified.UTC(), changed, uint32(st.Mode)}
}
