package replenish

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"syscall"

	"tosub2-go-port/internal/privatefile"
)

const historyVersions = true

func walkRunFiles(ctx context.Context, dir string, visit visitRunFile) error {
	// Keep the same lexical order and absolute path rechecks as os.ReadDir.
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrStorage
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return ErrStorage
	}
	slices.Sort(names)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !ValidID(id) {
			continue
		}
		version, _, err := privatefile.LstatVersion(dir + "/" + name)
		if err != nil {
			return ErrStorage
		}
		if err := visit([]byte(name), runVersion{Version: version}); err != nil {
			return err
		}
	}
	return nil
}

// Even if a writer restores the mtime after a rename, it cannot restore
// the directory change time. A different value invalidates the whole read.
func runDirectoryChange(before, after os.FileInfo) bool {
	a, ok := before.Sys().(*syscall.Stat_t)
	b, ok2 := after.Sys().(*syscall.Stat_t)
	return !ok || !ok2 || a.Ctim != b.Ctim
}
