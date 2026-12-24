package console

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"

	"tosub2-go-port/internal/authmaterial"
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
	if s.poolMonitorGate.Load() == nil {
		return nil, false, nil
	}
	snapshot := s.poolSnapshot.Load()
	if snapshot == nil { // construction has not read the authority yet
		return nil, false, nil
	}
	if !snapshot.valid || snapshot.digest == nil {
		return nil, true, replenish.ErrPolicyUnreadable
	}
	data, err := s.readPoolMonitor()
	if err != nil || sha256.Sum256(data) != *snapshot.digest {
		return nil, true, replenish.ErrPolicyUnreadable
	}
	// A peer can migrate v1 while this instance is still running. Historical
	// fallback is valid only while the exact v1 authority remains confirmed;
	// otherwise manual operations could silently reuse superseded policies.
	if snapshot.settings.Version < 2 {
		return nil, false, nil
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

// This cheap veto removes inactive-engine policy I/O on five-second ticks.
// It is not authorization: every admitted round still takes guardMonitor's
// durable checks and cross-process lease before any connection material.
func (s *Server) inventoryAutomaticAllowed(target string) bool {
	gate := s.poolMonitorGate.Load()
	if gate == nil {
		return true
	}
	if gate.Pipeline {
		return gate.Enabled && gate.Target == target
	}
	if !gate.Unified {
		if snapshot := s.poolSnapshot.Load(); snapshot == nil || snapshot.settings.Version == 1 {
			// V1 has no authoritative inventory selection in the gate. Its
			// independent switches still respect a pending connection save.
			return target != "sub2api" || s.sub2MonitorConfirmed()
		}
	}
	return gate.Enabled && gate.Mode == "inventory" && gate.Target == target
}

// V1 has no selected engine. Preserve its conflict checks until an explicit
// unified save. A sole legacy inventory engine can be displayed as selected;
// conflicting legacy intents never gain permission merely through migration.
func (s *Server) inferLegacyMonitorMode() {
	p := &s.poolMonitor
	if p.Version != 1 {
		return
	}
	p.Mode = "accounts"
	if s.replenish == nil {
		return
	}
	o := s.replenish.AutomaticOverview()
	if o.Selection == nil {
		return
	}
	p.InventoryTarget, p.InventoryTargetRevision = o.Selection.Target, o.Selection.Revision
	p.inferLegacyMode(func(target string) bool {
		state := o.Targets[target]
		return state.Readable && (state.Enabled || state.CleanupEnabled)
	})
}

// A missing v1 selection file means inspect the independent switches. Use
// the same rule for startup and for the freshly read editor/migration view.
// A sole active target is an inference, not a persisted selection revision.
func (p *poolMonitorSettings) inferLegacyMode(active func(string) bool) {
	p.Mode = "accounts"
	if p.Enabled {
		return
	}
	var selected string
	for _, target := range []string{"sub2api", "cpa"} {
		if p.InventoryTarget != "" && p.InventoryTarget != target || !active(target) {
			continue
		}
		if selected != "" {
			return // Conflicting legacy intents remain paused.
		}
		selected = target
	}
	if selected != "" {
		p.Mode, p.InventoryTarget = "inventory", selected
	}
}

func decodeUnifiedInventoryPolicy(data []byte) (replenish.Policy, error) {
	var fields map[string]json.RawMessage
	if len(data) == 0 || json.Unmarshal(data, &fields) != nil || fields == nil {
		return replenish.Policy{}, replenish.ErrPolicyUnreadable
	}
	// Go accepts case-folded names and silently decodes null into scalars.
	// Match the exact public names before invoking the typed decoders. In
	// particular the standalone review decoder accepts extension fields for
	// older clients, whereas the unified contract is closed.
	if !completeSettingsFields(fields, reflect.TypeFor[replenish.Policy]()) {
		return replenish.Policy{}, replenish.ErrPolicyUnreadable
	}
	var review map[string]json.RawMessage
	if json.Unmarshal(fields["preUploadReview"], &review) != nil || !completeSettingsFields(review, reflect.TypeFor[replenish.PreUploadReview]()) {
		return replenish.Policy{}, replenish.ErrPolicyUnreadable
	}
	var p replenish.Policy
	if err := authmaterial.DecodeMetadata(data, &p); err != nil {
		return p, err
	}
	return p, nil
}

// Schema 2 always names even an empty legacy inventory selection and revision
// zero. Omitting them would turn a damaged authoritative document into a
// plausible default. V1 keeps its exact original schema until explicit apply.
func (p poolMonitorSettings) MarshalJSON() ([]byte, error) {
	type plain poolMonitorSettings
	if p.Version == 1 {
		p.Mode, p.InventoryTarget, p.InventoryTargetRevision, p.InventoryPolicies = "", "", 0, nil
		return json.Marshal(plain(p))
	}
	return json.Marshal(struct {
		plain
		InventoryTarget         string `json:"inventoryTarget"`
		InventoryTargetRevision int64  `json:"inventoryTargetRevision"`
	}{plain(p), p.InventoryTarget, p.InventoryTargetRevision})
}

// Read a detached candidate with the actual selection from disk. A v1
// runtime may be using an inferred target that has never been committed.
func (s *Server) snapshotLegacyInventory(p *poolMonitorSettings) error {
	if !s.poolMonitorSchemaKnown {
		return errPoolMonitorChanged
	}
	if p.Version >= 2 {
		return nil
	}
	if s.replenish == nil {
		return errors.New("凭证策略服务不可用，未改变原配置")
	}
	return p.attachLegacyInventory(s.replenish.AutomaticSnapshot())
}

func (p *poolMonitorSettings) attachLegacyInventory(view replenish.AutomaticSnapshot) error {
	if view.Unified || view.Selection == nil || len(view.Policies) != 2 {
		return replenish.ErrPolicyUnreadable
	}
	p.Version = 2
	p.InventoryTarget, p.InventoryTargetRevision, p.InventoryPolicies = view.Selection.Target, view.Selection.Revision, view.Policies
	return nil
}

func (s *Server) poolInventoryReceipt(ctx context.Context, state map[string]any, target string) {
	// This receipt is only returned by an explicit successful save, not by
	// high-frequency public overviews. No connection secrets enter a Policy.
	if ctx.Err() == nil {
		state["inventoryPolicyTarget"] = target
		state["inventoryPolicy"] = s.poolMonitor.InventoryPolicies[target]
	}
}
