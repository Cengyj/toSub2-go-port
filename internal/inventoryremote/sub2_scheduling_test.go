package inventoryremote

import (
	"encoding/json"
	"testing"
	"time"
)

// A persisted scheduling cutoff ages capacity, but never restores the live
// adapter's independent authority to perform cleanup.
func TestSub2SchedulingDeadlineProjection(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	end := now.Add(time.Second)
	future := end.Format(time.RFC3339Nano)
	for _, tc := range []struct {
		name      string
		fields    map[string]any
		temporary bool
	}{
		{"cooldown", map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": "OAuth 401: synthetic"}, true},
		{"rate limit", map[string]any{"rate_limited_at": now.Format(time.RFC3339Nano), "rate_limit_reset_at": future}, true},
		{"untimed", map[string]any{"status": "error", "error_message": "Token revoked (401): synthetic"}, false},
		{"unrelated", map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": "unrelated"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := Record{InScope: true, RemoteID: "1", Source: scopedAccountSource, ObservedAt: now, Account: &AccountSettings{Status: "active"}}
			readSub2CleanupEvidence(&row, tc.fields, now)
			data, err := json.Marshal(row)
			var saved Record
			if err != nil || json.Unmarshal(data, &saved) != nil {
				t.Fatal("invalid observation")
			}
			if (saved.SchedulingBlockUntil != nil) != tc.temporary || tc.temporary && !saved.SchedulingBlockUntil.Equal(end) {
				t.Errorf("unexpected scheduling cutoff %v", saved.SchedulingBlockUntil)
			}
			if tc.temporary && (saved.sub2CleanupUntil != nil || Sub2CleanupEligible(saved, now)) {
				t.Fatal("public cutoff authorized cleanup")
			}
			if tc.temporary && row.SchedulingBlockUntil == row.sub2CleanupUntil {
				t.Fatal("public cutoff aliases private cleanup guard")
			}
		})
	}
}
