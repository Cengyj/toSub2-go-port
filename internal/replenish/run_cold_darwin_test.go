package replenish

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRunHistoryColdDirectoryRefusesSubstitution(t *testing.T) {
	root := t.TempDir()
	link, pipe := filepath.Join(root, "link"), filepath.Join(root, "pipe")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{link, pipe} {
		var w runWalk
		if release := w.prepareColdJournals(path); release != nil {
			release()
			t.Fatal("accepted a substituted history directory")
		}
		if w.coldJournal != nil {
			t.Fatal("retained a reader after a failed open")
		}
	}
}
