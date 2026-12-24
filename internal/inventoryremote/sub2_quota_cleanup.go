package inventoryremote

import (
	"time"

	"tosub2-go-port/internal/protocol"
)

// Sub2API's handle429 persists the same two timestamps for an exhausted
// Codex window and a generic fallback cooldown. Only an account-wide signal
// tied to the same limit can turn a scheduling block into deletion evidence.
func sub2QuotaCleanupEvidence(r *Record, account map[string]any, source string, now time.Time) (string, time.Time) {
	if account["parent_account_id"] != nil || (account["quota_dimension"] != nil && account["quota_dimension"] != "" && account["quota_dimension"] != "global") {
		return "", time.Time{}
	}
	extra := mapping(account["extra"])
	if protocol.ValidateOAuthExportIdentity(mapping(account["credentials"]), extra, "") != nil {
		return "", time.Time{}
	}
	email, user, workspace, _ := identity(account)
	owner := hash(email, user, workspace, str(account["updated_at"]))
	if source == "cooldown" {
		// Sub2API stores a possibly truncated original body inside TempUnschedState.
		// Never infer the cause from a matched keyword or a partial response.
		rule, err := object([]byte(str(account["temp_unschedulable_reason"])))
		triggered, ok := positiveInt(rule["triggered_at_unix"])
		end, validEnd := positiveInt(rule["until_unix"])
		if err != nil || rule["scope"] != "account" || rule["model"] != nil || !ok || !validEnd || end != r.sub2CleanupUntil.Unix() {
			return "", time.Time{}
		}
		stamp := time.Unix(triggered, 0).UTC()
		if stamp.After(now) || r.Short.UpdatedAt.After(stamp) || r.Week.UpdatedAt.After(stamp) {
			return "", time.Time{}
		}
		code, deadline := accountQuotaError([]byte(str(rule["error_message"])), email, user, workspace, stamp)
		if code == "" {
			return "", time.Time{}
		}
		until := stamp.Add(ObservationTTL)
		if r.sub2CleanupUntil.Before(until) {
			until = *r.sub2CleanupUntil
		}
		if !deadline.IsZero() && deadline.Before(until) {
			until = deadline
		}
		return hash(owner, code), until
	}
	if source != "rate_limit" {
		return "", time.Time{}
	}
	limited, reset := instant(account["rate_limited_at"]), instant(account["rate_limit_reset_at"])

	// The normalized snapshot uses RFC3339 seconds. SetRateLimited records
	// sub-second timestamps after writing that snapshot. Match the same reset,
	// not merely a similar duration or any old 100% reading in the extra map.
	for _, candidate := range []struct {
		prefix  string
		window  Window
		minutes int64
	}{{"codex_7d_", r.Week, 10080}, {"codex_5h_", r.Short, 300}} {
		key, w := candidate.prefix, candidate.window
		if w.Status != "known" || w.Source != Sub2QuotaSnapshotSource || w.RemainingBP != 0 || w.UpdatedAt.Before(limited.Truncate(time.Second)) {
			continue
		}
		windowReset := instant(extra[key+"reset_at"])
		if !windowReset.Equal(reset) && !windowReset.Equal(reset.Truncate(time.Second)) {
			continue
		}
		// RemainingBP rounds to display precision. 99.999% must not authorize deletion.
		if !quotaPercentExhausted(extra[key+"used_percent"]) || !sub2SameQuotaWindow(extra, key, candidate.minutes, w.UpdatedAt, limited, reset) {
			continue
		}
		return hash(owner, key, w.UpdatedAt.Format(time.RFC3339Nano), windowReset.Format(time.RFC3339Nano)), w.ValidUntil
	}
	return "", time.Time{}
}

// Sub2API merges partial snapshots. A single global timestamp can belong to
// a reset-only update that inherited an older 100% reading. A per-field
// version must explicitly cover both values (sub2QuotaWindow checks equality).
func sub2SameQuotaWindow(extra map[string]any, key string, minutes int64, stamp, limited, reset time.Time) bool {
	window, hasWindow := extra[key+"window_minutes"]
	duration, ok := positiveInt(window)
	if hasWindow && (!ok || duration != minutes) {
		return false
	}
	seconds, hasCountdown := extra[key+"reset_after_seconds"]
	countdown, ok := positiveInt(seconds)
	interval := reset.Unix() - stamp.Unix()
	if interval < 0 || interval > minutes*60 || hasCountdown && (!ok || countdown != interval) {
		return false
	}
	if versions, exists := extra["codex_usage_field_versions"]; exists {
		fields := mapping(versions)
		return fields[key+"used_percent"] != nil && fields[key+"reset_at"] != nil
	}
	// Wei-Shaw v0.2.32 has no field versions. Its header-based exhausted
	// window uses now.Add(seconds), unlike body-based rate_limit_exceeded
	// (whole Unix seconds) or the configurable fallback (at most 7200s).
	// Retain ambiguous cases even if the cached percentage says 100.
	return hasWindow && hasCountdown && reset.Nanosecond() != 0 && reset.Sub(limited) > 2*time.Hour && stamp.Equal(limited.Truncate(time.Second))
}
