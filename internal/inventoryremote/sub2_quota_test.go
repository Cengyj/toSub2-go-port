package inventoryremote

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSub2ListReadsQuotaSnapshotsWithoutProbing(t *testing.T) {
	stamp := time.Now().UTC().Add(-time.Minute)
	extra := map[string]any{
		"codex_5h_used_percent": 100, "codex_5h_reset_at": stamp.Add(5 * time.Hour).Format(time.RFC3339Nano),
		"codex_7d_used_percent": 8.234, "codex_7d_reset_at": stamp.Add(7 * 24 * time.Hour).Format(time.RFC3339Nano),
		"codex_usage_updated_at": stamp.Format(time.RFC3339Nano), "unrelated": "private-extra",
	}
	var rows []map[string]any
	for i := 1; i <= 5; i++ {
		row := subRow(i)
		// The full list omits group_ids on ungrouped accounts and strips
		// tokens. Quota owners can still be identified without an email.
		delete(row, "group_ids")
		row["created_at"], row["current_concurrency"] = stamp.Format(time.RFC3339Nano), 0
		row["credentials"] = map[string]any{"chatgpt_user_id": "first-quota-owner", "chatgpt_account_id": "shared-workspace"}
		row["extra"] = extra
		rows = append(rows, row)
	}
	rows[2]["credentials"].(map[string]any)["chatgpt_user_id"] = "second-quota-owner"
	rows[3]["parent_account_id"], rows[3]["quota_dimension"] = 1, "spark"
	rows[4]["extra"] = nil
	var requests atomic.Int32
	target := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		subPage(t, w, r, rows)
	})
	o, err := target.Observe(t.Context())
	if err != nil || !o.Complete || !o.IdentitiesRedacted || len(o.Records) != 5 || requests.Load() != 1 {
		t.Fatalf("incomplete account list: %+v, %v, %d requests", o, err, requests.Load())
	}
	for _, r := range o.Records[:4] {
		if r.Short.Source != Sub2QuotaSnapshotSource || r.Week.Source != Sub2QuotaSnapshotSource ||
			r.Short.Status != "known" || r.Short.RemainingBP != 0 || r.Week.Status != "known" || r.Week.RemainingBP != 9177 ||
			!r.Short.UpdatedAt.Equal(stamp) || !r.Week.ValidUntil.Equal(stamp.Add(observationTTL)) || !r.InScope || r.State != Unknown {
			t.Fatalf("unexpected snapshot: %+v", r)
		}
	}
	owner := o.Records[0].QuotaID
	if owner == "" || o.Records[1].QuotaID != owner || slices.Contains([]string{"", owner}, o.Records[2].QuotaID) || o.Records[3].QuotaID != "" {
		t.Fatal("owner identity conflated or shadow counted")
	}
	if r := o.Records[4]; r.Short.Source != Sub2QuotaSnapshotSource || r.Short.Status != "missing" || r.Week.Status != "missing" {
		t.Fatalf("full list row with a missing snapshot: %+v", r)
	}
	encoded, err := json.Marshal(o)
	if err != nil || strings.Contains(string(encoded), "private-extra") || strings.Contains(string(encoded), "first-quota-owner") ||
		!strings.Contains(string(encoded), `"remainingBP":0`) {
		t.Fatal("unexpected public quota projection")
	}
}

func TestSub2QuotaWindowValidity(t *testing.T) {
	now := time.Now().UTC()
	stamp, reset := now.Add(-2*time.Minute), now.Add(time.Minute)
	usedKey, resetKey := "codex_5h_used_percent", "codex_5h_reset_at"
	var cases = []struct {
		name, want string
		modify     func(map[string]any)
	}{
		{"legacy", "known", func(map[string]any) {}},
		{"explicit_versions", "known", func(e map[string]any) {
			e["codex_usage_field_versions"] = map[string]any{usedKey: strconv.FormatInt(stamp.UnixNano(), 10), resetKey: json.Number(strconv.FormatInt(stamp.UnixNano(), 10))}
			e["codex_usage_updated_at"] = now.Format(time.RFC3339Nano)
		}},
		{"stale_field_despite_recent_global_timestamp", "stale", func(e map[string]any) {
			old := strconv.FormatInt(now.Add(-observationTTL).UnixNano(), 10)
			e["codex_usage_field_versions"] = map[string]any{usedKey: old, resetKey: old}
		}},
		{"mixed_field_versions", "unknown", func(e map[string]any) {
			e["codex_usage_field_versions"] = map[string]any{usedKey: strconv.FormatInt(stamp.UnixNano(), 10), resetKey: strconv.FormatInt(now.UnixNano(), 10)}
		}},
		{"missing_field_version", "unknown", func(e map[string]any) { e["codex_usage_field_versions"] = map[string]any{} }},
		{"old_observation", "stale", func(e map[string]any) {
			e["codex_usage_updated_at"] = now.Add(-observationTTL).Format(time.RFC3339Nano)
		}},
		{"passed_reset", "stale", func(e map[string]any) { e[resetKey] = now.Add(-time.Second).Format(time.RFC3339Nano) }},
		{"future_observation", "unknown", func(e map[string]any) { e["codex_usage_updated_at"] = now.Add(time.Second).Format(time.RFC3339Nano) }},
		{"missing_reset", "unknown", func(e map[string]any) { delete(e, resetKey) }},
		{"missing_percent", "missing", func(e map[string]any) { delete(e, usedKey) }},
		{"invalid_percent", "unknown", func(e map[string]any) { e[usedKey] = json.Number("-0.1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			extra := map[string]any{usedKey: json.Number("0"), resetKey: reset.Format(time.RFC3339Nano), "codex_usage_updated_at": stamp.Format(time.RFC3339Nano)}
			tc.modify(extra)
			w := sub2QuotaWindow(extra, "codex_5h_", now)
			if w.Source != Sub2QuotaSnapshotSource || w.Status != tc.want ||
				w.Status == "known" && (w.RemainingBP != 10000 || !w.UpdatedAt.Equal(stamp) || !w.ValidUntil.Equal(reset)) {
				t.Fatalf("unexpected quota window: %+v", w)
			}
		})
	}
}

func TestSub2UnusedWindowAtSampleSecond(t *testing.T) {
	stamp := time.Date(2026, 11, 26, 9, 5, 32, 993966094, time.UTC)
	extra := map[string]any{
		"codex_5h_used_percent": json.Number("0.0"), "codex_5h_reset_at": stamp.Format(time.RFC3339),
		"codex_usage_updated_at": stamp.Format(time.RFC3339Nano),
	}
	window := func(at time.Time) Window { return sub2QuotaWindow(extra, "codex_5h_", at) }
	if w := window(stamp.Add(time.Minute)); w.Status != "known" || w.RemainingBP != 10000 || !w.ValidUntil.Equal(stamp.Add(observationTTL)) {
		t.Fatal("lost the zero-usage measurement at the reset boundary", w)
	}
	if w := window(stamp.Add(observationTTL)); w.Status != "stale" {
		t.Fatal("renewed an old sample", w)
	}
	extra["codex_5h_used_percent"] = json.Number("0.0001")
	if w := window(stamp.Add(time.Minute)); w.Status != "stale" {
		t.Fatal("nonzero usage survived an elapsed reset", w)
	}
}
