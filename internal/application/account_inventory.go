package application

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"tosub2-go-port/internal/jobs"
)

type AccountInventoryEntry struct {
	jobs.QueryAccount
	Revision      string
	ExportRegular bool
}

// ReadOnlyAccountInventory shares version projection between usage and model
// services. It retains their historical record set and filesystem change
// detection, but does no credential/decryption/network I/O or log cloning.
// The grant's bytes, identity and proxy are still checked under the actual
// operation lease immediately before query and commit.
func ReadOnlyAccountInventory(root string, manager *jobs.Manager) []AccountInventoryEntry {
	list := manager.QueryAccounts()
	out := make([]AccountInventoryEntry, 0, len(list))
	for _, j := range list {
		out = append(out, readOnlyAccountEntry(root, j))
	}
	return out
}

func readOnlyAccountEntry(root string, j jobs.QueryAccount) AccountInventoryEntry {
	// Preserve the stored format while avoiding formatted string temporaries
	// for every row of a usage or quality snapshot.
	var buf [192]byte
	revision := j.CreatedAt.UTC().AppendFormat(buf[:0], time.RFC3339Nano)
	revision = append(append(revision, '|'), j.AuthorizationMethod...)
	revision = strconv.AppendInt(append(revision, '|'), int64(j.Attempts), 10)
	revision = j.LastOperationAt.UTC().AppendFormat(append(revision, '|'), time.RFC3339Nano)
	revision = j.UpdatedAt.UTC().AppendFormat(append(revision, '|'), time.RFC3339Nano)
	revision = strconv.AppendBool(append(revision, '|'), j.ResultSaved)
	revision = strconv.AppendBool(append(revision, '|'), j.ProxyConfigured)
	info, err := os.Lstat(filepath.Join(root, j.ID, "sub2api-import-oauth.json"))
	if err == nil {
		revision = strconv.AppendInt(append(revision, '|'), info.Size(), 10)
		revision = strconv.AppendInt(append(revision, '|'), info.ModTime().UnixNano(), 10)
	}
	sum := sha256.Sum256(revision)
	var dst [sha256.Size * 2]byte
	hex.Encode(dst[:], sum[:])
	return AccountInventoryEntry{QueryAccount: j, Revision: string(dst[:]), ExportRegular: err == nil && info.Mode().IsRegular()}
}
