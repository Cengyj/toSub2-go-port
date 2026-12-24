package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/privatefile"
)

// Called with cpaMu held. The runtime key alone cannot authorize a new cycle:
// another console sharing this data root may have replaced its destination or
// credential generation. Compare only persisted connection fields; the unified
// policy deliberately replaces the in-memory legacy monitor options.
var errCPAConnectionUnconfirmed = errors.New("CPA 持久连接配置无法确认")

func (s *Server) cpaConnectionConfirmedLocked(ctx context.Context) bool {
	saved, err := s.readCPAConnectionAuthority(ctx)
	return err == nil && s.cpaConnectionMatchesLocked(saved)
}

func (s *Server) cpaConnectionMatchesLocked(saved cpaStoredSettings) bool {
	return saved.Version == s.cpa.Version && saved.Revision == s.cpa.Revision && saved.BaseURL == s.cpa.BaseURL &&
		saved.CredentialRef == s.cpa.CredentialRef && saved.Priority == s.cpa.Priority && saved.EffectiveWeight() == s.cpa.EffectiveWeight()
}

func (s *Server) readCPAConnectionAuthority(ctx context.Context) (cpaStoredSettings, error) {
	saved := cpaStoredSettings{cpaMonitorOptions: defaultCPAMonitorOptions()}
	if ctx == nil {
		ctx = context.Background()
	}
	if s.cfg.OutputRoot == "" || ctx.Err() != nil {
		return saved, errCPAConnectionUnconfirmed
	}
	path := filepath.Join(s.cfg.OutputRoot, "cpa-settings.json")
	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return saved, os.ErrNotExist
	}
	if err != nil || !before.Mode().IsRegular() {
		return saved, errCPAConnectionUnconfirmed
	}
	file, err := os.Open(path)
	if err != nil {
		return saved, errCPAConnectionUnconfirmed
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() || privatefile.Verify(file) != nil {
		return saved, errCPAConnectionUnconfirmed
	}
	data, err := privatefile.ReadSized(file, opened.Size(), 64<<10, nil)
	if err != nil || authmaterial.DecodeMetadata(data, &saved) != nil {
		return saved, errCPAConnectionUnconfirmed
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&saved) != nil || saved.Version != 1 || saved.Revision < 0 || saved.UploadOptions.Validate() != nil ||
		saved.cpaMonitorOptions.normalize() != nil {
		return saved, errCPAConnectionUnconfirmed
	}
	// A memory-only connection may keep its address after restart, but
	// clearing a destination always removes the reference from metadata.
	// Never load or later delete a reference with no known destination.
	if saved.CredentialRef != "" && (saved.BaseURL == "" || !cpaCredentialReference.MatchString(saved.CredentialRef)) {
		return saved, errCPAConnectionUnconfirmed
	}
	if saved.BaseURL != "" {
		base, err := cpa.ValidateBaseURL(saved.BaseURL)
		if err != nil || base != saved.BaseURL {
			return saved, errCPAConnectionUnconfirmed
		}
	}
	after, err := os.Lstat(path)
	if err != nil || ctx.Err() != nil || !os.SameFile(opened, after) || opened.Size() != after.Size() || !opened.ModTime().Equal(after.ModTime()) {
		return saved, errCPAConnectionUnconfirmed
	}
	version := privatefile.VersionOf(opened)
	if version.Inode != 0 && !version.Matches(privatefile.VersionOf(after)) {
		return saved, errCPAConnectionUnconfirmed
	}
	return saved, nil
}
