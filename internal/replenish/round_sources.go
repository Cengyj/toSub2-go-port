package replenish

import (
	"context"
	"errors"
	"os"
	"time"

	"tosub2-go-port/internal/inventory"
)

// A review replaces the listing and the corresponding inventory together.
// Both sources see that replacement, including an unsent fallback.
type roundObservation struct {
	summary  Summary
	stock    inventory.TargetStock
	owners   *uploadOwners
	limit    int // slots available at this observation
	reviewed bool
}

// A local refusal spends no slot. Only the current observation can share
// the completed delay. Dispatch and suspension both discard it.
func (view *roundObservation) needsReview(p Policy) bool {
	return p.PreUploadReview.Enabled && !view.reviewed
}

func (p Policy) sourceOrder() [2]string {
	if sourcePreference(p.SourcePreference) == AccountsFirst {
		return [2]string{"account", "credentials"}
	}
	return [2]string{"credentials", "account"}
}

// One loop owns the capacity decision and the post-delivery observation.
// An unsent candidate can yield to the next source. A dispatched rejection
// still consumes a slot and needs a fresh listing before any further work.
func (s *Service) replenishRound(ctx context.Context, r *Run, p Policy, c Connection, resumed *resumedRound) string {
	preview := r.Action == "preview"
	var attempted map[string]bool
	if resumed == nil {
		attempted = make(map[string]bool)
	} else {
		attempted = resumed.attempted
	}
	for first := true; ; first = false {
		if err := ctx.Err(); err != nil {
			return code(err)
		}
		o, stock, err := s.observeStock(ctx, r.Target, p, c, r)
		if err != nil {
			return code(err)
		}
		if resumed != nil {
			if !resumed.confirmed(r, c.BaseURL, stock.Activity) {
				return "local_commit_pending"
			}
			resumed = nil // release the receipt index before preparing any new work
		}
		if r.Trigger == "" {
			r.Trigger = o.Reason
		}
		// Even a full pool needs an up-to-date projection of this run's
		// holds. Only the original claims may repair local delivery state.
		r.Pending, err = s.reconcile(ctx, r.Target, c, stock.Activity, o, preview, r)
		if err != nil {
			r.HTTPStatus = httpStatus(err)
			return code(err)
		}
		if !o.needsUpload() {
			return o.Reason
		}
		slots := r.capacity(p, o)
		if reason := r.roundStop(p, o, slots); reason != "" {
			return reason
		}
		// This invocation owns the target lease until it returns. A
		// suspension releases that lease, so resumption checks it again.
		if first && p.CooldownMinutes > 0 {
			if reason := s.checkCooldown(r, p, stock.Activity); reason != "" {
				return reason
			}
		}
		view := roundObservation{summary: o, stock: stock, limit: slots.planLimit(o, p.RoundLimit-r.Dispatched)}
		if preview {
			return s.previewSources(ctx, r, p, c, &view, attempted)
		}
		before := r.Dispatched
		for _, source := range p.sourceOrder() {
			if err := ctx.Err(); err != nil {
				return code(err)
			}
			var reason string
			switch source {
			case "account":
				reason = s.tryAccountSource(ctx, r, p, c, &view)
			case "credentials":
				if !s.repo.Available() {
					continue
				}
				reason = s.tryCredentialSource(ctx, r, p, c, &view, attempted)
			}
			if reason != "" {
				return reason
			}
			if r.Dispatched > before {
				break
			}
		}
		if r.Dispatched == before {
			if err := ctx.Err(); err != nil {
				return code(err)
			}
			if !s.repo.Available() {
				return "inventory_unavailable"
			}
			r.StockShortfall = summarizeStock(view.stock)
			return "inventory_empty"
		}
	}
}

func (r *Run) roundStop(p Policy, o Summary, slots roundCapacity) string {
	switch {
	case slots.demand(o) == 0:
		return "count_satisfied_pending_visibility"
	case slots.waitingForQuota(o, r.quotaBeforeSend):
		return "saved_waiting_quota_reading"
	case !slots.ordinaryGap(o) && nextAdvanceCycle(r, o):
		return "advance_next_cycle"
	case r.Dispatched >= p.RoundLimit:
		return "round_limit"
	case slots.totalFree <= 0:
		return "total_limit"
	}
	return ""
}

// A rejected send consumes a round slot, but never owns the cooldown.
// Compare the target clock with a confirmed save of this operation using
// the same inventory snapshot, including items subsequently reclaimed.
func (s *Service) checkCooldown(r *Run, p Policy, items []inventory.Item) string {
	var last time.Time
	err := read(s.path(r.Target, "dispatch-time"), &last)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return code(err)
	}
	if time.Since(last) >= time.Duration(p.CooldownMinutes)*time.Minute {
		return ""
	}
	if r.Accepted == 0 {
		return "cooldown"
	}
	for i := range r.AccountAttempts {
		if _, at := accountDeliveryClock(r.AccountAttempts[i].Delivery); at.Equal(last) {
			return ""
		}
	}
	for _, claim := range r.Claims {
		item := activityItem(items, claim.ID)
		if item == nil {
			continue
		}
		e := item.UploadAttempt(claim.OperationID).Result
		if e.UploadedAt.Equal(last) && r.matchesAttempt(claim, e) && deliveryOutcome(e.State, e.Code) == "saved" {
			return ""
		}
	}
	return "cooldown"
}

