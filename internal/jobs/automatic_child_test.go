package jobs

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/store"
)

func automaticChildFixture(t *testing.T) (*Manager, *store.Store, *Job, AutomaticChildRequest) {
	t.Helper()
	m, disk := accountQueryManager(t)
	m.SetCredentialStore(credentials.NewMemoryStore())
	job := accountQueryJob(t, m, "pipeline-account", "pipeline-child@example.test")
	m.SetAutomaticChildGuard(func(context.Context, AutomationRef) (func(), error) { return func() {}, nil })
	request := AutomaticChildRequest{Ref: AutomationRef{CycleID: "cycle-one", ChildID: "child-one", Purpose: AutomaticPurposeReplenishAccount,
		PolicyRevision: 3, Target: UploadTargetCPA, ConfigRevision: "connection-one"}, JobID: job.ID, DeferUpload: true,
		ExpectedOperationAt: job.LastOperationAt, ExpectedOAuthResultID: job.OAuthResultID}
	return m, disk, job, request
}

func waitAutomaticChild(t *testing.T, m *Manager, ref AutomationRef, accept func(AutomaticChildState) bool) AutomaticChildState {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		state, err := m.AutomaticChild(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		if accept(state) {
			return state
		}
		time.Sleep(5 * time.Millisecond)
	}
	state, err := m.AutomaticChild(t.Context(), ref)
	t.Fatalf("automatic child did not reach required state: %+v, %v", state, err)
	return state
}

func TestAutomaticChildPreparationIsIdempotentAndRetainsIndependentReceipt(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	var calls atomic.Int32
	m.SetRunner(func(_ context.Context, current *Job, _ func(JobEvent)) error {
		calls.Add(1)
		if current.Automation == request.Ref && (current.UploadAfterRelogin || current.AutoRepairBackend != "" || current.LastOperationType == "automatic_relogin") {
			return errors.New("preparation was converted into repair or upload")
		}
		m.UpdateResult(current.ID, true, "saved synthetic authorization")
		return nil
	})
	first, err := m.QueueAutomaticChild(t.Context(), request)
	if err != nil || !first.Admitted || first.Status != "queued" || first.Settled || first.OAuthResultID == job.OAuthResultID {
		t.Fatal("imported account preparation was not durably admitted", first, err)
	}
	for range 4 {
		state, err := m.QueueAutomaticChild(t.Context(), request)
		if err != nil || state.OperationAt != first.OperationAt || state.OAuthResultID != first.OAuthResultID {
			t.Fatal("duplicate request replaced the admitted operation", state, err)
		}
	}
	m.Start()
	finished := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
	if finished.Status != "succeeded" || !finished.AuthorizationSaved || !finished.ExecutionDone || !finished.PersistenceConfirmed || calls.Load() != 1 {
		t.Fatal("prepared authorization did not retain its actual outcome", finished, calls.Load())
	}
	if _, err := m.QueueOperation(job.ID, "relogin", nil); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, m, job.ID, StatusSucceeded)
	after, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || after != finished || calls.Load() != 2 {
		t.Fatal("later manual operation replaced the child's terminal receipt", after, err)
	}
	if state, err := m.QueueAutomaticChild(t.Context(), request); err != nil || state != finished || calls.Load() != 2 {
		t.Fatal("same child replayed after manual operation changed the job", state, err)
	}
}

func TestAutomaticChildCancellationWaitsForRunnerCleanup(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	entered, proceed := make(chan context.Context, 1), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(proceed) }) }
	t.Cleanup(finish)
	m.SetRunner(func(ctx context.Context, _ *Job, _ func(JobEvent)) error { entered <- ctx; <-proceed; return ctx.Err() })
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.Start()
	ctx := receiveAttemptContext(t, entered)
	if canceled, err := m.CancelWithError(job.ID); !canceled || err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
	state, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || state.ExecutionDone || state.Settled || state.Status != "running" {
		t.Fatal("accepted cancellation was confused with transport cleanup", state, err)
	}
	finish()
	state = waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
	if state.Status != "canceled" {
		t.Fatal("canceled result was lost", state)
	}
}

