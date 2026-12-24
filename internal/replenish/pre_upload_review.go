package replenish

import (
	"context"
	"errors"
	"time"

	"tosub2-go-port/internal/authmaterial"
)

type PreUploadReview struct {
	Enabled         bool `json:"enabled"`
	Count           int  `json:"count"`
	IntervalSeconds int  `json:"intervalSeconds"`
}

var ErrPreUploadReview = errors.New("上传前复核次数须为 1–10 的整数，间隔须为 1–60 的整数秒。启用时，次数 × 间隔 × 单轮上限不得超过 300 秒")

func defaultPreUploadReview() PreUploadReview {
	return PreUploadReview{Count: 1, IntervalSeconds: 10}
}

// Zero represents an older client omitting the object. An explicitly supplied
// object must contain typed values for all three fields.
func (p *PreUploadReview) UnmarshalJSON(data []byte) error {
	var fields struct {
		Enabled         *bool `json:"enabled"`
		Count           *int  `json:"count"`
		IntervalSeconds *int  `json:"intervalSeconds"`
	}
	if err := authmaterial.DecodeMetadata(data, &fields); err != nil {
		return err
	}
	if fields.Enabled == nil || fields.Count == nil || fields.IntervalSeconds == nil || *fields.Count == 0 || *fields.IntervalSeconds == 0 {
		return ErrPreUploadReview
	}
	*p = PreUploadReview{Enabled: *fields.Enabled, Count: *fields.Count, IntervalSeconds: *fields.IntervalSeconds}
	return nil
}

func (p PreUploadReview) valid(roundLimit int) bool {
	if p.Count < 1 || p.Count > 10 || p.IntervalSeconds < 1 || p.IntervalSeconds > 60 {
		return false
	}
	// Reserve at least five minutes of the ten-minute run deadline for the
	// existing inspection, final read, delivery and journal operations.
	return !p.Enabled || roundLimit <= 300/(p.Count*p.IntervalSeconds)
}

type ReviewProgress struct {
	Attempt         int `json:"attempt"`
	Count           int `json:"count"`
	IntervalSeconds int `json:"intervalSeconds"`
}

// Additional observations can stop this claim. They do not change its original
// admission, mutate receipt history, or substitute for the adapter's preflight
// after material preparation.
func (s *Service) confirmBeforeDelivery(ctx context.Context, r *Run, p Policy, c Connection, view *roundObservation) string {
	progress := ReviewProgress{Count: p.PreUploadReview.Count, IntervalSeconds: p.PreUploadReview.IntervalSeconds}
	r.ReviewProgress = &progress
	defer func() { r.ReviewProgress = nil }()
	for progress.Attempt = 1; progress.Attempt <= progress.Count; progress.Attempt++ {
		if err := commit(ctx, s.runPath(r.Target, r.OperationID), r); err != nil {
			return code(err)
		}
		if err := s.waitForReview(ctx, r, c, time.Duration(progress.IntervalSeconds)*time.Second); err != nil {
			return code(err)
		}
		latest, latestItems, err := s.observeStock(ctx, r.Target, p, c, r)
		if err != nil {
			return code(err)
		}
		if err := s.reviewCurrent(ctx, r, c); err != nil {
			return code(err)
		}
		slots := r.capacity(p, latest)
		*view = roundObservation{summary: latest, stock: latestItems, limit: slots.planLimit(latest, p.RoundLimit-r.Dispatched)}
		if slots.demand(latest) == 0 {
			if latest.needsUpload() || latest.Reason == "satisfied" || latest.Reason == "count_satisfied_quota_unsupported" {
				return "gap_rechecked"
			}
			return latest.Reason
		}
		if slots.totalFree <= 0 {
			return "total_limit"
		}
		if slots.waitingForQuota(latest, r.quotaBeforeSend) {
			return "saved_waiting_quota_reading"
		}
		if !slots.ordinaryGap(latest) && nextAdvanceCycle(r, latest) {
			return "advance_next_cycle"
		}
	}
	view.reviewed = true
	return ""
}

func (s *Service) waitForReview(ctx context.Context, r *Run, c Connection, interval time.Duration) error {
	readCtx := inspectionContext(ctx)
	deadline := time.Now().Add(interval)
	for {
		if err := s.reviewCurrent(ctx, r, c); err != nil {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		// Peer processes can change the shared selection, policy or maintenance
		// file. Recheck admission during the wait without touching the target.
		select {
		case <-readCtx.Done():
			return context.Cause(readCtx)
		case <-time.After(min(remaining, time.Second)):
		}
	}
}

func (s *Service) reviewCurrent(ctx context.Context, r *Run, c Connection) error {
	if err := context.Cause(inspectionContext(ctx)); err != nil {
		return err
	}
	return s.current(ctx, r, c)
}
