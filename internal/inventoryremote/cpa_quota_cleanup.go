package inventoryremote

import (
	"strconv"
	"time"
)

// The two supported 429 bodies are mutually exclusive. Bind the exact
// account error or exhausted window(s) to the live auth index. Neither the
// raw diagnostic nor the evidence deadline belongs in the receipt.
func cpaQuotaCleanupProof(r *Record, raw []byte, file map[string]any, index string, received time.Time) {
	clocks, ok := cpaGenerationAt(file, r.ObservedAt, time.Second)
	if !ok {
		return
	}
	body, err := object(raw)
	if err != nil {
		return
	}
	var cause string
	var reset time.Time
	if _, present := body["error"]; present {
		cause, reset = accountQuotaDetails(body, r.Email, r.UserID, r.AccountID, r.ObservedAt)
	} else {
		cause, reset = cpaExhaustedWindows(r, body)
	}
	if cause == "" || !reset.IsZero() && !received.Before(reset) {
		return
	}
	until := r.ObservedAt.Add(ObservationTTL)
	if !reset.IsZero() && reset.Before(until) {
		until = reset
	}
	r.Reason, r.CleanupStatus = "upstream_quota_exhausted", cpaUpstreamConfirmed
	parts := []string{"cpa-wham-quota", str(file["id"]), index, cause}
	for _, clock := range clocks {
		parts = append(parts, clock.Format(time.RFC3339Nano))
	}
	r.CleanupProof, r.ProofAt = hash(parts...), r.ObservedAt
	r.cpaQuotaUntil = &until
}

// Capacity accepts several independent indications of a blocked account.
// Deletion requires the account, both flags and a measured window to agree.
func cpaExhaustedWindows(r *Record, body map[string]any) (string, time.Time) {
	if r.UserID == "" || r.AccountID == "" || body["user_id"] != r.UserID || body["account_id"] != r.AccountID {
		return "", time.Time{}
	}
	for key, value := range body {
		switch key {
		case "rate_limit":
		case "plan_type":
			if _, ok := value.(string); !ok {
				return "", time.Time{}
			}
		default:
			if !quotaIdentityField(key, value, r.Email, r.UserID, r.AccountID) {
				return "", time.Time{}
			}
		}
	}
	rate := mapping(body["rate_limit"])
	if rate["allowed"] != false || rate["limit_reached"] != true {
		return "", time.Time{}
	}
	for key := range rate {
		switch key {
		case "allowed", "limit_reached", "primary_window", "secondary_window":
		default:
			return "", time.Time{}
		}
	}
	var previous int64
	var cause string
	var until time.Time
	for _, key := range []string{"primary_window", "secondary_window"} {
		if rate[key] == nil {
			continue
		}
		window := mapping(rate[key])
		for field := range window {
			switch field {
			case "limit_window_seconds", "used_percent", "reset_at", "reset_after_seconds":
			default:
				return "", time.Time{}
			}
		}
		duration, ok := positiveInt(window["limit_window_seconds"])
		if !ok || (duration != 5*3600 && duration != 7*86400) || duration == previous {
			return "", time.Time{}
		}
		previous = duration
		reset, ok := quotaReset(window, "reset_at", "reset_after_seconds", r.ObservedAt)
		if !ok {
			return "", time.Time{}
		}
		if !quotaPercentExhausted(window["used_percent"]) {
			if _, ok := remainingBP(window["used_percent"]); !ok {
				return "", time.Time{}
			}
			continue
		}
		cause += key + ":" + strconv.FormatInt(duration, 10)
		if !reset.IsZero() && (until.IsZero() || reset.Before(until)) {
			until = reset
		}
	}
	return cause, until
}
