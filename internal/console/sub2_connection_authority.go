package console

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/sub2api"
)

var errSub2ConnectionChanged = errors.New("Sub2API 服务配置已变化或无法核对，请重新加载后再保存")

// Only the persisted connection participates in admission. The same file
// carries legacy schedules and potentially large per-account histories, which
// may legitimately change without invalidating the connection.
type sub2ConnectionBinding struct {
	Version                int                    `json:"version"`
	CredentialRef          string                 `json:"credentialRef"`
	BaseURL                string                 `json:"baseUrl"`
	GroupIDs               []int                  `json:"groupIds"`
	CodexFingerprintMode   string                 `json:"codexFingerprintMode"`
	OpenAIRequestTimezone  string                 `json:"openaiRequestTimezone"`
	InventoryUploadOptions *sub2api.UploadOptions `json:"inventoryUploadOptions"`
	version                privatefile.Version
}

func (b *sub2ConnectionBinding) UnmarshalJSON(data []byte) error {
	type document sub2ConnectionBinding
	var value struct {
		document
		Config *struct {
			BaseURL               string `json:"baseUrl"`
			GroupIDs              []int  `json:"groupIds"`
			CodexFingerprintMode  string `json:"codexFingerprintMode"`
			OpenAIRequestTimezone string `json:"openaiRequestTimezone"`
			AdminAPIKey           string `json:"adminApiKey"`
			APIKey                string `json:"apiKey"`
		} `json:"config"`
	}
	if err := authmaterial.DecodeInventoryMetadata(data, &value); err != nil {
		return err
	}
	*b = sub2ConnectionBinding(value.document)
	// Match MonitorService.Load's historical precedence without retaining
	// plaintext keys in the connection cache. A pending migration is never
	// a usable binding, even if its address and groups are unchanged.
	if legacy := value.Config; legacy != nil {
		if legacy.AdminAPIKey != "" || legacy.APIKey != "" {
			return errSub2ConnectionChanged
		}
		b.BaseURL, b.GroupIDs = legacy.BaseURL, legacy.GroupIDs
		b.CodexFingerprintMode, b.OpenAIRequestTimezone = legacy.CodexFingerprintMode, legacy.OpenAIRequestTimezone
	}
	if b.Version == 0 {
		b.Version = 1
	}
	return nil
}

// Called with monitorMu held. A verified file version can reuse the decoded
// connection, never the decision: compare against the current runtime every
// time. Filesystems without a reliable change stamp always reopen the file.
func (s *Server) sub2ConnectionMatchesLocked(saved sub2api.MonitorConfig) bool {
	path := s.monitorFile()
	before, err := os.Lstat(path)
	if os.IsNotExist(err) {
		// An environment-only legacy connection may have no file. A peer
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
	var b sub2ConnectionBinding
	version := privatefile.VersionOf(before)
	if !readVerifiedSub2File(path, before, func(reader io.Reader) bool {
		decoder := json.NewDecoder(reader)
		if decoder.Decode(&b) != nil {
			return false
		}
		_, err := decoder.Token()
		return err == io.EOF
	}) {
		return nil
	}
	b.version = version
	// Match MonitorService.Load and ConfigureRuntime defaults. Old v2 files
	// omitted the fingerprint mode and may lack a time zone.
	var err error
	if b.BaseURL != "" {
		if b.BaseURL, err = sub2api.ValidateBaseURL(b.BaseURL); err != nil {
			return nil
		}
	}
	// Reference and upload settings must exactly match the version already
	// validated by MonitorService. Only normalize fields with legacy defaults.
	if b.OpenAIRequestTimezone, err = sub2api.NormalizeOpenAIRequestTimezone(b.OpenAIRequestTimezone); err != nil {
		return nil
	}
	if b.CodexFingerprintMode == "" {
		b.CodexFingerprintMode = "session"
	}
	b.InventoryUploadOptions = b.InventoryUploadOptions.Clone()
	return &b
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

// An invalid file or a pending plaintext migration has no comparable
// connection. Only an explicit repair of that exact source is safe.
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

// Legacy account-only monitoring may be configured entirely in memory. A
// durable reference, when present, must still name this process's connection.
func (s *Server) legacySub2ConnectionCurrentLocked() bool {
	saved := s.monitor.Configuration()
	return s.sub2ConnectionMatchesLocked(saved)
}