func TestAutomaticChildWaitingInputDoesNotBlockUnrelatedManualJob(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(proceed) }) }
	t.Cleanup(finish)
	m.SetRunner(func(ctx context.Context, current *Job, emit func(JobEvent)) error {
		if current.ID == job.ID {
			emit(JobEvent{Status: StatusWaitingInput, Stage: "email_otp"})
			close(entered)
			select {
			case <-proceed:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.Start()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("child did not reach input wait")
	}
	state, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || state.Status != "waiting_input" || state.ExecutionDone || state.Settled {
		t.Fatal("input wait was treated as a completed phase", state, err)
	}
	other, err := m.Submit(Spec{Email: "unrelated-manual@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, m, other.ID, StatusSucceeded)
	finish()
	waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
}

func TestAutomaticChildFreshCASAndDeferredUploadValidation(t *testing.T) {
	for _, scenario := range []string{"operation", "grant", "upload", "purpose"} {
		t.Run(scenario, func(t *testing.T) {
			m, _, job, request := automaticChildFixture(t)
			switch scenario {
			case "operation":
				request.ExpectedOperationAt = job.LastOperationAt.Add(-time.Second)
			case "grant":
				request.ExpectedOAuthResultID = "replaced-grant"
			case "upload":
				request.Values = map[string]any{"uploadAfterRelogin": true}
			case "purpose":
				request.DeferUpload = false
			}
			state, err := m.QueueAutomaticChild(t.Context(), request)
			if !errors.Is(err, ErrAutomaticChildNotAdmitted) || state.Admitted || m.ActivitySnapshot().Queued != 0 {
				t.Fatal("stale or upload-capable preparation was admitted", state, err)
			}
			if _, err := m.AutomaticChild(t.Context(), request.Ref); !errors.Is(err, ErrAutomaticChildNotFound) {
				t.Fatal("rejected preflight created an uncertain intent", err)
			}
		})
	}
}

func TestAutomaticChildGuardRechecksAtDispatchAndSkipsWithoutLogin(t *testing.T) {
	m, _, _, request := automaticChildFixture(t)
	var calls atomic.Int32
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { calls.Add(1); return nil })
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.SetAutomaticChildGuard(func(context.Context, AutomationRef) (func(), error) { return nil, errors.New("phase changed") })
	m.Start()
	state := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
	if state.Status != "skipped" || calls.Load() != 0 {
		t.Fatal("child bypassed current cycle authority", state, calls.Load())
	}
}

func useCPARepairRequest(m *Manager, request *AutomaticChildRequest) {
	request.Ref.Purpose, request.DeferUpload, request.Backend = AutomaticPurposeRepair401, false, "cpa-backend"
	request.Values = map[string]any{"cpaRepairAccountId": "workspace", "cpaRepairFilename": "pipeline-child@example.test.json", "cpaConfig": map[string]any{"baseUrl": "https://synthetic.invalid", "adminApiKey": "synthetic-private-key"}}
	m.SetCPAAutoRepairPolicy(AutoRepairPolicy{Enabled: true, Backend: request.Backend})
}

func TestAutomaticChildOwnershipRecheckedAfterGuard(t *testing.T) {
	for _, purpose := range []string{AutomaticPurposeReplenishAccount, AutomaticPurposeRepair401} {
		for _, stage := range []string{"admission", "dispatch"} {
			t.Run(purpose+"/"+stage, func(t *testing.T) {
				m, _, job, request := automaticChildFixture(t)
				if purpose == AutomaticPurposeRepair401 {
					useCPARepairRequest(m, &request)
				}
				var calls atomic.Int32
				m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { calls.Add(1); return nil })
				if stage == "dispatch" {
					if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
						t.Fatal(err)
					}
				}
				// Import while the external policy guard is held, after candidate
				// checks but before the manager takes its final lock.
				m.SetAutomaticChildGuard(func(context.Context, AutomationRef) (func(), error) {
					return func() {}, supersedeAutomaticAccount(t, m, job)
				})
				if stage == "admission" {
					state, err := m.QueueAutomaticChild(t.Context(), request)
					if !errors.Is(err, ErrAutomaticChildNotAdmitted) || !errors.Is(err, ErrAutomaticChildChanged) ||
						state != (AutomaticChildState{}) || m.ActivitySnapshot().Queued != 0 {
						t.Fatal("stale account passed the final admission check", err)
					}
					if _, err := m.AutomaticChild(t.Context(), request.Ref); !errors.Is(err, ErrAutomaticChildNotFound) {
						t.Fatal("stale candidate wrote an intent", err)
					}
					return
				}
				m.Start()
				state := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
				if state.Status != "skipped" || !state.ConfirmedTerminal() || state.AuthorizationSaved || calls.Load() != 0 {
					t.Fatal("stale queued account reached execution", state.Status, calls.Load())
				}
				if prior, err := m.QueueAutomaticChild(t.Context(), request); err != nil || prior != state {
					t.Fatal("refusal displaced the original receipt", err)
				}
			})
		}
	}
}

func TestAutomaticChildFirstGuardRetriesOnlyTransientConflicts(t *testing.T) {
	for _, scenario := range []string{"released", "veto", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			m, _, _, req := automaticChildFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			calls, releases := 0, 0
			m.SetAutomaticChildGuard(func(context.Context, AutomationRef) (func(), error) {
				calls++
				if calls == 1 {
					if scenario == "cancel" {
						cancel()
					}
					return func() { releases++ }, errors.Join(ErrAutomaticAdmissionBusy, errors.New("publication"))
				}
				if scenario == "veto" {
					return nil, ErrAutomaticChildChanged
				}
				return func() { releases++ }, nil
			})
			state, err := m.QueueAutomaticChild(ctx, req)
			if scenario == "released" {
				if err != nil || !state.Admitted || calls != 2 || releases != 2 || m.ActivitySnapshot().Queued != 1 {
					t.Fatal("temporary conflict lost or duplicated admission", calls, releases, err)
				}
				return
			}
			want, expectedCalls := ErrAutomaticChildChanged, 2
			if scenario == "cancel" {
				want, expectedCalls = context.Canceled, 1
			}
			if !errors.Is(err, want) || !errors.Is(err, ErrAutomaticChildNotAdmitted) || state.Admitted || calls != expectedCalls || releases != 1 {
				t.Fatal("veto or cancellation was ignored", calls, releases, err)
			}
			if _, err := m.AutomaticChild(t.Context(), req.Ref); !errors.Is(err, ErrAutomaticChildNotFound) || m.ActivitySnapshot().Queued != 0 {
				t.Fatal("guard failure produced a job or admission receipt", err)
			}
		})
	}
}