func (s *Service) credentialCandidates(ctx context.Context, r *Run, p Policy, c Connection, view *roundObservation, attempted map[string]bool) ([]inventory.QueueEntry, error) {
	owners, err := s.accountOwners(ctx, r, c, view)
	if err != nil {
		return nil, err
	}
	candidates := r.planCandidates(r.Target, p, view.stock, owners, attempted)
	if r.LocalCandidates == nil {
		count := len(candidates)
		r.LocalCandidates = &count
	}
	return candidates, nil
}

func (s *Service) previewSources(ctx context.Context, r *Run, p Policy, c Connection, view *roundObservation, attempted map[string]bool) string {
	var candidates []inventory.QueueEntry
	var accounts []AccountCandidate
	for _, source := range p.sourceOrder() {
		switch source {
		case "account":
			if len(candidates) >= view.limit {
				continue
			}
			rows, err := s.planAccounts(ctx, r, p, c, view)
			if err != nil {
				return code(err)
			}
			// With credentials first, directory discovery may have added
			// new vetoes. Only the short, already selected queue needs a
			// second look. Keep the plan, skips and local count consistent.
			if len(candidates) > 0 {
				candidates = r.filterCandidates(r.Target, p, candidates, view.owners, attempted)
				*r.LocalCandidates = len(candidates)
			}
			accounts = rows[:min(len(rows), view.limit-len(candidates))]
		case "credentials":
			if !s.repo.Available() {
				r.LocalCandidates = new(int)
				continue
			}
			var err error
			candidates, err = s.credentialCandidates(ctx, r, p, c, view, attempted)
			if err != nil {
				return code(err)
			}
		}
	}
	var credentials []inventory.Selection
	for _, item := range candidates[:min(len(candidates), view.limit-len(accounts))] {
		credentials = append(credentials, item.Selection())
	}
	r.AccountPlan, r.CandidatePlan = accounts, credentials
	r.Planned = len(accounts) + len(credentials)
	if !s.repo.Available() && r.Planned == 0 {
		return "inventory_unavailable"
	}
	if r.Planned < view.limit {
		r.StockShortfall = summarizeStock(view.stock)
		if r.Planned == 0 {
			return "inventory_empty"
		}
		return "inventory_limited"
	}
	return "plan_ready"
}

func (s *Service) tryCredentialSource(ctx context.Context, r *Run, p Policy, c Connection, view *roundObservation, attempted map[string]bool) string {
	candidates, err := s.credentialCandidates(ctx, r, p, c, view, attempted)
	if err != nil {
		return code(err)
	}
	if len(candidates) == 0 {
		return ""
	}
	r.Planned = max(r.Planned, r.Dispatched+min(view.limit, len(candidates)))
	if err := s.current(ctx, r, c); err != nil {
		return code(err)
	}
	if view.needsReview(p) {
		if reason := s.confirmBeforeDelivery(ctx, r, p, c, view); reason != "" {
			return reason
		}
		candidates, err = s.credentialCandidates(ctx, r, p, c, view, attempted)
		if err != nil {
			return code(err)
		}
	}
	// A refused local candidate does not spend the slot or repeat its
	// pre-upload review. Each actual send retains a final admission check.
	for _, candidate := range candidates {
		if err := s.current(ctx, r, c); err != nil {
			return code(err)
		}
		attempted[candidate.ID()] = true
		r.CredentialAttempts = append(r.CredentialAttempts, candidate.ID())
		i, err := s.repo.ClaimCandidate(ctx, r.Target, c.BaseURL, c.Version, p.Revision, newID(), candidate.ClaimVersion(), p.RefreshEnabled)
		if err != nil {
			reason, local := candidateClaimFailure(err, i)
			if !local {
				return reason
			}
			r.CandidateSkips = append(r.CandidateSkips, UploadResult{ID: candidate.ID(), State: i.State, Code: reason, Outcome: "not_sent"})
			continue
		}
		before := r.Dispatched
		result := s.dispatch(ctx, r.Target, p, c, view.summary, r, i, nil)
		if result == "upload_result_unknown" && r.UploadReadback != nil {
			return s.checkUnknownUpload(ctx, c, r)
		}
		if result != "" {
			if !candidateDispatchFailure(result) {
				return result
			}
			outcome := "not_sent"
			if r.Dispatched > before {
				outcome = "rejected"
			}
			r.CandidateSkips = append(r.CandidateSkips, UploadResult{ID: i.ID, OperationID: i.OperationID, State: "skipped", Code: result, Outcome: outcome})
		}
		if r.Dispatched > before {
			break
		}
	}
	return ""
}
