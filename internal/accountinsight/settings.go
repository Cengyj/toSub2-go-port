package accountinsight

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/store"
)

// Neither the storage adapter nor the caller may mutate the live exclusions
// or the expected contents used to verify a replacement.
func (c Settings) detached() Settings {
	c.ExcludedAccountIDs = append([]string{}, c.ExcludedAccountIDs...)
	return c
}

// Older files could omit the exclusion set or encode it as null. New
// replacements must explicitly contain every switch, even when false.
func (s *Service) readSettings(allowLegacy bool) (Settings, error) {
	var raw json.RawMessage
	if err := s.read("settings.json", &raw); err != nil {
		return Settings{}, err
	}
	var fields map[string]json.RawMessage
	if authmaterial.DecodeMetadata(raw, &fields) != nil || fields == nil {
		return Settings{}, ErrPersistence
	}
	required := []string{"schemaVersion", "revision", "enabled", "automatic", "intervalMinutes", "includeResetCredits"}
	if allowLegacy {
		delete(fields, "excludedAccountIds")
	} else {
		required = append(required, "excludedAccountIds")
	}
	if len(fields) != len(required) {
		return Settings{}, ErrPersistence
	}
	for _, key := range required {
		if value := fields[key]; value == nil || bytes.Equal(value, []byte("null")) {
			return Settings{}, ErrPersistence
		}
	}
	var saved Settings
	if json.Unmarshal(raw, &saved) != nil || validateSettings(saved) != nil {
		return Settings{}, ErrPersistence
	}
	return saved, nil
}

// A repair may follow an unreadable replacement. Never overwrite a newer
// revision that has since become visible. A disconnected caller still needs
// a local readback. Matching contents cannot prove a failed directory sync.
func (s *Service) persistSettings(ctx context.Context, next Settings) (*Settings, error) {
	if disk, err := s.readSettings(true); err == nil && disk.Revision >= next.Revision {
		return &disk, ErrConflict
	}
	err := s.persist(ctx, "settings.json", next.detached())
	if err != nil && !errors.Is(err, store.ErrDurabilityUncertain) {
		return nil, ErrPersistence
	}
	disk, readErr := s.readSettings(false)
	if readErr != nil {
		return nil, ErrPersistenceUncertain
	}
	if err != nil || disk.SchemaVersion != next.SchemaVersion || disk.Revision != next.Revision ||
		disk.Enabled != next.Enabled || disk.Automatic != next.Automatic ||
		disk.IntervalMinutes != next.IntervalMinutes || disk.IncludeResetCredits != next.IncludeResetCredits ||
		!slices.Equal(disk.ExcludedAccountIDs, next.ExcludedAccountIDs) {
		return &disk, ErrPersistenceUncertain
	}
	return &disk, nil
}
