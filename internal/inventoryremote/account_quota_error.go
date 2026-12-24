package inventoryremote

import (
	"encoding/json"
	"math/big"
	"time"
)

// The display rounds to basis points. A rounded 100% cannot authorize cleanup.
func quotaPercentExhausted(raw any) bool {
	n, ok := raw.(json.Number)
	if !ok || len(n.String()) > 20 {
		return false
	}
	// Bound the exponent before exact comparison.
	if approx, err := n.Float64(); err != nil || approx != 100 {
		return false
	}
	percent, ok := new(big.Rat).SetString(n.String())
	return ok && percent.Cmp(big.NewRat(100, 1)) == 0
}

// accountQuotaError reports only explicit account exhaustion. Never infer
// scope from free text or silently discard unknown qualifiers on a 429.
func accountQuotaError(raw []byte, email, userID, accountID string, observedAt time.Time) (string, time.Time) {
	body, err := object(raw)
	if err != nil {
		return "", time.Time{}
	}
	return accountQuotaDetails(body, email, userID, accountID, observedAt)
}

func accountQuotaDetails(body map[string]any, email, userID, accountID string, observedAt time.Time) (string, time.Time) {
	detail := mapping(body["error"])
	if detail == nil {
		return "", time.Time{}
	}
	for key, value := range body {
		if key != "error" && !quotaIdentityField(key, value, email, userID, accountID) {
			return "", time.Time{}
		}
	}
	var code string
	for key, value := range detail {
		switch key {
		case "type", "code":
			if key == "type" && value == "billing_error" {
				continue
			}
			s := str(value)
			if (s != "usage_limit_reached" && s != "insufficient_quota") || (code != "" && code != s) {
				return "", time.Time{}
			}
			code = s
		case "message", "plan_type":
			if _, ok := value.(string); !ok {
				return "", time.Time{}
			}
		case "param":
			if value != nil {
				return "", time.Time{}
			}
		case "resets_at", "resets_in_seconds":
			// Checked together below.
		default:
			if !quotaIdentityField(key, value, email, userID, accountID) {
				return "", time.Time{}
			}
		}
	}
	until, ok := quotaReset(detail, "resets_at", "resets_in_seconds", observedAt)
	if !ok || code == "" {
		return "", time.Time{}
	}
	return code, until
}

func quotaIdentityField(key string, value any, email, userID, accountID string) bool {
	switch key {
	case "scope":
		return value == "account"
	case "email":
		want := safeEmail(email)
		return want != "" && safeEmail(str(value)) == want
	case "user_id":
		return userID != "" && safeID(str(value)) == userID
	case "account_id":
		return accountID != "" && safeID(str(value)) == accountID
	default:
		return false
	}
}

// An omitted reset leaves the ordinary observation TTL in force. Any supplied
// reset must be valid, and the earliest one limits the lifetime of the proof.
func quotaReset(fields map[string]any, absolute, relative string, observedAt time.Time) (time.Time, bool) {
	var until time.Time
	if v, present := fields[absolute]; present {
		seconds, ok := positiveInt(v)
		if !ok || seconds > 253402300799 {
			return time.Time{}, false
		}
		until = time.Unix(seconds, 0).UTC()
		if !until.After(observedAt) {
			return time.Time{}, false
		}
	}
	if v, present := fields[relative]; present {
		seconds, ok := positiveInt(v)
		if !ok || seconds > 365*24*60*60 {
			return time.Time{}, false
		}
		if end := observedAt.Add(time.Duration(seconds) * time.Second); until.IsZero() || end.Before(until) {
			until = end
		}
	}
	return until, true
}
