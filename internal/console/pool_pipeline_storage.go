package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

const poolPipelineMaxBytes = 32 << 20
const poolPipelineMaxChildren = 10000
const poolPipelineMaxSub2Rows = 100000 // scopedPages limits the complete population.

type poolSkipped401IDs []int64

func (ids *poolSkipped401IDs) UnmarshalJSON(data []byte) error {
	// Omission supports previous journals. An explicit null must not erase
	// the guard. Bound this flat integer array before allocating entries.
	if len(data) == 0 || data[0] != '[' || bytes.Count(data, []byte(",")) >= poolPipelineMaxSub2Rows {
		return errPoolPipelineStorage
	}
	return json.Unmarshal(data, (*[]int64)(ids))
}

func poolPipelineID() string {
	var value [16]byte
	_, _ = rand.Read(value[:])
	return hex.EncodeToString(value[:])
}

func poolPipelineTarget(target string) bool { return target == "cpa" || target == "sub2api" }

func (c poolPipelineConfiguration) valid() bool {
	return c.Version == 3 && c.Revision > 0 && poolPipelineTarget(c.Target) &&
		c.ConfigRevision != "" && len(c.ConfigRevision) <= 256 && c.Policy.Revision >= 0 &&
		(!c.RepairOnly || c.Target == "cpa" && !c.Policy.Enabled && !c.Policy.CleanupEnabled) &&
		c.Policy.IntervalMinutes >= 1 && c.Policy.IntervalMinutes <= 10080 &&
		c.ReloginCooldownMinutes >= 0 && c.ReloginCooldownMinutes <= 1440
}

func (cycle *poolPipelineCycle) valid() bool {
	if cycle == nil {
		return true
	}
	if !replenish.ValidID(cycle.ID) || !cycle.Configuration.valid() || cycle.StartedAt.IsZero() ||
		!cycle.FinishedAt.IsZero() && cycle.FinishedAt.Before(cycle.StartedAt) || len(cycle.Children) > poolPipelineMaxChildren {
		return false
	}
	if !cycle.Configuration.Enabled || !cycle.validRepairOrder() || !cycle.validPhase() {
		return false
	}
	// Bound the private skip list by the same 100,000-row Sub2API
	// observation. It is searched in place on every cleanup preflight.
	if len(cycle.Skipped401IDs) > 0 {
		if !cycle.Configuration.protectSub2Repairs() || len(cycle.Skipped401IDs)+len(cycle.Children) > poolPipelineMaxSub2Rows {
			return false
		}
		var last int64
		for _, id := range cycle.Skipped401IDs {
			if id <= last || id >= 1<<53 {
				return false
			}
			last = id
		}
	}
	seen := make(map[string]bool, len(cycle.Children))
	for _, child := range cycle.Children {
		if !replenish.ValidID(child.Ref.ChildID) || child.Ref.CycleID != cycle.ID || child.Ref.Target != cycle.Configuration.Target ||
			child.Ref.PolicyRevision != cycle.Configuration.Revision || child.Ref.ConfigRevision != cycle.Configuration.ConfigRevision ||
			child.Ref.Purpose != "repair401" || child.Candidate.JobID == "" || len(child.Candidate.JobID) > 256 || seen[child.Ref.ChildID] {
			return false
		}
		seen[child.Ref.ChildID] = true
		empty := child.State == (jobs.AutomaticChildState{})
		if !empty && (!child.matches(child.State) || child.State.Settled && !child.State.ConfirmedTerminal()) {
			return false
		}
		switch child.Admission {
		case "planned":
			if !empty || child.Code != "" {
				return false
			}
		case "intent":
			if child.State.Admitted || child.State.Settled {
				return false
			}
		case "admitted":
			if !child.State.Admitted {
				return false
			}
		case "not_admitted":
			if !child.localRefusal() && (child.State.Admitted || !child.State.ConfirmedTerminal()) {
				return false
			}
		default:
			return false
		}
	}
	return cycle.Maintenance.OperationID == "" || replenish.ValidID(cycle.Maintenance.OperationID)
}

func (cycle *poolPipelineCycle) validRepairOrder() bool {
	if cycle.RepairBeforeCleanup == cycle.Configuration.protectSub2Repairs() {
		return true
	}
	// An independently scheduled operation is adopted directly into
	// maintenance_wait. It can recover its own receipt (including a lost
	// receipt), but can never authorize a fresh maintenance or repair.
	m := cycle.Maintenance
	if cycle.RepairBeforeCleanup || !cycle.RepairsDone || cycle.RepairCapability != "" ||
		len(cycle.Children) != 0 || len(cycle.Skipped401IDs) != 0 || m.OperationID == "" ||
		!(m.Found || m.Code == "operation_unconfirmed" && m.NeedsReview) {
		return false
	}
	switch cycle.Phase {
	case "maintenance_wait", "finalizing", "settled", "resolved":
		return true
	default:
		return false
	}
}

