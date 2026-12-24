package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"tosub2-go-port/internal/store"
)

func TestManualExpirySelectionSerializesEditorsAndIgnoresSubscriptionMetadata(t *testing.T) {
	m, st, vault := trashManager(t)
	job, err := m.Submit(Spec{ID: "expiry", Email: "expiry@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	selected := ManualExpirySelection{ID: job.ID, Email: job.Email, CreatedAt: job.CreatedAt}
	var writes int
	m.metadataWriter = func(ctx context.Context, name string, data any) error {
		writes++
		return st.WriteJSON(ctx, name, data)
	}
	type result struct {
		job *Job
		err error
	}
	start := make(chan struct{})
	done := make(chan result, 2)
	for _, year := range []int{2030, 2031} {
		go func() {
			expires := time.Date(year, 2, 3, 4, 5, 6, 7, time.UTC)
			<-start
			updated, err := m.SetManualExpiryChecked(t.Context(), job.ID, &expires, &selected)
			done <- result{updated, err}
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || first.job == nil || !errors.Is(second.err, ErrManualExpiryChanged) || second.job != nil || writes != 1 {
		t.Fatal("two editors with one selection did not produce exactly one write", writes)
	}
	selected.ManualExpiresAt = first.job.ManualExpiresAt
	if selected.ManualExpiresAt != "2030-02-03T04:05:06.000000007Z" && selected.ManualExpiresAt != "2031-02-03T04:05:06.000000007Z" {
		t.Fatal("manual deadline lost its original timestamp precision")
	}
	restarted := NewManager(t.Context(), 1, st, nil)
	restarted.SetCredentialStore(vault)
	if err := restarted.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	current, ok := restarted.Get(job.ID)
	if !ok || current.ManualExpiresAt != selected.ManualExpiresAt {
		t.Fatal("restart lost the winning deadline")
	}
	// The subscription may have been refreshed after the user opened the
	// editor. Clearing the override should reveal that new provider value.
	const provider = "2032-04-01T00:00:00Z"
	m.mu.Lock()
	live := m.jobs[job.ID]
	live.PlanType, live.SubscriptionExpiresAt = "plus", provider
	live.UpdatedAt = live.UpdatedAt.Add(time.Second)
	m.mu.Unlock()
	cleared, err := m.SetManualExpiryChecked(t.Context(), job.ID, nil, &selected)
	if err != nil || cleared == nil || cleared.ManualExpiresAt != "" || cleared.PlanType != "plus" ||
		cleared.SubscriptionExpiresAt != provider || cleared.Attempts != 0 || writes != 2 {
		t.Fatal("unrelated subscription update blocked or was lost during the clear", err)
	}
	if _, err := m.SetManualExpiryChecked(t.Context(), job.ID, nil, &selected); !errors.Is(err, ErrManualExpiryChanged) || writes != 2 {
		t.Fatal("stale same-value retry bypassed the original override check")
	}
}

func TestManualExpirySelectionPersistenceAndExplicitReadback(t *testing.T) {
	for _, stage := range []string{"before", "after"} {
		t.Run(stage, func(t *testing.T) {
			m, st, vault := trashManager(t)
			job, err := m.Submit(Spec{ID: "expiry-write", Email: "write@example.test", ImportOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			before := ManualExpirySelection{ID: job.ID, Email: job.Email, CreatedAt: job.CreatedAt}
			expires := time.Date(2033, 1, 1, 0, 0, 0, 0, time.UTC)
			writes := 0
			m.metadataWriter = func(ctx context.Context, name string, data any) error {
				writes++
				if writes == 1 && stage == "before" {
					return errors.New("synthetic store failure")
				}
				if err := st.WriteJSON(ctx, name, data); err != nil {
					return err
				}
				if writes == 1 {
					return store.ErrDurabilityUncertain
				}
				return nil
			}
			wantErr, visible := ErrAdmissionPersistence, ""
			if stage == "after" {
				wantErr, visible = ErrAdmissionUncertain, "2033-01-01T00:00:00Z"
			}
			if updated, err := m.SetManualExpiryChecked(t.Context(), job.ID, &expires, &before); updated != nil || !errors.Is(err, wantErr) || writes != 1 {
				t.Fatal("failed write was acknowledged or misclassified", err)
			}
			readback, ok := m.Get(job.ID)
			if !ok || readback.ManualExpiresAt != visible {
				t.Fatal("readback disagreed with replacement state")
			}
			restarted := NewManager(t.Context(), 1, st, nil)
			restarted.SetCredentialStore(vault)
			if err := restarted.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			if current, ok := restarted.Get(job.ID); !ok || current.ManualExpiresAt != visible {
				t.Fatal("restart disagreed with replacement state")
			}
			if stage == "after" {
				if _, err := m.SetManualExpiryChecked(t.Context(), job.ID, &expires, &before); !errors.Is(err, ErrManualExpiryChanged) || writes != 1 {
					t.Fatal("stale retry wrote over unconfirmed metadata")
				}
			}
			verified := before
			verified.ManualExpiresAt = readback.ManualExpiresAt
			if _, err := m.SetManualExpiryChecked(t.Context(), job.ID, &expires, &verified); err != nil || writes != 2 || m.lastPersistError != nil {
				t.Fatal("explicitly confirmed retry did not flush the unresolved write", err)
			}
			verified.ManualExpiresAt = "2033-01-01T00:00:00Z"
			if _, err := m.SetManualExpiryChecked(t.Context(), job.ID, &expires, &verified); err != nil || writes != 2 {
				t.Fatal("confirmed same-value edit unnecessarily published another write", err)
			}
		})
	}
}
