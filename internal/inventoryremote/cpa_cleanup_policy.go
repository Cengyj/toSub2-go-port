package inventoryremote

import (
	"context"
	"net/http"
	"time"
)

type cpaUpstreamCleanupKey struct{}

// WithCPAUpstreamCleanup selects the optional per-account HTTP cleanup rule
// for the read-only inspection and the final preflight of the same operation.
func WithCPAUpstreamCleanup(ctx context.Context) context.Context {
	return context.WithValue(ctx, cpaUpstreamCleanupKey{}, true)
}

const cpaUpstreamConfirmed = "upstream_confirmed"

func cpaUpstreamErrorState(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return Rejected
	case http.StatusPaymentRequired:
		return Failed
	case http.StatusTooManyRequests:
		return Limited
	default:
		return ""
	}
}

// CPACleanupEligible checks the selected rule against the observation. The
// caller matches it to a local upload. Delete repeats the remote file, grant
// and evidence checks before submitting that one filename to the manager.
func CPACleanupEligible(r Record, allowUpstream bool, now time.Time) bool {
	if !r.InScope || r.CleanupProof == "" {
		return false
	}
	if r.UpstreamStatus == http.StatusTooManyRequests {
		return allowUpstream && r.State == Limited && r.Reason == "upstream_quota_exhausted" &&
			r.CleanupStatus == cpaUpstreamConfirmed && r.cpaQuotaUntil != nil && now.Before(*r.cpaQuotaUntil) &&
			r.ProofAt.Equal(r.ObservedAt) && provedTime(r.ObservedAt, now)
	}
	if r.State == Invalid {
		return provedTime(r.ProofAt, now)
	}
	state := cpaUpstreamErrorState(r.UpstreamStatus)
	matchingState := state == r.State || state == Failed && r.State == Limited && r.Reason == "remote_quota_blocked"
	return allowUpstream && state != "" && matchingState && r.CleanupStatus == cpaUpstreamConfirmed && provedTime(r.ObservedAt, now)
}