func TestAutomaticChildUncertainAdmissionNeverReplays(t *testing.T) {
	for _, uncertain := range []bool{false, true} {
		t.Run(map[bool]string{false: "rejected", true: "uncertain"}[uncertain], func(t *testing.T) {
			m, _, _, request := automaticChildFixture(t)
			m.mu.Lock()
			m.metadataWriter = func(context.Context, string, any) error {
				if uncertain {
					return store.ErrDurabilityUncertain
				}
				return os.ErrPermission
			}
			m.mu.Unlock()
			t.Cleanup(func() { m.mu.Lock(); m.metadataWriter = nil; m.mu.Unlock() })
			state, err := m.QueueAutomaticChild(t.Context(), request)
			if err == nil || state.Admitted || m.ActivitySnapshot().Queued != 0 {
				t.Fatal("failed commit admitted work", state, err)
			}
			if uncertain {
				if errors.Is(err, ErrAutomaticChildNotAdmitted) || state.Settled || !state.NeedsReview {
					t.Fatal("uncertain admission was declared absent", state, err)
				}
			} else if !errors.Is(err, ErrAutomaticChildNotAdmitted) || !state.Settled {
				t.Fatal("definite refusal lost its receipt", state, err)
			}
			m.mu.Lock()
			m.metadataWriter = nil
			m.mu.Unlock()
			again, err := m.QueueAutomaticChild(t.Context(), request)
			if err != nil || again != state || m.ActivitySnapshot().Queued != 0 {
				t.Fatal("same child replayed after storage repair", again, err)
			}
		})
	}
}

