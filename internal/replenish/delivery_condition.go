package replenish

import (
	"context"
	"slices"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

// Both credential and account uploads use this exact final observation. No
// source can maintain its own count, quota, advance or total-capacity budget.
type deliveryCondition struct {
	advance *advancePlan
	quota   map[quotaReading]bool
	checked bool
	check   func(remote.Observation) error
}

func (s *Service) newDeliveryCondition(ctx context.Context, target string, p Policy, c Connection, r *Run, initial Summary) *deliveryCondition {
	condition := &deliveryCondition{quota: initial.quotaReadings()}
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
		v := evaluate(p, live, time.Now(), true)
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
		condition.quota = v.quotaReadings()
		return nil
	}
	return condition
}
