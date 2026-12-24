package replenish

import (
	"context"
	"sort"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Only this round's receipts need full file evidence under Scope=all.
// Advance timing can use existing list and quota evidence for prior uploads.
func (r *Run) observationContext(ctx context.Context, p Policy, markers ...string) context.Context {
	if r.Target == "cpa" && p.AdvanceEnabled {
		ctx = remote.WithCPAAdvanceEvidence(ctx)
	}
	if p.SourceScope == SourceProject {
		return remote.WithProjectSources(ctx)
	}
	for _, saved := range r.RoundSaves {
		if saved.Source == "account" {
			markers = append(markers, saved.Marker)
		}
	}
	if len(markers) == 0 {
		return ctx
	}
	return remote.WithProjectMarkers(ctx, markers)
}

// A saved creation reserves capacity across a suspended account login. This
// is receipt metadata, not an inventory item or a substitute for observation.
type RoundSave struct {
	Source      string `json:"source"`
	OperationID string `json:"operationId"`
	RemoteID    string `json:"remoteId"`
	Marker      string `json:"marker"`
	Email       string `json:"email"`
	UserID      string `json:"userId"`
	WorkspaceID string `json:"workspaceId"`
}

func (d *AccountDelivery) roundSave() RoundSave {
	return RoundSave{"account", d.OperationID, d.RemoteID, d.Marker, d.Email, d.UserID, d.WorkspaceID}
}

func credentialRoundSave(item *inventory.Item) RoundSave {
	return RoundSave{Source: "credentials", OperationID: item.OperationID, RemoteID: item.RemoteID,
		Marker: item.Binding, Email: item.Email, UserID: item.UserID, WorkspaceID: item.Workspace}
}

// Only a continuation capable of dispatching needs to reconstruct capacity.
// The waiting parent predates Results. Every claim has exactly one save or
// skip, and every prior account delivery already has its own receipt.
type resumedClaim struct {
	claim *ClaimRef
	save  *RoundSave
	skip  *UploadResult
}

type resumedRound struct {
	byOperation map[string]resumedClaim
	attempted   map[string]bool
}

func (r *Run) resumeBudget(limit int) (*resumedRound, error) {
	if r.Accepted != len(r.RoundSaves) || r.Dispatched < r.Accepted || r.Dispatched > limit ||
		len(r.Results) != 0 || r.UploadReadback != nil {
		return nil, ErrStorage
	}
	byOperation := make(map[string]resumedClaim, max(len(r.Claims), len(r.RoundSaves)))
	for n := range r.RoundSaves {
		save := &r.RoundSaves[n]
		if byOperation[save.OperationID].save != nil || !acceptedUpload(r.Target, save.RemoteID, 0) || save.Marker == "" {
			return nil, ErrStorage
		}
		byOperation[save.OperationID] = resumedClaim{save: save}
	}
	sent := r.Accepted
	for n := range r.AccountAttempts {
		d := &r.AccountAttempts[n].Delivery
		switch d.Outcome {
		case "saved":
			if save := byOperation[d.OperationID].save; save == nil || *save != d.roundSave() {
				return nil, ErrStorage
			}
			delete(byOperation, d.OperationID)
		case "rejected":
			sent++
		}
	}
	for n := range r.CandidateSkips {
		row := &r.CandidateSkips[n]
		if row.OperationID == "" {
			continue // eligibility or claim failed before an operation existed
		}
		if _, exists := byOperation[row.OperationID]; exists || row.Outcome != "not_sent" && row.Outcome != "rejected" {
			return nil, ErrStorage
		}
		if row.Outcome == "rejected" {
			sent++
		}
		byOperation[row.OperationID] = resumedClaim{skip: row}
	}
	if sent != r.Dispatched || len(r.Claims) != len(byOperation) {
		return nil, ErrStorage
	}
	attempted := make(map[string]bool, max(len(r.CredentialAttempts), len(r.Claims), len(r.CandidateSkips)))
	for n := range r.Claims {
		claim := &r.Claims[n]
		prior, ok := byOperation[claim.OperationID]
		if !ok || !claim.valid() || prior.claim != nil || attempted[claim.ID] ||
			prior.skip != nil && prior.skip.ID != claim.ID || prior.save != nil && prior.save.Source != "credentials" {
			return nil, ErrStorage
		}
		prior.claim = claim
		byOperation[claim.OperationID] = prior
		attempted[claim.ID] = true
	}
	// Eligibility failures precede a claim and therefore may appear only
	// in CandidateSkips. Build the runner's attempt set from both sources.
	for _, row := range r.CandidateSkips {
		attempted[row.ID] = true
	}
	for _, id := range r.CredentialAttempts {
		if !attempted[id] {
			return nil, ErrStorage
		}
	}
	return &resumedRound{byOperation: byOperation, attempted: attempted}, nil
}

// TargetStock.Activity is ordered by inventory ID, including old and
// removed bindings. The original operation may no longer be the latest.
func activityItem(items []inventory.Item, id string) *inventory.Item {
	n := sort.Search(len(items), func(i int) bool { return items[i].ID >= id })
	if n == len(items) || items[n].ID != id {
		return nil
	}
	return &items[n]
}

func (resumed *resumedRound) confirmed(r *Run, instance string, items []inventory.Item) bool {
	for _, prior := range resumed.byOperation {
		item := activityItem(items, prior.claim.ID)
		if item == nil {
			return false
		}
		a := item.UploadAttempt(prior.claim.OperationID)
		e := a.Result
		if !r.matchesAttempt(*prior.claim, e) || e.Instance != instance {
			return false
		}
		outcome := interruptedUpload(UploadResult{}, a).Outcome
		if prior.skip != nil {
			if outcome != prior.skip.Outcome {
				return false
			}
		} else if outcome != "saved" || e.RemoteID != prior.save.RemoteID || e.Binding != prior.save.Marker {
			return false
		}
	}
	return true
}

type RoundQuotaReading struct {
	Owner       string    `json:"owner"`
	Source      string    `json:"source"`
	Window      int       `json:"window"`
	Updated     time.Time `json:"updated"`
	RemainingBP int       `json:"remainingBP"`
}

// Each built-in window occupies at most 182 bytes in the run journal.
// Leave room for receipts and avoid collecting an entire list per save.
const maxQuotaCheckpointKeys = maxMetadataSize / 256

// Only confirmed deliveries consume quota readings. A temporarily hidden
// owner can return with the same cached measurement later in this round.
func (r *Run) recordQuotaBaseline(readings quotaBaseline) {
	r.mergeQuotaReadings(readings, maxQuotaCheckpointKeys)
}

func (b quotaBaseline) fitsUpdate(readings quotaBaseline, limit int) bool {
	remaining := limit - len(b)
	if len(readings) <= remaining {
		return true
	}
	for key := range readings {
		if _, known := b[key]; !known {
			if remaining <= 0 {
				return false
			}
			remaining--
		}
	}
	return true
}

func (r *Run) mergeQuotaReadings(readings quotaBaseline, limit int) {
	r.QuotaCheckpoint = nil
	if readings == nil {
		r.quotaBeforeSend, r.QuotaOmittedThrough = nil, nil
		return
	}
	if r.quotaBeforeSend == nil && len(readings) <= limit && r.QuotaOmittedThrough == nil {
		r.quotaBeforeSend = readings
		return
	}
	// If the complete update cannot fit, keep the existing exact entries
	// and one cutoff for the rest. Never evict an arbitrary owner and then
	// treat its reappearance as new evidence. Update known keys as usual.
	if r.quotaBeforeSend == nil {
		r.quotaBeforeSend = make(quotaBaseline)
	}
	complete := r.QuotaOmittedThrough == nil && r.quotaBeforeSend.fitsUpdate(readings, limit)
	var omitted time.Time
	for key, value := range readings {
		if !complete {
			if _, saved := r.quotaBeforeSend[key]; !saved {
				if value.updated.After(omitted) {
					omitted = value.updated
				}
				continue
			}
		}
		r.quotaBeforeSend.retainLatest(key, value)
	}
	if !omitted.IsZero() && (r.QuotaOmittedThrough == nil || omitted.After(*r.QuotaOmittedThrough)) {
		r.QuotaOmittedThrough = new(omitted)
	}
}

func (r *Run) checkpointRound() {
	if r.quotaBeforeSend != nil && r.QuotaCheckpoint == nil {
		r.QuotaCheckpoint = make([]RoundQuotaReading, 0, len(r.quotaBeforeSend))
		for k, q := range r.quotaBeforeSend {
			r.QuotaCheckpoint = append(r.QuotaCheckpoint, RoundQuotaReading{k.owner, k.source, k.window, q.updated, q.remainingBP})
		}
	}
	if len(r.savedThisRound) == 0 {
		return
	}
	seen := make(map[string]bool, len(r.RoundSaves))
	for _, saved := range r.RoundSaves {
		seen[saved.OperationID] = true
	}
	for n := range r.savedThisRound {
		saved := credentialRoundSave(&r.savedThisRound[n])
		if !seen[saved.OperationID] {
			r.RoundSaves = append(r.RoundSaves, saved)
			seen[saved.OperationID] = true
		}
	}
}

func (r *Run) restoreRound() {
	if r.QuotaCheckpoint != nil {
		r.quotaBeforeSend = make(quotaBaseline, len(r.QuotaCheckpoint))
		for _, q := range r.QuotaCheckpoint {
			// Earlier checkpoints included older aliases in arbitrary order.
			r.quotaBeforeSend.retainLatest(quotaWindow{q.Owner, q.Source, q.Window}, quotaReading{q.Updated.UTC(), q.RemainingBP})
		}
	}
}

// Callers first require a unique ID with no copy of the marker elsewhere.
func (saved RoundSave) matchesListing(match *remote.Record, redacted bool) bool {
	if saved.Marker == "" || match.UnrecognizedNote {
		return false
	}
	marker := match.Binding
	other := match.ProjectMarker
	if saved.Source == "account" {
		marker, other = match.ProjectMarker, match.Binding
	}
	if marker != "" && marker != saved.Marker || other != "" {
		return false
	}
	if redacted {
		return true
	}
	return marker == saved.Marker && saved.Email != "" && strings.EqualFold(match.Email, saved.Email) &&
		saved.UserID != "" && match.UserID == saved.UserID && saved.WorkspaceID != "" && match.AccountID == saved.WorkspaceID
}