func TestAutomaticChildReceiptFailureKeepsUnconfirmedAndCannotEraseEvidence(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.automaticChildWriter = func(context.Context, string, []byte) error { return os.ErrPermission }
	m.mu.Unlock()
	t.Cleanup(func() { m.mu.Lock(); m.automaticChildWriter = nil; m.mu.Unlock() })
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { return nil })
	m.Start()
	state := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone })
	if state.Settled || state.PersistenceConfirmed || !state.NeedsReview {
		t.Fatal("missing child receipt was declared settled", state)
	}
	if _, err := m.QueueOperation(job.ID, "relogin", nil); !errors.Is(err, ErrAutomaticChildStorage) {
		t.Fatal("manual replacement erased unarchived completion", err)
	}
	if _, err := m.Update(job.ID, map[string]any{"operation": "full"}); !errors.Is(err, ErrAutomaticChildStorage) {
		t.Fatal("input update erased unarchived completion", err)
	}
	if count := m.Delete([]string{job.ID}); count != 0 {
		t.Fatal("delete erased unarchived completion", count)
	}
	if count, err := m.TrashAccounts(t.Context(), []string{job.ID}); count != 0 || !errors.Is(err, ErrAutomaticChildStorage) {
		t.Fatal("trash erased unarchived completion", count, err)
	}
	if count, err := m.DeleteAccounts(t.Context(), []string{job.ID}); count != 0 || !errors.Is(err, ErrAutomaticChildStorage) {
		t.Fatal("legacy account deletion erased unarchived completion", count, err)
	}
	other, err := m.Submit(Spec{Email: "receipt-independent@example.test"})
	if err != nil {
		t.Fatal("receipt error blocked unrelated manual work", err)
	}
	waitForStatus(t, m, other.ID, StatusSucceeded)
	m.mu.Lock()
	m.automaticChildWriter = nil
	m.mu.Unlock()
	confirmed, err := m.ConfirmAutomaticChild(t.Context(), request.Ref)
	if err != nil || !confirmed.Settled || !confirmed.PersistenceConfirmed {
		t.Fatal("local-only receipt recovery failed", confirmed, err)
	}
	if _, err := m.QueueOperation(job.ID, "relogin", nil); err != nil {
		t.Fatal(err)
	}
	waitForStatus(t, m, job.ID, StatusSucceeded)
	retained, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || retained != confirmed {
		t.Fatal("manual replacement changed confirmed receipt", retained, err)
	}
}

func TestAutomaticChildUnknownRepairUploadRequiresReview(t *testing.T) {
	m, _, job, request := automaticChildFixture(t)
	useCPARepairRequest(m, &request)
	m.SetRunner(func(ctx context.Context, j *Job, _ func(JobEvent)) error {
		m.UpdateResult(j.ID, true, "saved")
		if err := m.StartReloginUpload(ctx, j.ID); err != nil {
			return err
		}
		return m.FinishReloginUpload(j.ID, errors.New("synthetic connection ended"), true)
	})
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	m.Start()
	waitForStatus(t, m, job.ID, StatusSucceeded)
	state := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
	if state.Settled || !state.NeedsReview || state.UploadStatus != "unknown" || !state.AuthorizationSaved {
		t.Fatal("unknown repair delivery became a settled phase", state)
	}
	data, err := os.ReadFile(m.automaticChildPath(request.Ref.ChildID))
	if err != nil || strings.Contains(string(data), "synthetic-private-key") || strings.Contains(string(data), "synthetic.invalid") {
		t.Fatal("receipt leaked prepared connection material", err)
	}
	if inactive, err := m.AutomaticChildInactive(t.Context(), request.Ref); !inactive || err != nil {
		t.Fatal("unknown upload was confused with running ownership", inactive, err)
	}
	retained, err := m.AutomaticChild(t.Context(), request.Ref)
	if err != nil || retained != state || retained.Settled || !retained.NeedsReview {
		t.Fatal("ownership proof resolved an unknown remote outcome", retained, err)
	}
}

func TestAutomaticChildLeaseConflictIsNotProofOfRefusal(t *testing.T) {
	m, disk, _, req := automaticChildFixture(t)
	id, err := accountlock.DirectoryIdentity(disk.Root)
	if err != nil {
		t.Fatal(err)
	}
	release, err := accountlock.Acquire("https://pool-child-admission.invalid", id+"/"+req.Ref.ChildID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	state, err := m.QueueAutomaticChild(t.Context(), req)
	if !errors.Is(err, ErrAutomaticAdmissionBusy) || errors.Is(err, ErrAutomaticChildNotAdmitted) || state != (AutomaticChildState{}) {
		t.Fatal("a peer may already be admitting the child", err)
	}
}

func TestAutomaticChildConcurrentAdmissionCreatesOnlyOneExecution(t *testing.T) {
	m, _, _, request := automaticChildFixture(t)
	var calls atomic.Int32
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { calls.Add(1); return nil })
	var wg sync.WaitGroup
	results := make(chan error, 12)
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.QueueAutomaticChild(t.Context(), request)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil && !errors.Is(err, ErrAutomaticAdmissionBusy) {
			t.Fatal("concurrent duplicate received an unexpected rejection", err)
		}
	}
	if m.ActivitySnapshot().Queued != 1 {
		t.Fatal("duplicate admission changed the queue size", m.ActivitySnapshot())
	}
	m.Start()
	waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.Settled })
	if calls.Load() != 1 {
		t.Fatal("duplicate admission executed more than once", calls.Load())
	}
}