// The phase is a durable authorization boundary. Neither the two Done
// flags nor a terminal-looking name can skip a waiting child or receipt.
func (cycle *poolPipelineCycle) validPhase() bool {
	m := cycle.Maintenance
	if cycle.Phase == "resolved" {
		// Explicit resolution can preserve incomplete evidence. It does
		// not turn old receipt states into successful outcomes.
		return cycle.Resolution == "finish-waiting" && !cycle.ResolvedAt.IsZero() && !cycle.FinishedAt.IsZero()
	}
	if !cycle.ResolvedAt.IsZero() || cycle.Resolution != "" || (cycle.Phase == "settled") == cycle.FinishedAt.IsZero() {
		return false
	}
	if !cycle.RepairsDone && cycle.Phase != "repair_wait" && len(cycle.Children) != 0 {
		return false
	}
	if cycle.RepairsDone {
		for i := range cycle.Children {
			child := &cycle.Children[i]
			// Old journals may have lost a child receipt after handing
			// off. Retain the completed checkpoint only for review.
			if !child.settled() && !(cycle.NeedsReview && child.Code == "child_unconfirmed" && child.finalReceipt()) {
				return false
			}
		}
	}
	if !cycle.MaintenanceDone && m.OperationID == "" && m != (poolPipelineMaintenance{}) {
		return false
	}
	if m.OperationID != "" && (cycle.Configuration.RepairOnly || !m.validReceipt()) {
		return false
	}
	if cycle.MaintenanceDone && !cycle.maintenanceComplete() {
		return false
	}
	stage := cycle.nextStage()
	switch cycle.Phase {
	case "repair_plan", "repair_wait":
		return stage == "repair_plan" && (cycle.MaintenanceDone || m.OperationID == "")
	case "maintenance_intent":
		return stage == "maintenance_intent"
	case "maintenance_wait":
		return stage == "maintenance_intent" && m.OperationID != ""
	case "finalizing":
		return stage == "finalizing"
	case "settled":
		return cycle.readyToFinish()
	default:
		return false
	}
}

func (document poolPipelineDocument) valid() bool {
	if document.SchemaVersion != 1 || document.Revision >= 1<<53 || document.Next == nil || len(document.Next) > 2 || !document.Current.valid() || !document.Last.valid() {
		return false
	}
	for target, at := range document.Next {
		if !poolPipelineTarget(target) || !at.IsZero() && (at.Year() < 1970 || at.Year() > 9999) {
			return false
		}
	}
	if len(document.ReleasedOperations) > 2 {
		return false
	}
	for target, id := range document.ReleasedOperations {
		if !poolPipelineTarget(target) || !replenish.ValidID(id) {
			return false
		}
	}
	if last, current := document.Last, document.Current; last != nil {
		if last.FinishedAt.IsZero() || current != nil && (current.ID == last.ID ||
			current.Maintenance.OperationID != "" && current.owner().sameOperation(last.owner())) {
			return false
		}
	}
	return document.Current == nil || document.Current.FinishedAt.IsZero()
}

// Both live journals and archives require unambiguous Go field names
// and a known schema. DecodeMetadata also rejects case-folded aliases.
func decodePoolJournal(data []byte, dst any) error {
	if authmaterial.DecodeMetadata(data, dst) != nil {
		return errPoolPipelineStorage
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil {
		return errPoolPipelineStorage
	}
	return nil
}

func (p *poolPipeline) readDocument(ctx context.Context) (poolPipelineDocument, error) {
	document, err := p.readDocumentSnapshot(ctx, nil)
	if c := document.Current; err == nil && c != nil && c.Maintenance.OperationID != "" {
		// A pre-upgrade coordinator could already have adopted a second
		// parent. Check a restored operation before workers, resume or
		// explicit resolution can make any further changes.
		err = p.checkScheduleOwnership(ctx, document.Last, c.owner())
	}
	return document, err
}

func (p *poolPipeline) readDocumentSnapshot(ctx context.Context, snapshot *poolHistorySnapshot) (poolPipelineDocument, error) {
	data, info, err := p.readPrivate(ctx, filepath.Join(p.root, "state.json"))
	if errors.Is(err, os.ErrNotExist) && !p.journalSeen.Load() {
		return poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}}, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return poolPipelineDocument{}, ctx.Err()
		}
		return poolPipelineDocument{}, errPoolPipelineStorage
	}
	p.journalSeen.Store(true)
	if err := p.confirmJournal(info); err != nil {
		return poolPipelineDocument{}, err
	}
	var document poolPipelineDocument
	if decodePoolJournal(data, &document) != nil {
		return poolPipelineDocument{}, errPoolPipelineStorage
	}
	// The previous coordinator could keep a stale settled/waiting bit
	// when its exact-ID lookup failed. Never grant completion from it.
	if c := document.Current; c != nil && c.Phase == "maintenance_wait" && c.NeedsReview {
		m := &c.Maintenance
		if m.Found && m.NeedsReview && m.Code == "operation_unconfirmed" {
			m.Settled, m.Waiting = false, false
		}
	}
	if !document.valid() {
		return poolPipelineDocument{}, errPoolPipelineStorage
	}
	if last := document.Last; last != nil {
		target := last.Configuration.Target
		if due := last.nextInspection(); due.After(document.Next[target]) {
			document.Next[target] = due
		}
	}
	if snapshot != nil {
		snapshot.captureJournal(info, data)
	}
	return document, nil
}

