package console

import (
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/sub2api"
)

var errSub2ConnectionChanged = errors.New("Sub2API 服务配置已变化或无法核对，请重新加载后再保存")

// Keep only connection fields in the cache. Changes to the private
// diagnostics and per-account histories do not change the connection.
type sub2ConnectionBinding struct {
	sub2api.MonitorConfig
	version privatefile.Version
}

// Called with monitorMu held. A verified file version can reuse the decoded
// connection, never the decision: compare against the current runtime every
// time. Filesystems without a reliable change stamp always reopen the file.
func (s *Server) sub2ConnectionMatchesLocked(saved sub2api.MonitorConfig) bool {
	path := s.monitorFile()
	before, err := os.Lstat(path)
	if os.IsNotExist(err) {
		// An environment-only connection may have no file. A peer
		// publishing the first durable binding still supersedes it.
		return !s.sub2ConnectionOnDisk && saved.CredentialRef == ""
	}
	if err != nil || !before.Mode().IsRegular() {
		return false
	}
	s.sub2ConnectionOnDisk = true
	b := s.sub2Connection
	if b == nil || !b.version.Matches(privatefile.VersionOf(before)) {
		b = readSub2ConnectionBinding(path, before)
		if b == nil {
			return false
		}
		s.sub2Connection = b
	}
	if saved.CodexFingerprintMode == "" {
		saved.CodexFingerprintMode = "session"
	}
	return b.Version == saved.Version && b.CredentialRef == saved.CredentialRef && b.BaseURL == saved.BaseURL &&
		b.CodexFingerprintMode == saved.CodexFingerprintMode && b.OpenAIRequestTimezone == saved.OpenAIRequestTimezone &&
		slices.Equal(b.GroupIDs, saved.GroupIDs) && reflect.DeepEqual(b.InventoryUploadOptions, saved.InventoryUploadOptions)
}

func readSub2ConnectionBinding(path string, before os.FileInfo) *sub2ConnectionBinding {
	var state sub2api.MonitorState
	if !readVerifiedSub2File(path, before, func(reader io.Reader) bool {
		data, err := io.ReadAll(reader)
		if err != nil {
			return false
		}
		state, err = sub2api.DecodeMonitorState(data)
		return err == nil
	}) {
		return nil
	}
	if state.CodexFingerprintMode == "" {
		state.CodexFingerprintMode = "session"
	}
	return &sub2ConnectionBinding{
		MonitorConfig: sub2api.MonitorConfig{
			Version: state.Version, CredentialRef: state.CredentialRef,
			BaseURL: state.BaseURL, GroupIDs: state.GroupIDs,
			CodexFingerprintMode: state.CodexFingerprintMode, OpenAIRequestTimezone: state.OpenAIRequestTimezone,
			InventoryUploadOptions: state.InventoryUploadOptions.Clone(),
		},
		version: privatefile.VersionOf(before),
	}
}

// Read the verified regular file without allocating its reported size.
// The same checks apply to ordinary metadata and exceptional repair reads.
func readVerifiedSub2File(path string, before os.FileInfo, consume func(io.Reader) bool) bool {
	if before == nil || !before.Mode().IsRegular() {
		return false
	}
	version := privatefile.VersionOf(before)
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() || privatefile.Verify(file) != nil {
		return false
	}
	reader := &io.LimitedReader{R: file, N: before.Size() + 1}
	if !consume(reader) || reader.N != 1 {
		return false
	}
	after, err := os.Lstat(path)
	return err == nil && os.SameFile(before, after) && after.Size() == before.Size() && after.ModTime().Equal(before.ModTime()) &&
		(version.Inode == 0 || version.Matches(privatefile.VersionOf(after)))
}

// An invalid file has no comparable binding. An explicit repair must still
// match the exact file observed at startup.
func sub2RepairFileDigest(path string, before os.FileInfo) *[sha256.Size]byte {
	hash := sha256.New()
	if !readVerifiedSub2File(path, before, func(reader io.Reader) bool {
		_, err := io.Copy(hash, reader)
		return err == nil
	}) {
		return nil
	}
	var digest [sha256.Size]byte
	hash.Sum(digest[:0])
	return &digest
}

func (s *Server) sub2RepairSourceCurrent() bool {
	if s.sub2RepairDigest == nil {
		return false
	}
	path := s.monitorFile()
	info, _ := os.Lstat(path)
	current := sub2RepairFileDigest(path, info)
	return current != nil && *current == *s.sub2RepairDigest
}

// A protected upload binding may still be readable after an unconfirmed
// monitor replacement. It cannot confirm that separate service write.
func (s *Server) sub2MonitorConfirmed() bool {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	return !s.monitorUncertain
}
