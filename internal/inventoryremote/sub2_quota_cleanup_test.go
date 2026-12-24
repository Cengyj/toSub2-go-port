package inventoryremote

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func sub2ExhaustedFields(stamp, reset time.Time, prefix string) map[string]any {
	version := strconv.FormatInt(stamp.Truncate(time.Second).UnixNano(), 10)
	return map[string]any{
		"rate_limited_at": stamp.Format(time.RFC3339Nano), "rate_limit_reset_at": reset.Format(time.RFC3339Nano),
		"extra": map[string]any{"codex_usage_field_versions": map[string]any{prefix + "used_percent": version, prefix + "reset_at": version},
			prefix + "used_percent": json.Number("100"), prefix + "reset_at": reset.Format(time.RFC3339), "codex_usage_updated_at": stamp.Format(time.RFC3339),
		},
	}
}

func TestSub2Quota429RequiresCurrentAccountExhaustion(t *testing.T) {
	now := time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)
	stamp, reset := now.Add(-time.Minute+500*time.Millisecond), now.Add(time.Hour+500*time.Millisecond)
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"short", true}, {"week", true}, {"partial", false}, {"rounded", false}, {"zero", false}, {"missing", false}, {"null", false},
		{"stale", false}, {"future", false}, {"unrelated window", false}, {"different version", false}, {"old sample", false},
		{"shadow", false}, {"model only", false}, {"no 429", false}, {"expired", false}, {"fallback", false}, {"error only", false},
		{"custom rule", false}, {"account quota error", true}, {"newer usage", false}, {"model quota error", false},
		{"expired error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := sub2ExhaustedFields(stamp, reset, "codex_5h_")
			extra := mapping(row["extra"])
			switch tc.name {
			case "week":
				row = sub2ExhaustedFields(stamp, reset, "codex_7d_")
			case "partial":
				extra["codex_5h_used_percent"] = json.Number("80")
			case "rounded":
				extra["codex_5h_used_percent"] = json.Number("99.999999999999999")
			case "zero":
				extra["codex_5h_used_percent"] = json.Number("0")
			case "missing":
				delete(extra, "codex_5h_used_percent")
			case "null":
				extra["codex_5h_used_percent"] = nil
			case "stale":
				row = sub2ExhaustedFields(now.Add(-10*time.Minute), reset, "codex_5h_")
			case "future":
				extra["codex_usage_field_versions"] = map[string]any{"codex_5h_used_percent": strconv.FormatInt(now.Add(time.Second).UnixNano(), 10), "codex_5h_reset_at": strconv.FormatInt(now.Add(time.Second).UnixNano(), 10)}
			case "unrelated window":
				extra["codex_5h_reset_at"] = now.Add(time.Minute).Format(time.RFC3339)
			case "different version":
				extra["codex_usage_field_versions"] = map[string]any{"codex_5h_used_percent": "1798074063000000000", "codex_5h_reset_at": "1798074063000000001"}
			case "old sample":
				extra["codex_usage_field_versions"] = map[string]any{"codex_5h_used_percent": strconv.FormatInt(stamp.Add(-time.Minute).UnixNano(), 10), "codex_5h_reset_at": strconv.FormatInt(stamp.Add(-time.Minute).UnixNano(), 10)}
			case "shadow":
				row["parent_account_id"] = json.Number("1")
			case "model only":
				row["quota_dimension"] = "spark"
			case "no 429":
				delete(row, "rate_limited_at")
			case "expired":
				row = sub2ExhaustedFields(stamp, now, "codex_5h_")
			case "fallback":
				delete(row, "extra")
			case "error only":
				row = map[string]any{"status": "error", "error_message": "Custom error code 429: usage_limit_reached"}
			case "custom rule", "account quota error", "newer usage", "model quota error", "expired error":
				rule := map[string]any{"status_code": 429, "triggered_at_unix": stamp.Unix(), "until_unix": reset.Unix(), "scope": "account", "error_message": `{"error":{"type":"usage_limit_reached"}}`}
				if tc.name == "custom rule" {
					rule["error_message"] = `{"error":{"type":"rate_limit_exceeded"}}`
				}
				if tc.name == "model quota error" {
					rule["scope"] = "model"
				}
				if tc.name == "expired error" {
					rule["error_message"] = `{"error":{"type":"usage_limit_reached","resets_at":1}}`
				}
				data, _ := json.Marshal(rule)
				row = map[string]any{"temp_unschedulable_until": reset.Format(time.RFC3339Nano), "temp_unschedulable_reason": string(data)}
				if tc.name == "newer usage" {
					row["extra"] = map[string]any{"codex_usage_updated_at": now.Format(time.RFC3339), "codex_5h_used_percent": json.Number("0"), "codex_5h_reset_at": reset.Format(time.RFC3339)}
				}
			}
			r := Record{InScope: true, RemoteID: "1", Source: scopedAccountSource, ObservedAt: now, Account: &AccountSettings{}}
			readSub2QuotaSnapshot(&r, row, true, now)
			readSub2CleanupEvidence(&r, row, now)
			if Sub2CleanupEligible(r, now) != tc.want || !tc.want && r.CleanupProof != "" {
				t.Fatalf("cleanup eligibility mismatch: status %d, proof %t", r.UpstreamStatus, r.CleanupProof != "")
			}
			if tc.want && Sub2CleanupEligible(r, stamp.Truncate(time.Second).Add(ObservationTTL)) {
				t.Fatal("expired quota proof authorized deletion")
			}
		})
	}
}

