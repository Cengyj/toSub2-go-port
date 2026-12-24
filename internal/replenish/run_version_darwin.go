package replenish

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"tosub2-go-port/internal/privatefile"
)

const historyVersions = true

func walkRunFiles(ctx context.Context, dir string, visit visitRunFile) error {
	f, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrStorage
	}
	defer f.Close()
	err = privatefile.WalkVersions(ctx, f, func(name []byte, v privatefile.BulkVersion) error {
		return visit(name, runVersion{Version: v.Version, generation: v.Generation})
	})
	if errors.Is(err, privatefile.ErrBulkUnsupported) {
		return errRunWalkUnsupported
	}
	return err
}

func runDirectoryChange(before, after os.FileInfo) bool {
	return privatefile.DirectoryChangeTimeDiffers(before, after)
}

// The walk inspected each link. ReadVersionAt opens a single leaf without
// following replacements, verifies mode, size, EOF and the descriptor on
// both sides of strict decoding. readGroup then checks the full version
// digest against the original walk before publishing any page or index.
func (w *runWalk) prepareColdJournals(path string) func() {
	dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil
	}
	var scratch []byte
	w.coldJournal = func(name runName, r *Run) (privatefile.Version, error) {
		v, err := privatefile.ReadVersionAt(dir, name.file(), nil, maxMetadataSize, &scratch, func(data []byte) error {
			return decodeJournal(data, name.target(), name.id(), r)
		})
		if cap(scratch) > 64<<10 {
			scratch = nil
		}
		if errors.Is(err, privatefile.ErrBulkUnsupported) {
			return privatefile.Version{}, errRunRetry
		}
		if err != nil {
			return privatefile.Version{}, ErrStorage
		}
		return v, nil
	}
	return func() {
		w.coldJournal = nil
		dir.Close()
	}
}
