package inventory

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/privatefile"
)

func (r *Repository) scanDirectory(ctx context.Context, dir string) ([]*record, error) {
	fd, err := unix.Open(dir, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return []*record{}, nil
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	f := os.NewFile(uintptr(fd), dir)
	defer f.Close()
	before, err := f.Stat()
	path, pathErr := os.Lstat(dir)
	if err != nil || pathErr != nil || !before.IsDir() || !os.SameFile(before, path) {
		return nil, ErrUnavailable
	}
	r.cacheMu.RLock()
	hint := min(len(r.cache), 1<<17)
	r.cacheMu.RUnlock()
	rows := make([]*record, 0, hint)
	var buf []byte
	err = privatefile.WalkVersions(ctx, f, func(name []byte, v privatefile.BulkVersion) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// A matching key was validated as a lower-case hex ID when the file
		// was decoded. A direct map lookup needs no copy of this borrowed name.
		// Changed, unrecognized and non-cacheable files use the full reader.
		if len(name) == 69 && string(name[64:]) == ".json" {
			r.cacheMu.RLock()
			cached := r.cache[string(name[:64])]
			r.cacheMu.RUnlock()
			if cached.version.Matches(v.Version) {
				rows = append(rows, cached.record)
				return nil
			}
		}
		filename := string(name)
		id, err := scannedID(filename)
		if err != nil || id == "" {
			return err
		}
		row, err := r.readDirectoryItem(ctx, f, filename, id, v.Version, &buf)
		if err == nil {
			rows = append(rows, row)
		}
		return err
	})
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// Interleaving an atomic replacement with the walk can invalidate
	// enumeration order. Discard all partial results and restart with a
	// separate handle and ordinary per-file checks. Individual versions
	// remain mandatory even when the directory itself hasn't changed.
	after, statErr := os.Lstat(dir)
	if errors.Is(err, privatefile.ErrBulkUnsupported) || statErr != nil || !os.SameFile(before, after) ||
		!before.ModTime().Equal(after.ModTime()) || privatefile.DirectoryChangeTimeDiffers(before, after) {
		if err := r.checkPath(dir); err != nil {
			return nil, err
		}
		return r.portableRecords(ctx, dir)
	}
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// Open relative to the directory whose metadata was just enumerated. A
// replacement must never associate a different inode with the observed
// version. Discard the walk and revalidate the path if anything changed.
func (r *Repository) readDirectoryItem(ctx context.Context, dir *os.File, name, id string, expected privatefile.Version, buf *[]byte) (*record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if expected.Size < 0 || expected.Size > maxRecordBytes {
		return nil, ErrUnavailable
	}
	var saved record
	_, err := privatefile.ReadVersionAt(dir, name, &expected, maxRecordBytes, buf, func(data []byte) error {
		return authmaterial.DecodeInventoryMetadata(data, &saved)
	})
	if err != nil {
		if errors.Is(err, privatefile.ErrBulkUnsupported) {
			return nil, privatefile.ErrBulkUnsupported
		}
		return nil, ErrUnavailable
	}
	return r.projectItem(ctx, id, &saved, expected)
}
