package jobs

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// An ordinary update must still retire a persisted display exception even if
// an older writer changed updated_at without clearing the optional metadata.
func TestDisplayMetadataRequiresTheExactSavedEdit(t *testing.T) {
	initial := time.Date(2026, 9, 3, 2, 1, 0, 900, time.UTC)
	job := &Job{ID: "edited", Email: "edited@synthetic.invalid", Status: StatusImported, UpdatedAt: initial}
	job.markDisplayUpdate()
	record := jobMetadata(job)
	for _, changed := range []bool{false, true} {
		want := initial
		if changed {
			want = job.UpdatedAt.Add(time.Nanosecond)
			record["updated_at"] = want
		}
		encoded, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		current, ok := decodeJobRecord(encoded, "", true)
		if !ok || !current.queryUpdatedAt().Equal(want) {
			t.Errorf("changed=%v: stale or lost observation version", changed)
		}
	}
}

// The UI needs a newer row for each edit. An observation and its lease
// depend on the authorization, not on an independent local reminder.
func TestSubscriptionAndManualExpiryShareOnlyTheCurrentAccount(t *testing.T) {
	for _, order := range []string{"expiry-first", "subscription-first", "clear-first"} {
		t.Run(order, func(t *testing.T) {
			m, st, job, digest := subscriptionManagerFixture(t)
			initial := m.QueryAccounts()[0].UpdatedAt
			lease := accountQueryLease(t, m, t.Context(), job.ID)
			manual := time.Date(2032, 7, 2, 1, 30, 0, 0, time.UTC)
			subscription := "2031-11-09T10:11:12Z"
			edit := func() {
				var next = &manual
				if order == "clear-first" {
					next = nil
				}
				edited, err := m.SetManualExpiryChecked(t.Context(), job.ID, next,
					&ManualExpirySelection{ID: job.ID, Email: job.Email, CreatedAt: job.CreatedAt, ManualExpiresAt: job.ManualExpiresAt})
				if err != nil || !edited.UpdatedAt.After(job.UpdatedAt) {
					t.Fatalf("display did not advance after an independent edit: %v", err)
				}
			}
			if order != "subscription-first" {
				edit()
				if !lease.Valid() {
					t.Fatal("local reminder invalidated an in-flight subscription observation")
				}
			}
			observation := subscriptionObservationFixture()
			observation.ExpiresAt = &subscription
			if _, err := lease.CommitSubscription(t.Context(), observation, digest); err != nil {
				t.Fatal(err)
			}
			if _, err := lease.CommitSubscription(t.Context(), observation, digest); !errors.Is(err, ErrAccountQuerySuperseded) {
				t.Fatal("one query committed twice")
			}
			lease.Release()
			if order == "subscription-first" {
				edit()
			}
			want, source := manual.Format(time.RFC3339), "manual"
			if order == "clear-first" {
				want, source = subscription, "subscription"
			}
			check := func(m *Manager) {
				t.Helper()
				current, ok := m.Get(job.ID)
				if !ok || current.PlanType != "pro" || current.SubscriptionExpiresAt != subscription {
					t.Fatal("lost the original observation")
				}
				if value, origin := EffectiveExpiry(current); value != want || origin != source {
					t.Fatalf("wrong local reminder precedence: %s, %s", value, origin)
				}
				if !m.QueryAccounts()[0].UpdatedAt.Equal(initial) {
					t.Error("display edits changed the authorization version")
				}
			}
			check(m)
			restored := NewManager(t.Context(), 1, st, nil)
			defer restored.cancel()
			if err := restored.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			check(restored)
			newLease := accountQueryLease(t, restored, t.Context(), job.ID)
			restored.mu.Lock()
			restored.jobs[job.ID].UpdatedAt = restored.jobs[job.ID].UpdatedAt.Add(time.Second)
			restored.mu.Unlock()
			if newLease.Valid() || restored.QueryAccounts()[0].UpdatedAt.Equal(initial) {
				t.Fatal("a later non-display mutation was treated as the original authorization")
			}
		})
	}
}
