package replenish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"sort"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Preview, reservations and unavailable-state displays all round down.
func (p Policy) advanceLimit() int { return p.TargetCount * p.AdvancePercent / 100 }

// AdvanceSummary is separate from the current account count and quota. A
// prediction never establishes that a credential is actually unusable.
type AdvanceSummary struct {
	Limit       int    `json:"limit"`
	Used        int    `json:"used"`
	Eligible    int    `json:"eligible"`
	UnknownTime int    `json:"unknownTime"`
	Remaining   int    `json:"remaining"`
	BatchID     string `json:"batchId,omitempty"`
	Reason      string `json:"reason"`
}

type AdvanceMember struct {
	Key         string    `json:"key"`
	RemoteID    string    `json:"remoteId"`
	RemoteIDs   []string  `json:"remoteIds,omitempty"`
	Identity    string    `json:"identity,omitempty"`
	Email       string    `json:"email,omitempty"`
	UploadedAt  time.Time `json:"uploadedAt"`
	EstimatedAt time.Time `json:"estimatedAt"`
}

type AdvanceBatch struct {
	ID      string          `json:"id"`
	Members []AdvanceMember `json:"members"`
	Limit   int             `json:"limit"`
}

type AdvanceUpload struct {
	UploadResult
	Source           string `json:"source,omitempty"`
	AccountID        string `json:"accountId,omitempty"`
	JobID            string `json:"jobId,omitempty"`
	Email            string `json:"email,omitempty"`
	SourceRemoteID   string `json:"sourceRemoteId"`
	VerificationCode string `json:"verificationCode,omitempty"`
}

type advanceClaim struct {
	ClaimRef
	SourceKey          string `json:"sourceKey"`
	AccountOperationID string `json:"accountOperationId,omitempty"`
}

type advanceCohort struct {
	AdvanceBatch
	ConfigRevision string                       `json:"configRevision"`
	Attempts       []advanceClaim               `json:"attempts"`
	Visibility     map[string]advanceVisibility `json:"visibility,omitempty"`
}

type advanceVisibility struct {
	Revision string `json:"revision"`
	Retired  bool   `json:"retired,omitempty"`
}

// Completed cohorts retain only account keys. Run receipts retain the human
// explanation; inventory receipts own delivery outcomes. This journal reserves
// an operation before its send intent, and never invents a second outcome store.
type advanceState struct {
	Schema    int             `json:"schema"`
	Target    string          `json:"target"`
	Instance  string          `json:"instance"`
	Processed map[string]bool `json:"processed"`
	Batch     *advanceCohort  `json:"batch,omitempty"`
}

type advancePlan struct {
	state  advanceState
	source AdvanceMember
	dirty  bool
}

var errAdvanceState = errors.New("提前补充批次无法核实，请检查批次文件或按原操作编号核对回执")
var errAdvanceNextCycle = errors.New("本轮提前批次已结束，下一轮重新检查新批次")

func nextAdvanceCycle(run *Run, summary Summary) bool {
	return run.AdvanceBatch != nil && run.AdvanceBatch.ID != "" && summary.Advance != nil && summary.Advance.BatchID != run.AdvanceBatch.ID
}

