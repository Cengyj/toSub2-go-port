package console

import (
	"context"
	"crypto/sha256"

	"tosub2-go-port/internal/replenish"
)

// Providers never acquire poolMonitorMu: the normal overview already holds
// it while asking replenish for its policies. This immutable projection and
// its short publication barrier also protect independent manual operations
// from observing the interval between a rename and its in-memory publication.
type poolMonitorSnapshot struct {
	settings  poolMonitorSettings
	digest    *[32]byte
	valid     bool // structurally readable, also for explicit repair
	confirmed bool // durable publication, required for new account work
}

func (s *Server) publishPoolSnapshotLocked() {
	snapshot := &poolMonitorSnapshot{settings: s.poolMonitor.clone()}
	// An uncertain commit may still be read back and explicitly repaired.
	// Admission separately remains closed until a confirmed save succeeds.
	snapshot.valid = s.poolMonitorSchemaKnown && snapshot.settings.normalize() == nil
	if s.poolMonitorDigest != nil {
		value := *s.poolMonitorDigest
		snapshot.digest = &value
	}
	snapshot.confirmed = snapshot.valid && snapshot.digest != nil && s.poolMonitorError == "" && !s.poolMonitorUncertain
	s.poolSnapshot.Store(snapshot)
}

func (s *Server) confirmedPoolSnapshot() (*poolMonitorSnapshot, bool, error) {
	snapshot := s.poolSnapshot.Load()
	if snapshot == nil || !snapshot.valid || snapshot.digest == nil {
		return nil, true, replenish.ErrPolicyUnreadable
	}
	data, err := s.readPoolMonitor()
	if err != nil || sha256.Sum256(data) != *snapshot.digest {
		return nil, true, replenish.ErrPolicyUnreadable
	}
	return snapshot, true, nil
}

func (s *Server) unifiedInventoryPolicy(target string) (replenish.Policy, bool, error) {
	s.poolSnapshotMu.RLock()
	defer s.poolSnapshotMu.RUnlock()
	snapshot, handled, err := s.confirmedPoolSnapshot()
	if err != nil || !handled {
		return replenish.Policy{}, handled, err
	}
	p, ok := snapshot.settings.InventoryPolicies[target]
	if !ok {
		return replenish.Policy{}, true, replenish.ErrPolicyUnreadable
	}
	return p, true, nil
}

func (s *Server) unifiedInventoryTarget() (replenish.AutomaticTarget, bool, error) {
	s.poolSnapshotMu.RLock()
	defer s.poolSnapshotMu.RUnlock()
	snapshot, handled, err := s.confirmedPoolSnapshot()
	if err != nil || !handled {
		return replenish.AutomaticTarget{}, handled, err
	}
	p := snapshot.settings
	return replenish.AutomaticTarget{Target: p.InventoryTarget, Revision: p.InventoryTargetRevision}, true, nil
}

func (s *Server) unifiedInventoryOverview() (replenish.AutomaticTarget, map[string]replenish.Policy, bool, error) {
	s.poolSnapshotMu.RLock()
	defer s.poolSnapshotMu.RUnlock()
	snapshot, handled, err := s.confirmedPoolSnapshot()
	if err != nil || !handled {
		return replenish.AutomaticTarget{}, nil, handled, err
	}
	p := snapshot.settings
	// The provider only lends the immutable map. AutomaticSnapshot copies
	// the two validated targets before exposing them to the editor.
	return replenish.AutomaticTarget{Target: p.InventoryTarget, Revision: p.InventoryTargetRevision}, p.InventoryPolicies, true, nil
}

// This cheap veto avoids inactive target I/O. The guard also verifies the
// policy file under the cross-process lease before any automatic work.
func (s *Server) inventoryAutomaticAllowed(target string) bool {
	gate := s.poolMonitorGate.Load()
	return gate != nil && gate.Enabled && gate.Target == target
}

func (s *Server) poolInventoryReceipt(ctx context.Context, state map[string]any, target string) {
	// This receipt is only returned by an explicit successful save, not by
	// high-frequency public overviews. No connection secrets enter a Policy.
	if ctx.Err() == nil {
		state["inventoryPolicyTarget"] = target
		state["inventoryPolicy"] = s.poolMonitor.InventoryPolicies[target]
	}
}
