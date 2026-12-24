package inventoryremote

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCPAUpstreamCleanupWindowEvidence(t *testing.T) {
	stamp := time.Unix(1_750_000_000, 0).UTC()
	type fields = map[string]any
	for _, tc := range []struct {
		name        string
		change      func(fields, fields, fields, fields)
		wantSeconds int
	}{
		{"primary", nil, 60},
		{"secondary", func(_, _, p, w fields) { p["used_percent"], w["used_percent"] = 20, 100 }, 120},
		{"both", func(_, _, _, w fields) { w["used_percent"] = 100 }, 60},
		{"earlier relative", func(_, _, p, _ fields) { p["reset_after_seconds"] = 40 }, 40},
		{"reset equality", func(_, _, p, _ fields) { p["reset_at"] = stamp.Unix() }, 0},
		{"null relative", func(_, _, p, _ fields) { p["reset_after_seconds"] = nil }, 0},
		{"zero relative", func(_, _, p, _ fields) { p["reset_after_seconds"] = 0 }, 0},
		{"duplicate duration", func(_, _, _, w fields) { w["limit_window_seconds"] = 18000 }, 0},
		{"unknown duration", func(_, _, p, _ fields) { p["limit_window_seconds"] = 60 }, 0},
		{"rounded to zero", func(_, _, p, _ fields) { p["used_percent"] = 99.999 }, 0},
		{"zero", func(_, _, p, _ fields) { p["used_percent"] = 0 }, 0},
		{"null", func(_, _, p, _ fields) { p["used_percent"] = nil }, 0},
		{"missing measurement", func(_, _, p, _ fields) { delete(p, "used_percent") }, 0},
		{"missing windows", func(_, rate, _, _ fields) { delete(rate, "primary_window"); delete(rate, "secondary_window") }, 0},
		{"available", func(_, rate, _, _ fields) { rate["allowed"] = true }, 0},
		{"null allowed", func(_, rate, _, _ fields) { rate["allowed"] = nil }, 0},
		{"missing allowed", func(_, rate, _, _ fields) { delete(rate, "allowed") }, 0},
		{"limit not reached", func(_, rate, _, _ fields) { rate["limit_reached"] = false }, 0},
		{"null limit reached", func(_, rate, _, _ fields) { rate["limit_reached"] = nil }, 0},
		{"missing limit reached", func(_, rate, _, _ fields) { delete(rate, "limit_reached") }, 0},
		{"missing member", func(body, _, _, _ fields) { delete(body, "user_id") }, 0},
		{"missing workspace", func(body, _, _, _ fields) { delete(body, "account_id") }, 0},
		{"another member", func(body, _, _, _ fields) { body["user_id"] = "other" }, 0},
		{"another workspace", func(body, _, _, _ fields) { body["account_id"] = "other" }, 0},
		{"another email", func(body, _, _, _ fields) { body["email"] = "other@example.invalid" }, 0},
		{"model scope", func(body, _, _, _ fields) { body["scope"] = "model" }, 0},
		{"model rate", func(_, rate, _, _ fields) { rate["model"] = "fixture" }, 0},
		{"model window", func(_, _, p, _ fields) { p["model_id"] = "fixture" }, 0},
		{"mixed error", func(body, _, _, _ fields) { body["error"] = fields{"code": "rate_limit_exceeded"} }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := whamBody(1)
			rate := mapping(body["rate_limit"])
			p, w := mapping(rate["primary_window"]), mapping(rate["secondary_window"])
			rate["allowed"], rate["limit_reached"] = false, true
			p["used_percent"], p["reset_at"], w["reset_after_seconds"] = 100, stamp.Unix()+60, 120
			if tc.change != nil {
				tc.change(body, rate, p, w)
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			r := Record{UserID: "fixture-user-1", AccountID: "shared-fixture", Email: "member1@example.test", ObservedAt: stamp,
				InScope: true, State: Limited, Reason: "upstream_429", UpstreamStatus: 429}
			file := fields{"id": "fixture", "modtime": stamp.Add(-time.Hour).Format(time.RFC3339)}
			cpaQuotaCleanupProof(&r, raw, file, "index", stamp)
			if tc.wantSeconds == 0 {
				if r.CleanupProof != "" || r.CleanupStatus != "" || r.cpaQuotaUntil != nil || r.Reason != "upstream_429" {
					t.Fatal("inconclusive window authorized cleanup")
				}
				return
			}
			until := stamp.Add(time.Duration(tc.wantSeconds) * time.Second)
			if !CPACleanupEligible(r, true, until.Add(-time.Nanosecond)) || CPACleanupEligible(r, true, until) {
				t.Fatal("cleanup proof did not expire at the earliest exhausted window reset")
			}
		})
	}
}
