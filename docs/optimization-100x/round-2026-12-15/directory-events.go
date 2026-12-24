//go:build ignore

// Run explicitly on macOS. Test whether a directory-level notification
// alone can guard a previously validated history against same-name changes.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	root, err := os.MkdirTemp("", "synthetic-watch-")
	check(err)
	defer os.RemoveAll(root)
	name := filepath.Join(root, "local-00000000.json")
	tmp := filepath.Join(root, ".incoming")
	check(os.WriteFile(name, []byte("{}"), 0600))
	check(os.WriteFile(tmp, []byte("{}"), 0600))
	dir, err := os.Open(root)
	check(err)
	defer dir.Close()
	file, err := os.Stat(name)
	check(err)
	before, err := dir.Stat()
	check(err)
	queue, err := unix.Kqueue()
	check(err)
	defer unix.Close(queue)
	change := unix.Kevent_t{Ident: uint64(dir.Fd()), Filter: unix.EVFILT_VNODE,
		Flags: unix.EV_ADD | unix.EV_CLEAR, Fflags: unix.NOTE_WRITE | unix.NOTE_ATTRIB |
			unix.NOTE_EXTEND | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_LINK | unix.NOTE_REVOKE}
	_, err = unix.Kevent(queue, []unix.Kevent_t{change}, nil, nil)
	check(err)
	events := func() int {
		timeout := unix.NsecToTimespec(int64(100 * time.Millisecond))
		results := make([]unix.Kevent_t, 4)
		n, err := unix.Kevent(queue, nil, results, &timeout)
		check(err)
		return n
	}
	check(os.WriteFile(name, []byte("!}"), 0600))
	check(os.Chtimes(name, file.ModTime(), file.ModTime()))
	inPlace := events()
	after, err := dir.Stat()
	check(err)
	body, err := os.ReadFile(name)
	check(err)
	if string(body) != "!}" {
		panic("fixture was not changed")
	}
	check(os.Rename(tmp, name))
	rename := events()
	if rename == 0 {
		panic("positive control did not receive a rename event")
	}
	fmt.Printf("in_place_dir_events=%d dir_mtime_equal=%t rename_dir_events=%d timeout_ms=100\n", inPlace, before.ModTime().Equal(after.ModTime()), rename)
}
