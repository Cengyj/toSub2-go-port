package accountquality

import (
	"context"
	"time"

	"tosub2-go-port/internal/modelprobe"
)

// CheckInventoryUpload borrows the inventory's account lease and journal. Its
// source has no scheduler job. Both sources use the same persisted policy,
// model options, response validation and final admission decision.
func (s *Service) CheckInventoryUpload(ctx context.Context, probe UploadProbe, record func(string) error) (func() error, error) {
	p, e := s.SettingsContext(ctx)
	if e != nil {
		return nil, e
	}
	current := func() error {
		latest, e := s.SettingsContext(ctx)
		if e != nil {
			return e
		}
		if latest.Revision != p.Revision {
			return ErrSuperseded
		}
		return nil
	}
	if !p.Enabled || !p.BeforeUpload {
		return current, nil
	}
	if e = probe.Validate(); e != nil {
		return nil, e
	}
	select {
	case s.runGate <- struct{}{}:
		defer func() { <-s.runGate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if e = current(); e != nil {
		return nil, e
	}
	if e = record("quality_probe_started"); e != nil {
		return nil, e
	}
	// The queue and the durable intent write can outlive the inventory
	// generation, its policy or the caller's admission.
	if e = probe.Validate(); e != nil {
		return nil, e
	}
	if e = current(); e != nil {
		return nil, e
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(p.TimeoutSeconds)*time.Second)
	defer cancel()
	result, probeErr := probe.Run(runCtx, options(p))
	if probeErr == nil && (!validResult(result, p) || result.CheckedAt.After(time.Now().Add(time.Minute))) {
		probeErr = &modelprobe.Error{Code: "invalid_response"}
	}
	if e = probe.Validate(); e != nil {
		return nil, e
	}
	if e = current(); e != nil {
		return nil, e
	}
	decision, e := uploadOutcome(p, &result, probeErr, false)
	outcome := "quality_probe_passed"
	if !decision.Allowed {
		outcome = "quality_probe_blocked"
	} else if probeErr != nil {
		outcome = "quality_probe_failed_allowed"
	} else if result.Verdict == "degraded" {
		outcome = "quality_probe_degraded_allowed"
	}
	if saveErr := record(outcome); saveErr != nil {
		return nil, saveErr
	}
	return current, e
}