func TestSub2Quota429PreflightRequiresSameExhaustion(t *testing.T) {
	for _, change := range []string{"healed", "new window", "new owner", "new version", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			now := time.Now().UTC()
			reads, sends := 0, 0
			a := subFixture(t, func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodDelete {
					sends++
					sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 2, "status": "active"}})
					return
				}
				reads++
				row := subRow(2)
				fields := sub2ExhaustedFields(now.Add(-time.Minute), now.Add(time.Hour), "codex_5h_")
				row["credentials"] = map[string]any{"chatgpt_user_id": "one", "chatgpt_account_id": "workspace"}
				if reads > 1 {
					switch change {
					case "healed":
						mapping(fields["extra"])["codex_5h_used_percent"] = 0
					case "new window":
						fields = sub2ExhaustedFields(now.Add(-time.Minute), now.Add(time.Hour), "codex_7d_")
					case "new owner":
						mapping(row["credentials"])["chatgpt_user_id"] = "two"
					case "new version":
						mapping(fields["extra"])["codex_usage_field_versions"] = map[string]any{"codex_5h_used_percent": strconv.FormatInt(now.UnixNano(), 10), "codex_5h_reset_at": strconv.FormatInt(now.UnixNano(), 10)}
					}
				}
				for k, v := range fields {
					row[k] = v
				}
				subPage(t, w, req, []map[string]any{row})
			}, 1)
			obs, err := a.Observe(t.Context())
			if err != nil || len(obs.Records) != 1 {
				t.Fatal(err)
			}
			err = a.Delete(t.Context(), obs.Records[0])
			if change == "unchanged" {
				if err != nil || sends != 1 || reads != 2 {
					t.Fatal("valid cleanup", err, sends, reads)
				}
			} else if !errors.Is(err, ErrUnsent) || sends != 0 || reads != 2 {
				t.Fatal("changed evidence allowed deletion", err, sends, reads)
			}
		})
	}
}

func TestSub2Quota429MergedOrConflictingEvidence(t *testing.T) {
	now := time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)
	sample := now.Add(-time.Second)
	limited := sample.Add(time.Millisecond * 300)
	const prefix = "codex_5h_"
	version := json.Number(strconv.FormatInt(sample.UnixNano(), 10))
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"merged fallback", false}, {"configured fallback", false}, {"wrong window", false}, {"legacy field versions", false}, {"partial versions", false},
		{"explicit versions", true}, {"native full window", true}, {"ordinary error reset", false}, {"mismatched reset seconds", false},
		{"impossible window", false}, {"conflicting owner", false}, {"wrong source duration", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delay := 3 * time.Hour
			switch tc.name {
			case "merged fallback":
				delay = 5 * time.Second
			case "configured fallback":
				delay = 2 * time.Hour
			case "impossible window":
				delay = 7 * 24 * time.Hour
			case "explicit versions", "legacy field versions", "partial versions":
				delay = time.Hour
			}
			fields := sub2ExhaustedFields(limited, limited.Add(delay), prefix)
			extra := mapping(fields["extra"])
			delete(extra, "codex_usage_field_versions")
			extra[prefix+"window_minutes"] = json.Number("300")
			extra[prefix+"reset_after_seconds"] = json.Number(strconv.Itoa(int(delay.Seconds())))
			switch tc.name {
			case "ordinary error reset":
				fields["rate_limit_reset_at"] = limited.Add(delay).Format(time.RFC3339)
			case "wrong window":
				extra[prefix+"window_minutes"] = json.Number("1")
			case "wrong source duration":
				extra[prefix+"window_minutes"] = json.Number("10080")
			case "mismatched reset seconds":
				extra[prefix+"reset_after_seconds"] = json.Number("5")
			case "conflicting owner":
				fields["credentials"] = map[string]any{"chatgpt_user_id": "one"}
				extra["chatgpt_user_id"] = "two"
			case "legacy field versions":
				extra["codex_usage_field_versions"] = map[string]any{"_legacy": version}
			case "partial versions":
				extra["codex_usage_field_versions"] = map[string]any{"_legacy": version, prefix + "reset_at": version}
			case "explicit versions":
				extra["codex_usage_field_versions"] = map[string]any{prefix + "used_percent": version, prefix + "reset_at": version}
			}
			r := Record{InScope: true, RemoteID: "1", Source: scopedAccountSource, ObservedAt: now, Account: &AccountSettings{}}
			readSub2QuotaSnapshot(&r, fields, true, now)
			readSub2CleanupEvidence(&r, fields, now)
			if r.UpstreamStatus != 429 || r.State != Limited || Sub2CleanupEligible(r, now) != tc.want {
				t.Fatal("wrong 429 eligibility", r.CleanupStatus)
			}
		})
	}
}
