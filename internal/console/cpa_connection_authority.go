package console

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/privatefile"
)

// Called with cpaMu held. The runtime key alone cannot authorize a new cycle:
// another console sharing this data root may have replaced its destination or
// credential generation.
var errCPAConnectionUnconfirmed = errors.New("CPA 持久连接配置无法确认")

func (s *Server) cpaConnectionConfirmedLocked(ctx context.Context) bool {
	saved, err := s.readCPAConnectionAuthority(ctx)
	return err == nil && s.cpaConnectionMatchesLocked(saved)
}

func (s *Server) cpaConnectionMatchesLocked(saved cpaStoredSettings) bool {
	return saved == s.cpa.cpaStoredSettings
}

func (s *Server) readCPAConnectionAuthority(ctx context.Context) (cpaStoredSettings, error) {
	var saved cpaStoredSettings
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
	var fields map[string]json.RawMessage
	if err != nil || authmaterial.DecodeMetadata(data, &fields) != nil || !completeSettingsFields(fields, reflect.TypeFor[cpaStoredSettings]()) ||
		json.Unmarshal(data, &saved) != nil || saved.Version != 1 || saved.Revision < 1 || saved.Revision > maxCPARevision || saved.uploadOptions().Validate() != nil {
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