func TestAutomaticChildReadNeverWritesAndJournalIsIndependent(t *testing.T) {
	m, _, _, request := automaticChildFixture(t)
	if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	m.mu.Lock()
	m.automaticChildWriter = func(ctx context.Context, path string, data []byte) error {
		writes.Add(1)
		return privatefile.Write(ctx, path, data)
	}
	m.mu.Unlock()
	for range 5 {
		if _, err := m.AutomaticChild(t.Context(), request.Ref); err != nil {
			t.Fatal(err)
		}
	}
	if writes.Load() != 0 {
		t.Fatal("read-only child lookup changed its journal")
	}
	changed := request.Ref
	changed.Target = UploadTargetSub2API
	if _, err := m.AutomaticChild(t.Context(), changed); !errors.Is(err, ErrAutomaticChildChanged) {
		t.Fatal("reused child ID accepted different authority", err)
	}
}
func TestAutomaticChildRefusalRequiresDurableSecondaryReceipt(t *testing.T) {
	m, _, _, request := automaticChildFixture(t)
	m.mu.Lock()
	m.metadataWriter = func(context.Context, string, any) error { return os.ErrPermission }
	writes := 0
	m.automaticChildWriter = func(ctx context.Context, path string, data []byte) error {
		writes++
		if writes == 2 {
			return os.ErrPermission
		}
		return privatefile.Write(ctx, path, data)
	}
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.metadataWriter = nil; m.automaticChildWriter = nil; m.mu.Unlock() }()
	state, err := m.QueueAutomaticChild(t.Context(), request)
	read, readErr := m.AutomaticChild(t.Context(), request.Ref)
	if !errors.Is(err, ErrAutomaticChildStorage) || !errors.Is(err, ErrAutomaticChildNotAdmitted) || readErr != nil || read.Status != "admission_unknown" {
		t.Fatal("failed to exercise refused + secondary receipt write failure", err, readErr)
	}
	if state.PersistenceConfirmed || state.Settled {
		t.Fatalf("refusal returned confirmed=%v settled=%v status=%v despite authoritative receipt=%v", state.PersistenceConfirmed, state.Settled, state.Status, read.Status)
	}
}

func TestAutomaticChildTerminalReceiptRequiresConsistentOutcome(t *testing.T) {
	terminal := AutomaticChildState{Status: "failed", Admitted: true, Settled: true, PersistenceConfirmed: true, ExecutionDone: true, FinishedAt: time.Now().UTC()}
	for _, status := range []string{"failed", "canceled", "succeeded", "skipped", "superseded", "interrupted", "not_admitted"} {
		s := terminal
		s.Status, s.Admitted = status, status != "not_admitted"
		if !s.ConfirmedTerminal() {
			t.Fatal("valid terminal rejected", status)
		}
	}
	for _, change := range []func(*AutomaticChildState){
		func(s *AutomaticChildState) { s.Status = "waiting_input" },
		func(s *AutomaticChildState) { s.Status = "queued" },
		func(s *AutomaticChildState) { s.Status = "finalizing" },
		func(s *AutomaticChildState) { s.Status = "not_admitted" },
		func(s *AutomaticChildState) { s.Admitted = false },
		func(s *AutomaticChildState) { s.FinishedAt = time.Time{} },
		func(s *AutomaticChildState) { s.ExecutionDone = false },
		func(s *AutomaticChildState) { s.PersistenceConfirmed = false },
		func(s *AutomaticChildState) { s.Settled = false },
		func(s *AutomaticChildState) { s.NeedsReview = true },
		func(s *AutomaticChildState) { s.UploadStatus = "unknown" },
		func(s *AutomaticChildState) { s.UploadStatus = "pending" },
		func(s *AutomaticChildState) { s.UploadStatus = "running" },
		func(s *AutomaticChildState) { s.UploadStatus = "recovery_unconfirmed" },
	} {
		s := terminal
		change(&s)
		if s.ConfirmedTerminal() {
			t.Fatal("invalid receipt considered terminal", s.Status, s.UploadStatus)
		}
	}
}
