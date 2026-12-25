package application

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"

	"tosub2-go-port/internal/jobs"
)

type AccountInventoryEntry struct {
	jobs.QueryAccount
	Revision      string
	ExportRegular bool
}

// ReadOnlyAccountInventory shares version projection between usage and model
// services. It retains their historical record set and filesystem change
// detection without reading grant contents, making requests or cloning logs.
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
	// Bind observations to the directory owner and operation before adding
	// file metadata. Equal timestamps alone cannot distinguish reused IDs.
	var buf [96]byte
	revision := append(buf[:0], j.AccountVersion()...)
	info, err := os.Lstat(filepath.Join(root, j.ID, "sub2api-import-oauth.json"))
	regular := err == nil && info.Mode().IsRegular()
	if err == nil {
		revision = strconv.AppendBool(append(revision, '|'), regular)
		revision = strconv.AppendInt(append(revision, '|'), info.Size(), 10)
		revision = strconv.AppendInt(append(revision, '|'), info.ModTime().UnixNano(), 10)
	}
	sum := sha256.Sum256(revision)
	return AccountInventoryEntry{QueryAccount: j, Revision: hex.EncodeToString(sum[:]), ExportRegular: regular}
}
