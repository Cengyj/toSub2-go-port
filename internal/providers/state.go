package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"tosub2-go-port/internal/authmaterial"
)

const customPoolStateVersion = 1

var errPoolPosition = errors.New("invalid custom SMS pool position")

// CustomPoolState is private because the configuration contains API URLs.
// A restart can advance the cursor, but must never recreate a live lease.
type CustomPoolState struct {
	Version int      `json:"version"`
	Entries []string `json:"entries"`
	Next    int      `json:"next"`
}

// Apply the same exact schema to the shared pool and an order's snapshot.
// In particular, an omitted or null cursor must not become zero.
func (s *CustomPoolState) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if authmaterial.ValidateUnambiguousJSON(raw) != nil || json.Unmarshal(raw, &fields) != nil || len(fields) != 3 {
		return errPoolPosition
	}
	var position CustomPoolState
	if json.Unmarshal(fields["version"], &position.Version) != nil || position.Version != customPoolStateVersion ||
		json.Unmarshal(fields["entries"], &position.Entries) != nil || len(position.Entries) == 0 ||
		bytes.Equal(fields["next"], []byte("null")) || json.Unmarshal(fields["next"], &position.Next) != nil ||
		position.Next < 0 || position.Next > len(position.Entries) {
		return errPoolPosition
	}
	*s = position
	return nil
}

func (p *CustomPool) PrivateState() CustomPoolState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return CustomPoolState{Version: customPoolStateVersion, Entries: slices.Clone(p.entries), Next: p.next}
}

func (p *CustomPool) RestorePrivateState(s CustomPoolState) error {
	if p.err != nil || s.Version != customPoolStateVersion || !slices.Equal(s.Entries, p.entries) || s.Next < 0 || s.Next > len(p.entries) {
		return errPoolPosition
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = max(p.next, s.Next)
	return nil
}
