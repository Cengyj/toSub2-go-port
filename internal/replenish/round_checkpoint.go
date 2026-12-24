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

// Only a confirmed save supersedes its predecessor's quota comparison.
// A waiting worker can update its receipt before the round is restored.
// That checkpoint must retain the saved comparison, even if it is empty.
func (r *Run) recordQuotaBaseline(readings map[quotaReading]bool) {
	r.quotaBeforeSend = readings
	r.QuotaCheckpoint = nil
}

func (r *Run) checkpointRound() {
	if r.quotaBeforeSend != nil && r.QuotaCheckpoint == nil {
		r.QuotaCheckpoint = make([]RoundQuotaReading, 0, len(r.quotaBeforeSend))
		for q := range r.quotaBeforeSend {
			r.QuotaCheckpoint = append(r.QuotaCheckpoint, RoundQuotaReading{q.owner, q.source, q.window, q.updated, q.remainingBP})
		}
	}
	if len(r.savedThisRound) == 0 {
		return
	}
	seen := make(map[string]bool, len(r.RoundSaves))
	for _, saved := range r.RoundSaves {
		seen[saved.OperationID] = true
	}
	for _, saved := range r.savedThisRound {
		if !seen[saved.OperationID] {
			r.RoundSaves = append(r.RoundSaves, RoundSave{Source: "credentials", OperationID: saved.OperationID, RemoteID: saved.RemoteID,
				Marker: saved.Binding, Email: saved.Email, UserID: saved.UserID, WorkspaceID: saved.Workspace})
			seen[saved.OperationID] = true
		}
	}
}

func (r *Run) restoreRound() {
	if r.QuotaCheckpoint != nil {
		r.quotaBeforeSend = make(map[quotaReading]bool, len(r.QuotaCheckpoint))
		for _, q := range r.QuotaCheckpoint {
			r.quotaBeforeSend[quotaReading{q.Owner, q.Source, q.Window, q.Updated, q.RemainingBP}] = true
		}
	}
}

func (saved RoundSave) listed(records []remote.Record, redacted bool) bool {
	var match *remote.Record
	for n := range records {
		row := &records[n]
		if row.RemoteID == saved.RemoteID {
			if match != nil {
				return false
			}
			match = row
		}
		marker := row.Binding
		if saved.Source == "account" {
			marker = row.ProjectMarker
		}
		if marker == saved.Marker && row.RemoteID != saved.RemoteID {
			return false
		}
	}
	if match == nil || match.UnrecognizedNote {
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
	return marker == saved.Marker && strings.EqualFold(match.Email, saved.Email) && match.UserID == saved.UserID && match.AccountID == saved.WorkspaceID
}
