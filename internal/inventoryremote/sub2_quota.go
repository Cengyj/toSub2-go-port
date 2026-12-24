package inventoryremote

import (
	"encoding/json"
	"strconv"
	"time"
)

// Sub2QuotaSnapshotSource identifies window readings already returned by the
// Sub2API account list. Their timestamps belong to the remote measurements.
const Sub2QuotaSnapshotSource = "sub2_quota_snapshot"

func fullSub2Account(account map[string]any) bool {
	_, hasConcurrency := account["current_concurrency"].(json.Number)
	return hasConcurrency && !instant(account["created_at"]).IsZero()
}

func readSub2QuotaSnapshot(r *Record, account map[string]any, fullList bool, now time.Time) {
	extra := mapping(account["extra"])
	_, shortPresent := extra["codex_5h_used_percent"]
	_, weekPresent := extra["codex_7d_used_percent"]
	if !fullList && !shortPresent && !weekPresent {
		return
	}
	r.Short = sub2QuotaWindow(extra, "codex_5h_", now)
	r.Week = sub2QuotaWindow(extra, "codex_7d_", now)
	// Spark children can store model-specific windows for their parent's
	// grant. Only directly identified owners enter the ordinary Codex total.
	if primarySub2Member(account) {
		_, user, workspace, _ := identity(account)
		r.QuotaID = quotaID(user, workspace)
	}
}

func primarySub2Member(account map[string]any) bool {
	dimension := str(account["quota_dimension"])
	return account["parent_account_id"] == nil && (dimension == "" || dimension == "global")
}

func sub2QuotaWindow(extra map[string]any, prefix string, now time.Time) Window {
	usedKey, resetKey := prefix+"used_percent", prefix+"reset_at"
	used := extra[usedKey]
	if used == nil {
		return Window{Status: "missing", Source: Sub2QuotaSnapshotSource}
	}
	stamp := instant(extra["codex_usage_updated_at"])
	reset := instant(extra[resetKey])
	if raw, exists := extra["codex_usage_field_versions"]; exists {
		// The upstream merges partial observations into the same extra map.
		// A newer weekly packet cannot refresh an older short-window field.
		versions := mapping(raw)
		stamp = sub2FieldTime(versions, usedKey)
		if !stamp.Equal(sub2FieldTime(versions, resetKey)) {
			reset = time.Time{}
		}
	}
	if reset.IsZero() || stamp.After(now) {
		return Window{Status: "unknown", Source: Sub2QuotaSnapshotSource, UpdatedAt: stamp}
	}
	// Sub2API serializes a zero reset countdown as the sampling second,
	// rounded to RFC3339 seconds. An explicitly measured zero usage at that
	// instant is already the post-reset reading. Age it from the sample.
	number, _ := used.(json.Number)
	if n, err := number.Float64(); err == nil && n == 0 && reset.Equal(stamp.Truncate(time.Second)) {
		reset = time.Time{}
	}
	return boundedWindow(used, stamp, reset, now, Sub2QuotaSnapshotSource)
}

func sub2FieldTime(versions map[string]any, key string) time.Time {
	value, ok := versions[key]
	if !ok {
		value = versions["_legacy"]
	}
	raw := str(value)
	if number, ok := value.(json.Number); ok {
		raw = number.String()
	}
	ns, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}
