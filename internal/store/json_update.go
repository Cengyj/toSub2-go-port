package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math"
	"os"
)

// ErrSourceChanged is a rejection before replacement, never an uncertain write.
var ErrSourceChanged = errors.New("source document changed during recovery")

// JSONUpdate binds startup recovery to the bytes that were actually decoded.
// It owns no file handle or copy of the document. The caller must still hold
// the instance writer lease: the OS cannot compare and rename atomically.
type JSONUpdate struct {
	store  *Store
	name   string
	limit  int64
	digest []byte // nil if the source did not exist
}

// ReadJSONForUpdate permits first startup with a missing file, leaving dst
// untouched. An intervening creation must then be treated as a conflict.
func (s *Store) ReadJSONForUpdate(ctx context.Context, name string, dst any, limit int64) (*JSONUpdate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit == math.MaxInt64 {
		return nil, errors.New("invalid JSON document size limit")
	}
	update := &JSONUpdate{store: s, name: name, limit: limit}
	info, err := os.Lstat(s.Path(name))
	if errors.Is(err, os.ErrNotExist) {
		return update, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrSourceChanged
	}
	hash := sha256.New()
	if err := s.readJSONWithLimit(ctx, name, dst, limit, hash); err != nil {
		return nil, err
	}
	update.digest = hash.Sum(nil)
	return update, nil
}

// Commit checks again after writing and syncing the candidate, immediately
// before rename. Hashing also covers in-place edits with restored timestamps.
func (u *JSONUpdate) Commit(ctx context.Context, data []byte) error {
	if int64(len(data)) > u.limit {
		return ErrJSONTooLarge
	}
	return u.store.writeBytesWith(ctx, u.name, data, (*os.File).Write, syncDirectory, u)
}

func (u *JSONUpdate) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path := u.store.Path(u.name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if u.digest == nil {
			return nil
		}
		return ErrSourceChanged
	}
	if err != nil {
		return err
	}
	if u.digest == nil || !info.Mode().IsRegular() || info.Size() > u.limit {
		return ErrSourceChanged
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, err := io.Copy(hash, &contextReader{ctx: ctx, reader: io.LimitReader(file, u.limit+1)})
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, after) || n > u.limit || !bytes.Equal(u.digest, hash.Sum(nil)) {
		return ErrSourceChanged
	}
	return nil
}