func advanceKey(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func (s *Service) advancePath(target string, c Connection) string {
	return s.path(target, "advance-"+advanceKey(c.BaseURL))
}

func (s *Service) readAdvance(target string, c Connection) (advanceState, error) {
	var state advanceState
	err := read(s.advancePath(target, c), &state)
	if errors.Is(err, os.ErrNotExist) {
		return advanceState{Schema: 1, Target: target, Instance: c.BaseURL, Processed: map[string]bool{}}, nil
	}
	if err != nil || state.Schema != 1 && state.Schema != 2 || state.Target != target || state.Instance != c.BaseURL || state.Processed == nil {
		return state, errAdvanceState
	}
	for key, used := range state.Processed {
		if !validJournalDigest(key) || !used {
			return state, errAdvanceState
		}
	}
	if batch := state.Batch; batch != nil {
		if !ValidID(batch.ID) || len(batch.Members) == 0 || len(batch.Attempts) == 0 || batch.ConfigRevision == "" || batch.Limit < 0 || batch.Limit > maxTargetCount {
			return state, errAdvanceState
		}
		members := map[string]bool{}
		remoteIDs := map[string]bool{}
		for _, member := range batch.Members {
			if member.RemoteID == "" || member.Key != advanceKey(member.RemoteID) || member.UploadedAt.IsZero() || members[member.Key] {
				return state, errAdvanceState
			}
			members[member.Key] = true
			remoteIDs[member.RemoteID] = true
			for _, id := range member.RemoteIDs {
				if id == "" {
					return state, errAdvanceState
				}
				remoteIDs[id] = true
			}
		}
		for id, evidence := range batch.Visibility {
			if !remoteIDs[id] || evidence.Revision == "" {
				return state, errAdvanceState
			}
		}
		operations := map[string]bool{}
		for _, claim := range batch.Attempts {
			if claim.AccountOperationID != "" {
				key := "account/" + claim.AccountOperationID
				if state.Schema != 2 || !ValidID(claim.AccountOperationID) || claim.ID != "" || claim.OperationID != "" || claim.Generation != 0 || !members[claim.SourceKey] || operations[key] {
					return state, errAdvanceState
				}
				operations[key] = true
				continue
			}
			if !ValidID(claim.ID) || !ValidID(claim.OperationID) || claim.Generation < 1 || !members[claim.SourceKey] || operations[claim.OperationID] {
				return state, errAdvanceState
			}
			operations[claim.OperationID] = true
		}
	}
	return state, nil
}

func advanceUsable(row *remote.Record, redacted bool, now time.Time) (bool, bool) {
	if redacted {
		return sub2Eligible(row)
	}
	if !freshHealth(row.ObservedAt, now) {
		return false, false
	}
	switch row.State {
	case remote.Normal:
		return row.QuotaID != "", row.QuotaID != ""
	case remote.Invalid, remote.Rejected, remote.Disabled, remote.Limited:
		return false, true
	default:
		return false, false
	}
}

// Match the success clock to the current remote resource. A legacy restricted
// list may omit notes; a conflicting or unrecognized note is never ignored.
func advanceUploadRow(records remoteRecordIndex, owner inventory.Item, redacted bool) *remote.Record {
	if redacted && owner.RemoteID != "" {
		if !records.listsUpload(owner, true) {
			return nil
		}
		return records.byID[owner.RemoteID]
	}
	row := records.matchUpload(owner, redacted)
	if redacted && row != nil && (row.ProjectMarker != "" || row.UnrecognizedNote) {
		return nil
	}
	return row
}

type advanceClock struct {
	row      *remote.Record
	id       string // original resource ID, even in an opaque CPA listing
	email    string
	uploaded time.Time
}

func (c advanceClock) before(other advanceClock) bool {
	if !c.uploaded.Equal(other.uploaded) {
		return c.uploaded.Before(other.uploaded)
	}
	return c.id < other.id
}

// A digest describes the displayed note, never the right to delete, claim,
// or confirm a delivery. Every pointer in the index belongs to this listing.
type advanceListing struct {
	summary *Summary
	index   remoteRecordIndex
	markers map[string]string
	now     time.Time
}

// A repeated projection of one receipt keeps its earliest known upload
// time. Both sources share this deduplication and the unknown count.
func advanceClocks(target, instance string, evidence sourceEvidence, listing advanceListing) ([]advanceClock, int, error) {
	summary, now := listing.summary, listing.now
	items := evidence.items
	if len(summary.Records) == 0 {
		items = nil
	}
	var clocks []advanceClock
	byRow := map[*remote.Record]int{}
	add := func(clock advanceClock) {
		row := clock.row
		if !row.InScope {
			return
		}
		if usable, _ := advanceUsable(row, summary.IdentitiesRedacted, now); !usable {
			return
		}
		if n, exists := byRow[row]; !exists {
			if clocks == nil {
				clocks = make([]advanceClock, 0, min(len(items), len(summary.Records)))
			}
			byRow[row] = len(clocks)
			clocks = append(clocks, clock)
		} else if clock.uploaded.Before(clocks[n].uploaded) {
			clocks[n] = clock
		}
	}
	// A hidden note relies entirely on the local receipt. Wait until all
	// possible owners have been checked before using that marker's clock.
	type hiddenClock struct {
		proof projectBinding
		clock advanceClock
	}
	var hidden []hiddenClock
	byMarker := map[string]int{}
	for n := range items {
		if len(items[n].History) == 0 {
			continue
		}
		for owner := range uploadBindings(items[n], target, instance) {
			if owner.State != "accepted" && owner.State != "verified" && owner.State != "quota_pending" || owner.UploadedAt.IsZero() || owner.UploadedAt.After(now) {
				continue
			}
			row := advanceUploadRow(listing.index, owner, summary.IdentitiesRedacted)
			if row == nil {
				continue
			}
			if _, account := listing.markers[row.RemoteID]; account {
				continue // A project note cannot also identify a stock upload.
			}
			clock := advanceClock{row, row.RemoteID, owner.Email, owner.UploadedAt}
			if row.Binding != "" {
				add(clock)
				continue
			}
			if j, seen := byMarker[owner.Binding]; !seen {
				byMarker[owner.Binding] = len(hidden)
				proof := projectBinding{&items[n], owner.RemoteID, owner.OperationID}
				hidden = append(hidden, hiddenClock{proof, clock})
			} else if !hidden[j].proof.matches(owner) {
				hidden[j] = hiddenClock{}
			} else if clock.uploaded.Before(hidden[j].clock.uploaded) {
				hidden[j].clock = clock
			}
		}
	}
	for _, candidate := range hidden {
		if candidate.proof.item != nil {
			add(candidate.clock)
		}
	}
	if !evidence.partialAccountMarkers {
		if err := evidence.project.accountAdvanceClocks(target, listing, add); err != nil {
			return nil, 0, err
		}
	}
	unknown := 0
	for n := range summary.Records {
		row := &summary.Records[n]
		if _, matched := byRow[row]; matched || !row.InScope {
			continue
		}
		if usable, _ := advanceUsable(row, summary.IdentitiesRedacted, now); usable {
			unknown++
		}
	}
	return clocks, unknown, nil
}

// A persisted cohort already owns its order and clocks. Match only its current
// representatives, including a CPA identity whose first file has changed.
func currentAdvanceSources(clocks []advanceClock, redacted bool) (map[string]bool, map[string]int) {
	current := make(map[string]bool, len(clocks))
	var identities map[string]int
	if !redacted {
		identities = make(map[string]int, len(clocks))
	}
	for n, clock := range clocks {
		if !redacted {
			if prior, exists := identities[clock.row.QuotaID]; exists {
				if !clock.before(clocks[prior]) {
					continue
				}
				delete(current, clocks[prior].id)
			}
			identities[clock.row.QuotaID] = n
		}
		current[clock.id] = true
	}
	return current, identities
}

// Build a new cohort in upload order. CPA triggers once per quota identity,
// retaining every alias for retirement and previously processed checks.
func advanceMembers(clocks []advanceClock, redacted bool, processed map[string]bool) []AdvanceMember {
	if len(clocks) == 0 {
		return nil
	}
	sort.Slice(clocks, func(i, j int) bool { return clocks[i].before(clocks[j]) })
	var identities map[string]int
	if !redacted {
		identities = make(map[string]int, len(clocks))
	}
	members := make([]AdvanceMember, 0, len(clocks))
	ids := make([]string, len(clocks))
	for _, clock := range clocks {
		id := clock.id
		var identity string
		if !redacted {
			identity = clock.row.QuotaID
			if n, exists := identities[identity]; exists {
				members[n].RemoteIDs = append(members[n].RemoteIDs, id)
				continue
			}
			identities[identity] = len(members)
		}
		n := len(members)
		ids[n] = id
		// Bound capacity so adding an alias cannot overwrite the next member.
		members = append(members, AdvanceMember{Key: advanceKey(id), RemoteID: id, RemoteIDs: ids[n : n+1 : n+1],
			Identity: identity, Email: clock.email, UploadedAt: clock.uploaded})
	}
	if len(processed) == 0 {
		return members
	}
	kept := members[:0]
next:
	for _, member := range members {
		if processed[member.Key] {
			continue
		}
		for _, id := range member.RemoteIDs[1:] {
			if processed[advanceKey(id)] {
				continue next
			}
		}
		kept = append(kept, member)
	}
	if len(kept) == 0 {
		return nil
	}
	clear(members[len(kept):])
	return kept
}

// evaluateAdvance is read-only, including previews. Only an admitted operation
// checkpoints visibility or reserves a claim before its durable upload intent.
func (s *Service) evaluateAdvance(ctx context.Context, target string, p Policy, c Connection, summary *Summary, evidence sourceEvidence, now time.Time) (*advancePlan, error) {
	if !p.AdvanceEnabled {
		return nil, nil
	}
	a := &AdvanceSummary{Limit: p.advanceLimit()}
	summary.Advance, summary.AdvanceLow = a, false
	finish := func(reason string, plan *advancePlan, err error) (*advancePlan, error) {
		a.Reason = reason
		if !summary.CountLow && !summary.QuotaLow {
			summary.Reason = reason
		}
		return plan, err
	}
	if !summary.Complete || !freshHealth(summary.At, now) {
		a.Reason = "advance_count_incomplete"
		return nil, nil // Preserve the observation's own failure reason.
	}
	if !evidence.scoped {
		// An all-source listing or a cached status has no live scope pass.
		receipts, err := s.projectReceipts(ctx, target, c.BaseURL, SourceAll, len(summary.Records))
		if err != nil {
			return finish("advance_state_unavailable", nil, errAdvanceState)
		}
		evidence.project = receipts
	}
	index := indexRemoteRecords(summary.Records)
	clocks, unknown, err := advanceClocks(target, c.BaseURL, evidence, advanceListing{summary, index, evidence.markers, now})
	a.UnknownTime = unknown
	if err != nil {
		return finish("advance_state_unavailable", nil, err)
	}
	state, err := s.readAdvance(target, c)
	if err != nil {
		return finish("advance_state_unavailable", nil, err)
	}
	consumed := map[string]bool{}
	var pending bool
	var current map[string]bool
	var currentIdentities map[string]int
	dirty := false
	if batch := state.Batch; batch != nil {
		kept := batch.Attempts[:0]
		for _, claim := range batch.Attempts {
			if claim.AccountOperationID != "" {
				outcome, found := evidence.project.accountOutcome(claim.AccountOperationID)
				if !found {
					return finish("advance_state_unavailable", nil, errAdvanceState)
				}
				if outcome == "saved" || outcome == "unknown" {
					kept = append(kept, claim)
					consumed[claim.SourceKey] = true
					pending = pending || outcome == "unknown"
				}
				continue
			}
			attempt, err := s.repo.ReadUploadAttempt(ctx, claim.ID, claim.OperationID)
			if err != nil || attempt.Result.OperationID != claim.OperationID || attempt.Result.Generation != claim.Generation || attempt.Result.Target != target || attempt.Result.Instance != c.BaseURL {
				return finish("advance_state_unavailable", nil, errAdvanceState)
			}
			outcome := deliveryOutcome(attempt.Result.State, attempt.Result.Code)
			if outcome == "saved" || outcome == "unknown" {
				kept = append(kept, claim)
				consumed[claim.SourceKey] = true
				pending = pending || outcome == "unknown"
			}
		}
		batch.Attempts = kept
		a.Used = len(kept)
		if a.Used == 0 {
			// No request could have created a reserve. Rebuild the cohort from
			// today's actual accounts after a definite refusal/unsent attempt.
			state.Batch = nil
			dirty = true
		} else {
			current, currentIdentities = currentAdvanceSources(clocks, summary.IdentitiesRedacted)
			if batch.Visibility == nil {
				batch.Visibility = map[string]advanceVisibility{}
			}
			alive := false
			for _, member := range batch.Members {
				// A confirmed alias can still represent this quota owner
				// after every recorded filename has disappeared.
				if _, present := currentIdentities[member.Identity]; present {
					alive = true
				}
				ids := member.RemoteIDs
				if len(ids) == 0 {
					ids = []string{member.RemoteID}
				}
				for _, id := range ids {
					presence, exists := batch.Visibility[id]
					if !exists {
						presence.Revision = batch.ConfigRevision
					}
					row, listed := index.byID[id]
					if !listed && target == "cpa" {
						// Missing marker evidence can hide the filename but
						// cannot establish that the account disappeared.
						row, listed = index.byID[remote.CPAFileReference(id)]
					}
					if row == nil && listed {
						// Duplicate IDs prove neither disappearance nor retirement.
						alive = true
						continue
					}
					if row == nil {
						// A changed credential can hide accounts from the list. Until
						// they are observed under that configuration, do not release.
						if presence.Revision != c.Revision && !presence.Retired {
							alive = true
						} else {
							presence.Retired = true
						}
						if batch.Visibility[id] != presence {
							batch.Visibility[id], dirty = presence, true
						}
						continue
					}
					usable, known := advanceUsable(row, summary.IdentitiesRedacted, now)
					alive = alive || usable || !known // moving groups is not death
					presence = advanceVisibility{Revision: c.Revision, Retired: known && !usable}
					if batch.Visibility[id] != presence {
						batch.Visibility[id], dirty = presence, true
					}
				}
			}
			if !alive && !pending {
				for _, member := range batch.Members {
					state.Processed[member.Key] = true
					for _, id := range member.RemoteIDs {
						if id != member.RemoteID {
							state.Processed[advanceKey(id)] = true
						}
					}
				}
				state.Batch, a.Used = nil, 0
				dirty = true
				consumed = map[string]bool{}
			}
		}
	}
	newBatch := state.Batch == nil
	if newBatch {
		members := advanceMembers(clocks, summary.IdentitiesRedacted, state.Processed)
		state.Batch = &advanceCohort{AdvanceBatch: AdvanceBatch{Members: members, Limit: a.Limit}, ConfigRevision: c.Revision}
	}
	batch := state.Batch
	a.BatchID = batch.ID
	var source AdvanceMember
	for n := range batch.Members {
		member := &batch.Members[n]
		member.EstimatedAt = member.UploadedAt.Add(time.Duration(p.LifetimeMinutes) * time.Minute)
		if !newBatch {
			visible := current[member.RemoteID]
			if member.Identity != "" && !summary.IdentitiesRedacted {
				// A replacement under the same filename cannot borrow
				// the former quota owner's position or upload time.
				_, visible = currentIdentities[member.Identity]
			}
			if !visible {
				continue
			}
		}
		if !consumed[member.Key] && !now.Before(member.EstimatedAt.Add(-time.Duration(p.LeadMinutes)*time.Minute)) {
			a.Eligible++
			if source.Key == "" {
				source = *member
			}
		}
	}
	plan := &advancePlan{state: state, source: source, dirty: dirty}
	switch {
	case !summary.CountComplete:
		return finish("advance_count_incomplete", plan, nil)
	case a.Limit == 0:
		return finish("advance_limit_zero", plan, nil)
	case pending:
		return finish("advance_verification_pending", plan, nil)
	case a.Used >= a.Limit:
		return finish("advance_batch_limit", plan, nil)
	case summary.policyCount() < p.TargetCount:
		return finish("advance_waiting_for_count", plan, nil)
	case summary.policyCount() >= p.TargetCount+a.Limit:
		return finish("advance_headroom_full", plan, nil)
	case len(batch.Members) == 0 && unknown > 0:
		return finish("advance_time_unknown", plan, nil)
	case len(batch.Members) == 0:
		return finish("advance_already_handled", plan, nil)
	case a.Eligible == 0:
		return finish("advance_waiting", plan, nil)
	default:
		a.Remaining = min(a.Limit-a.Used, a.Eligible, p.TargetCount+a.Limit-summary.policyCount())
		summary.AdvanceLow = a.Remaining > 0
		return finish("advance_ready", plan, nil)
	}
}

// Checkpoint confirmed visibility when an admitted observation sees the cohort
// through a new management configuration. Status and previews never call this.
// Without it a later disappearance after key rotation would remain ambiguous
// forever. Retired cohorts keep their processed keys even without a new send.
func (s *Service) checkpointAdvance(ctx context.Context, target string, c Connection, plan *advancePlan) error {
	if plan == nil || !plan.dirty {
		return nil
	}
	state := plan.state
	if state.Batch != nil && state.Batch.ID == "" {
		state.Batch = nil
	}
	if err := commit(ctx, s.advancePath(target, c), state); err != nil {
		return errAdvanceState
	}
	return nil
}

func (s *Service) reserveAdvance(ctx context.Context, target string, c Connection, p Policy, plan *advancePlan, item inventory.Item, run *Run) error {
	if plan == nil || plan.source.Key == "" {
		return errAdvanceState
	}
	batch := plan.state.Batch
	if batch.ID == "" {
		batch.ID = newID()
	}
	batch.Limit = p.advanceLimit()
	batch.Attempts = append(batch.Attempts, advanceClaim{ClaimRef: ClaimRef{item.ID, item.OperationID, item.Generation}, SourceKey: plan.source.Key})
	// Reserve first: a crash here leaves a claim without send intent, which is
	// reusable. Once the intent exists, the reservation is already durable.
	if err := commit(ctx, s.advancePath(target, c), plan.state); err != nil {
		return errAdvanceState
	}
	snapshot := batch.AdvanceBatch
	run.AdvanceBatch = &snapshot
	run.AdvanceUploads = append(run.AdvanceUploads, AdvanceUpload{UploadResult: UploadResult{ID: item.ID, OperationID: item.OperationID,
		State: "claimed", Code: "not_attempted", Outcome: "not_sent"}, Email: item.Email, SourceRemoteID: plan.source.RemoteID})
	return commit(ctx, s.runPath(target, run.OperationID), run)
}

func (s *Service) advanceResults(ctx context.Context, run *Run) {
	for n := range run.AdvanceUploads {
		s.advanceResult(ctx, run, &run.AdvanceUploads[n])
	}
}

// A live dispatch owns one reservation. Interrupted runs must resolve
// every reservation against its original independent receipt.
func (s *Service) advanceResult(ctx context.Context, run *Run, row *AdvanceUpload) {
	prior := row.UploadResult
	if row.Source == "account" {
		if run.OperationID == "" {
			return // Rebuilding credential claims alone has no account owner.
		}
		delivery, err := s.readAccountDelivery(ctx, run.Target, row.OperationID)
		if err != nil || !row.projectAccountDelivery(run, delivery) {
			row.Outcome, row.State, row.Code = "unknown", "unconfirmed", "local_commit_pending"
		}
		preserveAdvanceResponse(row, prior)
		return
	}
	attempt, err := s.repo.ReadUploadAttempt(ctx, row.ID, row.OperationID)
	if err != nil {
		row.Outcome, row.State, row.Code = "unknown", "unconfirmed", "local_commit_pending"
	} else {
		row.UploadResult = interruptedUpload(row.UploadResult, attempt)
	}
	// The HTTP result is already known to this run even if committing its
	// inventory receipt failed. Preserve delivery and report local recovery
	// separately; an older unknown journal cannot turn a success into doubt.
	preserveAdvanceResponse(row, prior)
}

func preserveAdvanceResponse(row *AdvanceUpload, prior UploadResult) {
	if (prior.Outcome == "saved" || prior.Outcome == "rejected") && row.Outcome != "saved" && row.Outcome != "rejected" {
		row.UploadResult = prior
		row.Code = "local_commit_pending"
		if prior.Outcome == "saved" {
			row.State = "accepted"
		} else {
			row.State = "upload_failed"
		}
	}
}