func (p *poolPipeline) readPrivate(ctx context.Context, path string) ([]byte, os.FileInfo, error) {
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	for range 3 {
		before, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, os.ErrNotExist
		}
		if err != nil || !before.Mode().IsRegular() || before.Size() > poolPipelineMaxBytes {
			return nil, nil, errPoolPipelineStorage
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, nil, errPoolPipelineStorage
		}
		info, err := file.Stat()
		if err != nil || privatefile.Verify(file) != nil || !info.Mode().IsRegular() || info.Size() > poolPipelineMaxBytes {
			_ = file.Close()
			return nil, nil, errPoolPipelineStorage
		}
		if !os.SameFile(before, info) {
			_ = file.Close()
			continue
		}
		data, err := privatefile.ReadSized(file, info.Size(), poolPipelineMaxBytes, nil)
		_ = file.Close()
		if err != nil {
			return nil, nil, errPoolPipelineStorage
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		return data, info, nil
	}
	return nil, nil, errPoolPipelineStorage
}

// This only proves the directory entry, never the contents. Use change
// time as well where available, including for a same-size in-place edit
// with a restored modification time. Every reader still opens the file.
func samePoolJournalFile(before, after os.FileInfo) bool {
	if before == nil || after == nil || !os.SameFile(before, after) || before.Mode() != after.Mode() ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return false
	}
	v := privatefile.VersionOf(before)
	return v.Inode == 0 || v.Matches(privatefile.VersionOf(after))
}

// A rename can be visible even when the previous process failed to flush
// its directory. Confirm a newly observed journal once before using it as
// authority. File content and permissions are still checked on every read.
func (p *poolPipeline) confirmJournal(info os.FileInfo) error {
	p.mu.Lock()
	proof := p.journalProof
	p.mu.Unlock()
	if samePoolJournalFile(proof, info) {
		return nil
	}
	if err := p.syncJournal(p.root); err != nil {
		return errors.Join(errPoolPipelineStorage, privatefile.ErrDurabilityUncertain)
	}
	current, err := os.Lstat(filepath.Join(p.root, "state.json"))
	if err != nil || !samePoolJournalFile(info, current) {
		return errPoolPipelineStorage
	}
	p.mu.Lock()
	p.journalProof = info
	p.mu.Unlock()
	return nil
}

func (p *poolPipeline) saveDocument(ctx context.Context, document *poolPipelineDocument) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if document.Revision >= 1<<53-1 {
		return errPoolPipelineStorage
	}
	document.Revision++
	if !document.valid() {
		return errPoolPipelineStorage
	}
	info, err := p.writeJSON(ctx, filepath.Join(p.root, "state.json"), document)
	if err == nil || errors.Is(err, privatefile.ErrDurabilityUncertain) {
		p.journalSeen.Store(true)
		p.mu.Lock()
		p.journalProof = info
		if c := document.Current; err == nil && c != nil && c.Maintenance.OperationID != "" {
			// A new ID belongs to this parent. Existing IDs were checked
			// on adoption or when reading the original document.
			p.knownOwner = c.owner()
		}
		p.mu.Unlock()
	}
	p.publish(*document, err)
	return err
}

func (p *poolPipeline) saveJSON(ctx context.Context, path string, value any) error {
	_, err := p.writeJSON(ctx, path, value)
	return err
}

func (p *poolPipeline) writeJSON(ctx context.Context, path string, value any) (os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > poolPipelineMaxBytes {
		return nil, errPoolPipelineStorage
	}
	if err := p.persist(ctx, path, data); err != nil {
		if errors.Is(err, privatefile.ErrDurabilityUncertain) {
			return nil, errors.Join(errPoolPipelineStorage, privatefile.ErrDurabilityUncertain)
		}
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil, ctx.Err()
		}
		return nil, errPoolPipelineStorage
	}
	// Once the atomic write succeeded, cancellation may stop the next
	// stage but cannot undo this checkpoint or skip its local readback.
	current, info, err := p.readPrivate(context.WithoutCancel(ctx), path)
	if err != nil || !bytes.Equal(current, data) {
		return nil, errPoolPipelineStorage
	}
	return info, nil
}
