package inventoryremote

import (
	"testing"
	"time"
)

func TestAccountQuotaErrorRequiresUnambiguousScope(t *testing.T) {
	const usage, insufficient = "usage_limit_reached", "insufficient_quota"
	for _, tc := range []struct{ name, body, want string }{
		{"usage", `{"error":{"type":"usage_limit_reached","message":"fixture","plan_type":"plus","resets_at":4294967295,"resets_in_seconds":90}}`, usage},
		{"quota", `{"error":{"code":"insufficient_quota","type":"billing_error"}}`, insufficient},
		{"same code and type", `{"error":{"code":"insufficient_quota","type":"insufficient_quota","param":null}}`, insufficient},
		{"matching identity", `{"error":{"type":"usage_limit_reached","scope":"account","user_id":"member"},"account_id":"workspace","email":"ALICE@example.invalid"}`, usage},
		{"missing", `{}`, ""},
		{"null", `{"error":null}`, ""},
		{"plain string", `{"error":"insufficient_quota"}`, ""},
		{"diagnostic", `{"error":{"message":"usage_limit_reached"}}`, ""},
		{"generic", `{"error":{"code":"quota_exceeded"}}`, ""},
		{"throttle", `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`, ""},
		{"conflicting code", `{"error":{"type":"usage_limit_reached","code":"rate_limit_exceeded"}}`, ""},
		{"conflicting type", `{"error":{"type":"rate_limit_error","code":"insufficient_quota"}}`, ""},
		{"scope", `{"error":{"type":"usage_limit_reached","scope":"model"}}`, ""},
		{"model", `{"error":{"type":"usage_limit_reached","model":"fixture"}}`, ""},
		{"nested model", `{"error":{"code":"insufficient_quota","details":{"model":"fixture"}}}`, ""},
		{"model param", `{"error":{"code":"insufficient_quota","param":"model"}}`, ""},
		{"outer model", `{"model_id":"fixture","error":{"type":"usage_limit_reached"}}`, ""},
		{"outer scope", `{"scope":"model","error":{"type":"usage_limit_reached"}}`, ""},
		{"rate limit detail", `{"rate_limit":{"allowed":true},"error":{"type":"usage_limit_reached"}}`, ""},
		{"identity", `{"user_id":"other","error":{"type":"usage_limit_reached"}}`, ""},
		{"workspace", `{"error":{"account_id":"other","type":"usage_limit_reached"}}`, ""},
		{"wrong email", `{"email":"bob@example.invalid","error":{"type":"usage_limit_reached"}}`, ""},
		{"duplicate", `{"error":{"type":"rate_limit_error","type":"usage_limit_reached"}}`, ""},
		{"case aliases", `{"error":{"Type":"rate_limit_error","type":"usage_limit_reached"}}`, ""},
		{"truncated", `{"error":{"type":"usage_limit_reached"}`, ""},
		{"trailing", `{"error":{"type":"usage_limit_reached"}} {}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := accountQuotaError([]byte(tc.body), "alice@example.invalid", "member", "workspace", time.Unix(1_750_000_000, 0).UTC())
			if got != tc.want {
				t.Fatalf("got quota classification %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAccountQuotaErrorResetBoundaries(t *testing.T) {
	stamp := time.Unix(1_750_000_000, 0).UTC()
	for _, tc := range []struct {
		name, reset string
		seconds     int
	}{
		{"omitted", "", 0},
		{"next second", `,"resets_at":1750000001`, 1},
		{"relative", `,"resets_in_seconds":90`, 90},
		{"absolute first", `,"resets_at":1750000002,"resets_in_seconds":90`, 2},
		{"relative first", `,"resets_at":4294967295,"resets_in_seconds":90`, 90},
		{"equal", `,"resets_at":1750000000`, -1},
		{"past", `,"resets_at":1749999999`, -1},
		{"relative zero", `,"resets_in_seconds":0`, -1},
		{"relative negative", `,"resets_in_seconds":-1`, -1},
		{"relative null", `,"resets_in_seconds":null`, -1},
		{"relative string", `,"resets_in_seconds":"1"`, -1},
		{"fractional", `,"resets_in_seconds":1.5`, -1},
		{"relative beyond one year", `,"resets_in_seconds":31536001`, -1},
		{"relative overflow", `,"resets_in_seconds":9223372036854775807`, -1},
		{"absolute beyond RFC3339", `,"resets_at":253402300800`, -1},
		{"absolute invalid despite relative", `,"resets_at":null,"resets_in_seconds":90`, -1},
		{"relative invalid despite absolute", `,"resets_at":1750000001,"resets_in_seconds":0`, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"error":{"type":"usage_limit_reached"` + tc.reset + `}}`
			code, until := accountQuotaError([]byte(body), "alice@example.invalid", "member", "workspace", stamp)
			wantCode, wantUntil := "usage_limit_reached", time.Time{}
			if tc.seconds < 0 {
				wantCode = ""
			} else if tc.seconds > 0 {
				wantUntil = stamp.Add(time.Duration(tc.seconds) * time.Second)
			}
			if code != wantCode || !until.Equal(wantUntil) {
				t.Fatalf("got (%q, %s), want (%q, %s)", code, until, wantCode, wantUntil)
			}
		})
	}
}

func TestAccountQuotaErrorPercentExhausted(t *testing.T) {
	for _, tc := range []struct {
		percent string
		want    bool
	}{
		{"0", false}, {"99.999", false}, {"99.99999999999999999", false}, {"100", true},
		{"100.0", true}, {"1e2", true}, {"100.0000000000000001", false}, {"101", false},
		{"1e1000000", false}, {"null", false}, {`"100"`, false}, {"{}", false},
	} {
		t.Run(tc.percent, func(t *testing.T) {
			body, err := object([]byte(`{"percent":` + tc.percent + `}`))
			if err != nil || quotaPercentExhausted(body["percent"]) != tc.want {
				t.Fatalf("invalid exact quota result, want %t", tc.want)
			}
		})
	}
}
