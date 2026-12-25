package jobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func blockAutomaticChildGuardRelease(t *testing.T, m *Manager) (<-chan struct{}, func()) {
	t.Helper()
	entered, proceed := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	var once sync.Once
	finish := func() { once.Do(func() { close(proceed) }) }
	t.Cleanup(finish)
	m.SetAutomaticChildGuard(func(context.Context, AutomationRef) (func(), error) {
		if calls.Add(1) == 1 {
			return func() {}, nil // The first lease admits the child.
		}
		return func() { close(entered); <-proceed }, nil
	})
	return entered, finish
}

func receiveAutomaticSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatal("automatic child did not reach the expected boundary")
	}
}

func TestAutomaticChildFinalizingRetainsOwnershipUntilGuardReleased(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	cleanup, finish := blockAutomaticChildGuardRelease(t, m)
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { return nil })
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.Start()
	receiveAutomaticSignal(t, cleanup)
	state, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || state.Status != "finalizing" || state.ExecutionDone || state.Settled || m.ActivitySnapshot().Running != 1 {
		t.Fatal("unfinished guard cleanup was declared settled", state, err)
	}
	if _, err := m.QueueOperation(job.ID, "relogin", nil); err == nil {
		t.Fatal("a second operation reused the account during cleanup")
	}
	if inactive, err := m.AutomaticChildInactive(t.Context(), request.Ref); inactive || err != nil {
		t.Fatal("inactive proof ignored cleanup ownership", inactive, err)
	}
	other, err := m.Submit(Spec{Email: "guard-unrelated@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, m, other.ID, StatusSucceeded)
	finish()
	state = waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
	if state.Status != "succeeded" {
		t.Fatal(state)
	}
}

func TestAutomaticChildCredentialEditArchivesBeforeManualRestart(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	cleanup, finish := blockAutomaticChildGuardRelease(t, m)
	entered := make(chan context.Context, 1)
	second := make(chan *Job, 1)
	var calls atomic.Int32
	m.SetRunner(func(ctx context.Context, current *Job, _ func(JobEvent)) error {
		if calls.Add(1) == 1 {
			entered <- ctx
			<-ctx.Done()
			return ctx.Err()
		}
		second <- cloneJob(current)
		return nil
	})
	admitted, err := m.QueueAutomaticChild(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	m.Start()
	receiveAttemptContext(t, entered)
	if _, created, err := m.SubmitUniqueEmail(Spec{Email: job.Email, Input: map[string]any{"password": "replacement-private-password"}}); err != nil || created {
		t.Fatal("credential edit was not retained", created, err)
	}
	receiveAutomaticSignal(t, cleanup)
	state, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || state.Status != "finalizing" || state.ExecutionDone || state.OperationAt != admitted.OperationAt || state.OAuthResultID != admitted.OAuthResultID || calls.Load() != 1 {
		t.Fatal("replacement started before old child finished cleanup", state, err)
	}
	finish()
	state = waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
	if state.Status != "superseded" || state.OperationAt != admitted.OperationAt || state.OAuthResultID != admitted.OAuthResultID {
		t.Fatal("old child was rebound to new login", state)
	}
	select {
	case next := <-second:
		if next.Automation != (AutomationRef{}) || next.AutomationResultSaved || next.LastOperationAt == admitted.OperationAt || next.OAuthResultID == admitted.OAuthResultID {
			t.Fatal("replacement inherited automatic provenance", next.ID, next.Automation)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("explicit credential edit did not start the replacement login")
	}
}

func TestAutomaticChildCancelDuringCleanupPreventsRequestedRestart(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	cleanup, finish := blockAutomaticChildGuardRelease(t, m)
	entered := make(chan context.Context, 1)
	var calls atomic.Int32
	m.SetRunner(func(ctx context.Context, _ *Job, _ func(JobEvent)) error {
		calls.Add(1)
		entered <- ctx
		<-ctx.Done()
		return ctx.Err()
	})
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.Start()
	receiveAttemptContext(t, entered)
	if _, _, err := m.SubmitUniqueEmail(Spec{Email: job.Email, Input: map[string]any{"password": "replacement-private-password"}}); err != nil {
		t.Fatal(err)
	}
	receiveAutomaticSignal(t, cleanup)
	if _, err := m.Update(job.ID, map[string]any{"password": "too-late-private-password"}); !errors.Is(err, ErrAccountQueryBusy) {
		t.Fatal("finalizing attempt accepted an edit it can no longer save", err)
	}
	if canceled, err := m.CancelWithError(job.ID); !canceled || err != nil {
		t.Fatal("cleanup cancellation was rejected", canceled, err)
	}
	finish()
	waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
	if activity := m.ActivitySnapshot(); activity.Running != 0 || activity.Queued != 0 || calls.Load() != 1 {
		t.Fatal("canceled replacement was still dispatched", activity, calls.Load())
	}
}

func TestAutomaticChildCredentialEditCannotReplaceUnknownUpload(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	useCPARepairRequest(m, &request)
	entered := make(chan context.Context, 1)
	var calls atomic.Int32
	m.SetRunner(func(ctx context.Context, current *Job, _ func(JobEvent)) error {
		calls.Add(1)
		m.UpdateResult(current.ID, true, "saved synthetic authorization")
		if err := m.StartReloginUpload(ctx, current.ID); err != nil {
			return err
		}
		entered <- ctx
		<-ctx.Done()
		if err := m.FinishReloginUpload(current.ID, ctx.Err(), true); err != nil {
			return err
		}
		return ctx.Err()
	})
	admitted, err := m.QueueAutomaticChild(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	m.Start()
	receiveAttemptContext(t, entered)
	if _, _, err := m.SubmitUniqueEmail(Spec{Email: job.Email, Input: map[string]any{"password": "replacement-private-password"}}); err != nil {
		t.Fatal(err)
	}
	state := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
	if state.Settled || !state.NeedsReview || state.UploadStatus != "unknown" || m.ActivitySnapshot().Queued != 0 || calls.Load() != 1 {
		t.Fatal("credential edit replayed login over unknown delivery", state, calls.Load())
	}
	current, ok := m.Get(job.ID)
	if !ok || current.Automation != request.Ref || current.OAuthResultID != admitted.OAuthResultID {
		t.Fatal("credential edit lost the original recovery binding")
	}
}

func TestAutomaticChildQueuedLegacyDeletionRetainsCanceledReceipt(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if count, err := m.DeleteAccounts(t.Context(), []string{job.ID}); err != nil || count != 1 {
		t.Fatal("queued child deletion failed", count, err)
	}
	state, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || !state.Settled || !state.ExecutionDone || !state.PersistenceConfirmed || state.Status != "canceled" {
		t.Fatal("deletion lost the child's independent cancellation receipt", state, err)
	}
	if _, exists := m.Get(job.ID); exists || m.ActivitySnapshot().Queued != 0 {
		t.Fatal("deleted account remained runnable")
	}
}

func TestAutomaticChildDeferredPreparationClearsInheritedWorkflow(t *testing.T) {
	for _, previousStatus := range []string{StatusImported, StatusSucceeded} {
		t.Run(previousStatus, func(t *testing.T) {
			m, _, job, request := automaticChildFixture(t)
			m.mu.Lock()
			current := m.jobs[job.ID]
			current.Status = previousStatus
			current.LastOperationType, current.AutoRepairBackend = "automatic_relogin", "old-backend"
			current.Input["uploadAfterRelogin"], current.Input["uploadAfterTotp"], current.Input["resetTotp"] = true, true, true
			current.Input["reloginAfterTotp"], current.Input["logoutAllDevicesAfterTotp"] = true, true
			current.Input["uploadTarget"] = UploadTargetCPA
			current.Input["cpaConfig"] = map[string]any{"adminApiKey": "old-private-key"}
			current.Input["sub2apiConfig"] = map[string]any{"adminApiKey": "another-old-private-key"}
			current.UploadAfterRelogin, current.UploadAfterTOTP, current.ReloginAfterTOTP, current.ResetTOTP = true, true, true, true
			m.mu.Unlock()
			observed := make(chan *Job, 1)
			m.SetRunner(func(_ context.Context, current *Job, _ func(JobEvent)) error { observed <- current; return nil })
			if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			m.Start()
			select {
			case current := <-observed:
				if current.Operation != "relogin" || current.UploadAfterRelogin || current.UploadAfterTOTP || current.ReloginAfterTOTP || current.ResetTOTP || current.AutoRepairBackend != "" || current.UploadTarget != "" {
					t.Fatal("preparation inherited a former upload workflow")
				}
				for _, key := range []string{"cpaConfig", "sub2apiConfig", "uploadTarget"} {
					if current.Input[key] != nil {
						t.Fatal("preparation retained old integration material", key)
					}
				}
				for _, key := range []string{"uploadAfterRelogin", "uploadAfterTotp", "reloginAfterTotp", "logoutAllDevicesAfterTotp", "resetTotp"} {
					if enabled, _ := current.Input[key].(bool); enabled {
						t.Fatal("preparation retained old workflow input", key)
					}
				}
			case <-time.After(3 * time.Second):
				t.Fatal("preparation did not run")
			}
			waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
		})
	}
}

func TestAutomaticChildInactiveProofPreservesMissingAndUnknownEvidence(t *testing.T) {
	for _, receipt := range []string{"missing", "unknown"} {
		t.Run(receipt, func(t *testing.T) {
			m, _, job, request := automaticChildFixture(t)
			path := m.automaticChildPath(request.Ref.ChildID)
			if receipt == "unknown" {
				m.mu.Lock()
				err := m.writeAutomaticChildLocked(t.Context(), automaticChildRecord{Schema: 1, DeferUpload: true, AutomaticChildState: AutomaticChildState{
					Ref: request.Ref, JobID: job.ID, Status: "admission_unknown", NeedsReview: true,
				}})
				m.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(path)
			if inactive, err := m.AutomaticChildInactive(t.Context(), request.Ref); err != nil || !inactive {
				t.Fatal("durable no-live proof unavailable", inactive, err)
			}
			after, err := os.ReadFile(path)
			if !bytes.Equal(before, after) || receipt == "missing" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("inactive proof fabricated or changed an admission receipt", err)
			}
			entered, proceed := make(chan struct{}), make(chan struct{})
			var once sync.Once
			finish := func() { once.Do(func() { close(proceed) }) }
			t.Cleanup(finish)
			m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { close(entered); <-proceed; return nil })
			if _, err := m.Submit(Spec{Email: "inactive-unrelated@example.test"}); err != nil {
				t.Fatal(err)
			}
			m.Start()
			receiveAutomaticSignal(t, entered)
			if inactive, err := m.AutomaticChildInactive(t.Context(), request.Ref); err != nil || !inactive {
				t.Fatal("unrelated manual work blocked explicit parent resolution", inactive, err)
			}
			finish()
		})
	}
}

func TestAutomaticChildInactiveRejectsQueuedAndCorruptEvidence(t *testing.T) {
	for _, scenario := range []string{"queued", "missing-queued", "stale-manager", "receipt-corrupt", "metadata-corrupt", "query"} {
		t.Run(scenario, func(t *testing.T) {
			m, disk, job, request := automaticChildFixture(t)
			if scenario == "query" {
				m.mu.Lock()
				err := m.writeAutomaticChildLocked(t.Context(), automaticChildRecord{Schema: 1, DeferUpload: true, AutomaticChildState: AutomaticChildState{
					Ref: request.Ref, JobID: job.ID, Status: "admission_unknown", NeedsReview: true,
				}})
				m.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				accountQueryLease(t, m, t.Context(), job.ID)
			} else if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "stale-manager":
				m.mu.Lock()
				previous, pending := m.jobs, m.pending
				m.jobs, m.pending = make(map[string]*Job), nil
				m.mu.Unlock()
				t.Cleanup(func() { m.mu.Lock(); m.jobs, m.pending = previous, pending; m.mu.Unlock() })
			case "missing-queued":
				if err := os.Remove(m.automaticChildPath(request.Ref.ChildID)); err != nil {
					t.Fatal(err)
				}
			case "receipt-corrupt":
				if err := privatefile.Write(t.Context(), m.automaticChildPath(request.Ref.ChildID), []byte(`{"schema":1}`)); err != nil {
					t.Fatal(err)
				}
			case "metadata-corrupt":
				if err := disk.WriteBytes(t.Context(), "job-meta.json", []byte(`{"version":2,"jobs":null,"trash":[]}`)); err != nil {
					t.Fatal(err)
				}
			}
			inactive, err := m.AutomaticChildInactive(t.Context(), request.Ref)
			if inactive || (scenario == "receipt-corrupt" || scenario == "metadata-corrupt") && !errors.Is(err, ErrAutomaticChildStorage) {
				t.Fatal("unsafe ownership proof", inactive, err)
			}
		})
	}
}

func TestAutomaticChildRestartNeverReplaysAndRetainsProtectedGrant(t *testing.T) {
	for _, grant := range []string{"none", "valid", "invalid"} {
		t.Run(grant, func(t *testing.T) {
			m, original, job, request := automaticChildFixture(t)
			admitted, err := m.QueueAutomaticChild(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			copyStore, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"job-meta.json", filepath.Join("pool-children-v1", request.Ref.ChildID+".json")} {
				data, err := os.ReadFile(filepath.Join(original.Root, name))
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(copyStore.Root, name)
				if err := privatefile.EnsureDir(filepath.Dir(path)); err != nil {
					t.Fatal(err)
				}
				if err := privatefile.Write(t.Context(), path, data); err != nil {
					t.Fatal(err)
				}
			}
			if grant != "none" {
				path := OAuthGrantPath(copyStore.Root, &Job{ID: job.ID, OAuthResultID: admitted.OAuthResultID})
				if err := privatefile.EnsureDir(filepath.Dir(path)); err != nil {
					t.Fatal(err)
				}
				if err := protocol.WriteSavedOAuthGrant(path, issuedGrantFixture(job.Email, "chatgpt")); err != nil {
					t.Fatal(err)
				}
				if grant == "invalid" {
					if err := privatefile.Write(t.Context(), path, []byte(`{"damaged":true}`)); err != nil {
						t.Fatal(err)
					}
				}
			}
			restored := NewManager(t.Context(), 2, copyStore, nil)
			restored.SetCredentialStore(credentials.NewMemoryStore())
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := restored.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			})
			var calls atomic.Int32
			restored.SetRunner(func(context.Context, *Job, func(JobEvent)) error { calls.Add(1); return nil })
			if err := restored.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			restored.Start()
			state, err := restored.AutomaticChild(t.Context(), request.Ref)
			if err != nil || !state.ExecutionDone || !state.PersistenceConfirmed || state.FinishedAt.IsZero() || state.Status != "interrupted" || state.Settled != (grant == "none") || state.NeedsReview != (grant != "none") || calls.Load() != 0 || restored.ActivitySnapshot().Queued != 0 {
				t.Fatal("restart replayed or misclassified the old child", state, err)
			}
			if same, err := restored.QueueAutomaticChild(t.Context(), request); err != nil || same != state || calls.Load() != 0 {
				t.Fatal("idempotent retry after restart became a new login", same, err)
			}
			if grant == "valid" && !savedOAuthGrantAvailable(copyStore.Root, job.ID, job.Email, admitted.OAuthResultID) {
				t.Fatal("restart discarded the protected grant")
			}
			if grant == "valid" {
				restored.SetAutomaticChildGuard(func(context.Context, AutomationRef) (func(), error) {
					return nil, errors.New("old parent was explicitly resolved")
				})
				assertInactiveInputRejected(t, restored, job.ID, nil)
				if prior, err := restored.AutomaticChild(t.Context(), request.Ref); err != nil || prior != state || calls.Load() != 0 {
					t.Fatal("rejected input rewrote or replayed the interrupted child", err)
				}
				queued, err := restored.Retry(job.ID)
				if err != nil || queued == nil || queued.Operation != "resume" || queued.OAuthResultID != state.OAuthResultID {
					t.Fatal("explicit retry could not admit local recovery", err)
				}
				current := waitForStatus(t, restored, job.ID, StatusSucceeded)
				if calls.Load() != 1 || current.Automation != (AutomationRef{}) || current.LastOperationAt == state.OperationAt || current.OAuthResultID != state.OAuthResultID {
					t.Fatal("explicit local recovery inherited old child provenance or replaced its grant", calls.Load(), current.Automation)
				}
				if prior, err := restored.AutomaticChild(t.Context(), request.Ref); err != nil || prior != state {
					t.Fatal("manual recovery rewrote historical child outcome", prior, err)
				}
			}
		})
	}
}

func TestAutomaticChildDamagedGrantCannotSettleAsAbsent(t *testing.T) {
	m, disk, _, request := automaticChildFixture(t)
	m.SetRunner(func(ctx context.Context, current *Job, _ func(JobEvent)) error {
		path := OAuthGrantPath(disk.Root, current)
		if err := privatefile.EnsureDir(filepath.Dir(path)); err != nil {
			return err
		}
		if err := privatefile.Write(ctx, path, []byte(`{"damaged":true}`)); err != nil {
			return err
		}
		return errors.New("local result could not be completed")
	})
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.Start()
	state := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
	if state.Settled || !state.NeedsReview || state.Code != "recovery_pending" || state.AuthorizationSaved {
		t.Fatal("damaged private result was treated as absent", state)
	}
}
