package inventoryremote

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestSub2CleanupRechecksUnknownNotes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after any
	}{
		{"new note on previously unmarked row", nil, "private-note-a"},
		{"changed foreign note", "private-note-a", "private-note-b"},
		{"cleared foreign note", "private-note-a", nil},
		{"invalid note shape", nil, map[string]any{"unexpected": "private-note-a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, sends, guards atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					sends.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				row := cleanupErrorRow(401)
				row["notes"] = tc.before
				if reads.Add(1) > 1 {
					row["notes"] = tc.after
				}
				subPage(t, w, r, []map[string]any{row})
			}, 1)
			obs, err := a.Observe(t.Context())
			if err != nil || len(obs.Records) != 1 {
				t.Fatal("initial observation", err)
			}
			wire, err := json.Marshal(obs)
			fingerprint := obs.Records[0].Sub2SelectionDigest()
			if err != nil || strings.Contains(string(wire), "private-note") || fingerprint != "" && strings.Contains(string(wire), fingerprint) {
				t.Fatal("private notes entered public observations")
			}
			err = a.Delete(WithBeforeSend(t.Context(), func() error { guards.Add(1); return nil }), obs.Records[0])
			if !errors.Is(err, ErrNotOwned) || !errors.Is(err, ErrUnsent) || reads.Load() != 2 || guards.Load() != 0 || sends.Load() != 0 {
				t.Fatalf("changed note: %v, reads=%d guards=%d sends=%d", err, reads.Load(), guards.Load(), sends.Load())
			}
		})
	}
}

func TestSub2CleanupRechecksVisibleIdentity(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		section, key  string
		before, after any
		allow         bool
	}{
		{"workspace replaced", 401, "credentials", "chatgpt_account_id", "private-a", "private-b", false},
		{"member replaced", 402, "credentials", "chatgpt_user_id", "private-a", "private-b", false},
		{"workspace alias replaced", 403, "extra", "account_id", "private-a", "private-b", false},
		{"member now hidden", 401, "extra", "chatgpt_user_id", "private-a", nil, false},
		{"workspace now visible", 401, "extra", "chatgpt_account_id", nil, "private-a", false},
		{"unchanged workspace", 401, "credentials", "chatgpt_account_id", "private-a", "private-a", true},
		{"restricted list", 401, "credentials", "chatgpt_account_id", nil, nil, true},
		{"unrelated metadata", 401, "extra", "usage_updated_at", "private-a", "private-b", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, guards, writes atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				row := cleanupErrorRow(tc.status)
				value := tc.before
				if reads.Add(1) > 1 {
					value = tc.after
				}
				if value != nil {
					row[tc.section] = map[string]any{tc.key: value}
				}
				subPage(t, w, r, []map[string]any{row})
			}, 1)
			obs, err := a.Observe(t.Context())
			if err != nil || len(obs.Records) != 1 || !Sub2CleanupEligible(obs.Records[0], time.Now()) {
				t.Fatal("initial observation", err)
			}
			wire, err := json.Marshal(obs)
			digest := obs.Records[0].Sub2SelectionDigest()
			if err != nil || strings.Contains(string(wire), "private-a") || digest != "" && strings.Contains(string(wire), digest) {
				t.Fatal("selection evidence entered public observation")
			}
			// Even the positive controls stop at the pre-send decision.
			err = a.Delete(WithBeforeSend(t.Context(), func() error { guards.Add(1); return ErrUnsent }), obs.Records[0])
			var wantGuards int32
			if tc.allow {
				wantGuards = 1
			}
			if !errors.Is(err, ErrUnsent) || errors.Is(err, ErrNotOwned) == tc.allow || reads.Load() != 2 || guards.Load() != wantGuards || writes.Load() != 0 {
				t.Fatalf("preflight: %v, reads=%d guards=%d sends=%d", err, reads.Load(), guards.Load(), writes.Load())
			}
		})
	}
}

func TestSub2CleanupExpiresWhilePublishingIntent(t *testing.T) {
	for _, expired := range []string{"selected", "live"} {
		t.Run(expired, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now().UTC()
				row := Record{InScope: true, RemoteID: "2", Source: scopedAccountSource, ObservedAt: now, Account: &AccountSettings{}}
				fields := sub2ExhaustedFields(now.Add(-time.Second), now.Add(time.Minute), "codex_5h_")
				readSub2QuotaSnapshot(&row, fields, true, now)
				readSub2CleanupEvidence(&row, fields, now)
				selected, live := row, row
				deadline := now.Add(5 * time.Second)
				if expired == "selected" {
					selected.sub2CleanupUntil = &deadline
				} else {
					live.sub2CleanupUntil = &deadline
				}
				if !Sub2CleanupEligible(selected, now) || !Sub2CleanupEligible(live, now) {
					t.Fatal("evidence expired before the artificial storage delay")
				}
				commits := 0
				ctx := WithBeforeSend(t.Context(), func() error {
					commits++
					time.Sleep(time.Until(deadline)) // virtual time only
					return nil
				})
				err := CheckBeforeSend(withCleanupDeadline(ctx, &selected, &live))
				if commits != 1 || !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrNotOwned) {
					t.Fatal("expiry during persistence must prevent delivery", err, commits)
				}
			})
		})
	}
}

func TestSub2TemporaryCleanupExpiresAtProviderDeadline(t *testing.T) {
	now := time.Now().UTC()
	deadline := now.Add(5 * time.Second).Truncate(time.Second)
	for _, tc := range []struct {
		name   string
		fields map[string]any
	}{
		{"cooldown", map[string]any{
			"temp_unschedulable_until":  deadline.Format(time.RFC3339Nano),
			"temp_unschedulable_reason": "OAuth 401: synthetic",
		}},
		{"limit", sub2ExhaustedFields(now.Add(-time.Minute), deadline, "codex_5h_")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Record{InScope: true, RemoteID: "2", Source: scopedAccountSource, ObservedAt: now, Account: &AccountSettings{}}
			readSub2QuotaSnapshot(&r, tc.fields, true, now)
			readSub2CleanupEvidence(&r, tc.fields, now)
			if !Sub2CleanupEligible(r, deadline.Add(-time.Nanosecond)) || Sub2CleanupEligible(r, deadline) || Sub2CleanupEligible(r, deadline.Add(time.Nanosecond)) {
				t.Fatal("provider expiry must take precedence over observation TTL")
			}
			// Saved public data cannot substitute for a fresh timed preflight.
			var saved Record
			wire, err := json.Marshal(r)
			if err != nil || json.Unmarshal(wire, &saved) != nil || Sub2CleanupEligible(saved, now) {
				t.Fatal("missing private deadline allowed cleanup")
			}
		})
	}
}
