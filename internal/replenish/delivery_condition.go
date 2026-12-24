package replenish

import (
	"context"
	"slices"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Both credential and account uploads use this exact final observation. No
// source can maintain its own count, quota, advance or total-capacity budget.
type deliveryCondition struct {
	advance  *advancePlan
	quota    quotaBaseline
	checked  bool
	countGap bool
	check    func(remote.Observation) error
	rows     []remote.Record
	at       time.Time
	until    time.Time
}

func (s *Service) newDeliveryCondition(ctx context.Context, target string, p Policy, c Connection, r *Run, initial Summary) *deliveryCondition {
	condition := &deliveryCondition{quota: initial.quotaReadingsSince(r.quotaBeforeSend)}
	condition.check = func(live remote.Observation) error {
		if !live.Complete || !freshHealth(live.ObservedAt, time.Now()) {
			return remote.ErrIncomplete
		}
		evidence := sourceEvidence{markers: live.CPAAdvanceDigests}
		if p.SourceScope == SourceProject || p.AdvanceEnabled {
			var err error
			evidence.items, _, err = s.repo.TargetActivity(ctx, target, c.BaseURL)
			if err != nil {
				return ErrProjectUploads
			}
		}
		// Scope and age one private slice, preserving the adapter's records.
		live.Records = slices.Clone(live.Records)
		if p.SourceScope == SourceProject {
			var err error
			live, err = s.scopeProjectRows(ctx, target, c, live, &evidence)
			if err != nil {
				return err
			}
		}
		condition.at = time.Now().UTC()
		v := evaluateUntil(p, live, condition.at, true, &condition.until)
		var err error
		condition.advance, err = s.evaluateAdvance(ctx, target, p, c, &v, evidence, time.Now())
		slots := r.capacity(p, v)
		if slots.ordinaryGap(v) {
			condition.advance = nil
		} else if err != nil {
			return err
		} else if slots.demand(v) > 0 && nextAdvanceCycle(r, v) {
			return errAdvanceNextCycle
		}
		compact := v
		compact.Records = nil
		r.Observation = &compact
		condition.checked = true
		if slots.totalFree <= 0 {
			return errTotalLimit
		}
		if slots.demand(v) == 0 {
			if !v.needsUpload() && v.Reason != "satisfied" && v.Reason != "count_satisfied_quota_unsupported" {
				return conditionUnavailable(v.Reason)
			}
			return ErrGapClosed
		}
		if slots.waitingForQuota(v, r.quotaBeforeSend) {
			return errSameQuotaReading
		}
		condition.rows = v.Records
		condition.countGap = slots.countGap > 0
		condition.quota = v.quotaReadingsSince(r.quotaBeforeSend)
		return nil
	}
	return condition
}

// A local guard or durable intent can outlive a temporary block, cached
// probe or quota reading. Only at that boundary age the very same scoped
// rows. No replacement listing, source, advance reservation or new attempt
// can be admitted by this check.
func (c *deliveryCondition) beforeSend(p Policy, r *Run, expiresAt time.Time) error {
	rows := c.rows
	c.rows = nil
	now := time.Now().UTC()
	if !expiresAt.IsZero() && !now.Before(expiresAt) {
		return inventory.ErrConflict
	}
	if !c.checked {
		return nil // Explicit selection has no policy demand preflight.
	}
	if now.Before(c.at) {
		return conditionUnavailable("observation_stale")
	}
	if now.Before(c.until) {
		return nil
	}
	prior := *r.Observation
	prior.Records = rows
	v := displaySummary(p, prior, now)
	v.Records = nil
	r.Observation = v
	if !v.Complete {
		return conditionUnavailable(v.Reason)
	}
	if v.CountComplete && v.policyCount() == prior.policyCount() {
		v.Advance, v.AdvanceLow = prior.Advance, prior.AdvanceLow
	}
	if c.advance != nil {
		if !v.AdvanceLow {
			v.Reason = "advance_count_incomplete"
			return conditionUnavailable(v.Reason)
		}
		v.Reason = prior.Reason
		return nil
	}
	if prior.QuotaLow && v.QuotaLow {
		return nil
	}
	if prior.CountLow && v.CountLow {
		// A count deficit can already be covered by this round's hidden
		// saves. Only an actual remaining slot can replace expired quota.
		if !c.countGap {
			return conditionUnavailable("count_satisfied_pending_visibility")
		}
		c.quota = nil
		return nil
	}
	return conditionUnavailable(v.Reason)
}
