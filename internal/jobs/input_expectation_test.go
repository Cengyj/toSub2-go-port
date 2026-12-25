package jobs

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
)

func TestExpectedInputCannotReachAnotherOperationOrCanceledAttempt(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	prompts := make(chan context.Context, 1)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	m.SetRunner(func(ctx context.Context, _ *Job, emit func(JobEvent)) error {
		emit(JobEvent{Stage: "email_otp", Status: "awaiting_input"})
		prompts <- ctx
		<-release
		return nil
	})
	job, err := m.Submit(Spec{Email: "input@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	m.Start()
	receiveAttemptContext(t, prompts)
	current, _ := m.Get(job.ID)
	expected := InputExpectation{RecordVersion: current.AccountRecordVersion(), PromptVersion: current.PromptVersion(), OperationAt: current.LastOperationAt, Stage: "email_otp"}
	stale := expected
	stale.OperationAt = stale.OperationAt.Add(-time.Nanosecond)
	if m.InputForStageExpected(job.ID, stale, map[string]any{"email_otp": "123456"}) {
		t.Fatal("input from another operation was accepted")
	}
	wrong := expected
	wrong.Stage = "password"
	if m.InputForStageExpected(job.ID, wrong, map[string]any{"password": "candidate"}) {
		t.Fatal("input from another stage was accepted")
	}
	before, _ := m.InputCopy(job.ID)
	if ok, err := m.CancelWithError(job.ID); !ok || err != nil {
		t.Fatal("cancel not accepted", err)
	}
	if m.InputForStageExpected(job.ID, expected, map[string]any{"email_otp": "123456"}) ||
		applyJobTestInput(m, job.ID, map[string]any{"email_otp": "987654"}) {
		t.Fatal("canceled runner accepted delayed input before cleanup")
	}
	after, _ := m.InputCopy(job.ID)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("rejected input changed process input")
	}
	close(release)
	waitForStatus(t, m, job.ID, StatusCanceled)
}

func TestInteractivePasswordRemainsCandidateUntilVerified(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	vault := credentials.NewMemoryStore()
	m.SetCredentialStore(vault)
	const email = "password-candidate@example.test"
	if err := vault.Save(email, credentials.Credentials{Password: "verified-old-password"}); err != nil {
		t.Fatal(err)
	}
	prompt := make(chan context.Context, 1)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	m.SetRunner(func(ctx context.Context, _ *Job, emit func(JobEvent)) error {
		emit(JobEvent{Stage: "password", Status: "awaiting_input"})
		prompt <- ctx
		<-release
		return errors.New("candidate rejected")
	})
	job, err := m.Submit(Spec{Email: email})
	if err != nil {
		t.Fatal(err)
	}
	m.Start()
	receiveAttemptContext(t, prompt)
	current, _ := m.Get(job.ID)
	expected := InputExpectation{RecordVersion: current.AccountRecordVersion(), PromptVersion: current.PromptVersion(), OperationAt: current.LastOperationAt, Stage: "password"}
	const candidate = "  candidate with exact spaces  "
	if !m.InputForStageExpected(job.ID, expected, map[string]any{"password": candidate}) {
		t.Fatal("candidate was not accepted for verification")
	}
	if m.InputForStageExpected(job.ID, expected, map[string]any{"password": "duplicate"}) {
		t.Fatal("duplicate prompt response was accepted")
	}
	input, _ := m.InputCopy(job.ID)
	if input["password"] != candidate {
		t.Fatal("password whitespace changed")
	}
	saved, err := vault.Load(email)
	if err != nil || saved.Password != "verified-old-password" {
		t.Fatal("unverified password replaced protected credential", err)
	}
	close(release)
	waitForStatus(t, m, job.ID, StatusFailed)
	saved, _ = vault.Load(email)
	if saved.Password != "verified-old-password" {
		t.Fatal("rejected password was saved")
	}
}

func TestInputRequiresLiveOwnerEvenForMatchingPrompt(t *testing.T) {
	for _, state := range []string{"detached", "different-pending-record", "finished-pending", "finished-active", "canceled", "finalizing"} {
		t.Run(state, func(t *testing.T) {
			m := NewManager(t.Context(), 1, nil, nil)
			defer m.cancel()
			at := time.Now().UTC()
			job := &Job{ID: "waiting", Email: "owner@example.test", Status: "phone_otp", Stage: "phone_otp", CreatedAt: at.Add(-time.Hour), LastOperationAt: at, promptRevision: 1, Input: map[string]any{}}
			m.jobs[job.ID] = job
			switch state {
			case "different-pending-record":
				m.pending = []*Job{cloneJob(job)}
			case "finished-pending":
				m.pending = []*Job{job}
				job.FinishedAt = &at
			case "finished-active":
				m.active[job.ID] = &executionAttempt{ctx: t.Context()}
				job.FinishedAt = &at
			case "canceled":
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				m.active[job.ID] = &executionAttempt{ctx: ctx}
			case "finalizing":
				m.active[job.ID] = &executionAttempt{ctx: t.Context(), finalizing: true}
			}
			before, _ := m.Get(job.ID)
			activity := m.ActivitySnapshot()
			expected := InputExpectation{OperationAt: at, Stage: job.Stage, RecordVersion: job.AccountRecordVersion(), PromptVersion: job.PromptVersion()}
			if expected.PromptVersion == "" || !expected.matchesRecord(job) {
				t.Fatal("fixture lacks a matching prompt")
			}
			input := map[string]any{"phone_otp": "123456"}
			prepared := 0
			if applyJobTestInput(m, job.ID, input) ||
				m.InputAutomaticSMSForPrompt(job.ID, "123456", before) ||
				m.InputForStageExpected(job.ID, expected, input) ||
				m.InputForStageWithPreparationExpected(job.ID, expected, input, func() { prepared++ }) {
				t.Fatal("input accepted without a live owner")
			}
			after, _ := m.Get(job.ID)
			if prepared != 0 || len(m.inputPreparing) != 0 || len(m.wake) != 0 || m.ActivitySnapshot() != activity || !reflect.DeepEqual(before, after) {
				t.Fatal("rejected input prepared, changed the prompt or scheduled work")
			}
		})
	}
}

func TestExpectedInputPreparationCannotCrossOperationWithSameAttemptCount(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	defer m.cancel()
	at := time.Now().UTC()
	job := &Job{ID: "input-preparation", Email: "prepare@example.test", Status: "phone", Stage: "phone", CreatedAt: at.Add(-time.Hour), LastOperationAt: at, promptRevision: 1, Input: map[string]any{}}
	m.jobs[job.ID] = job
	m.active[job.ID] = &executionAttempt{ctx: t.Context()}
	called := 0
	accepted := m.InputForStageWithPreparationExpected(job.ID, InputExpectation{OperationAt: at, Stage: "phone", RecordVersion: job.AccountRecordVersion(), PromptVersion: job.PromptVersion()}, map[string]any{"phone": "+15555550123"}, func() {
		called++
		m.mu.Lock()
		job.LastOperationAt = at.Add(time.Second)
		m.mu.Unlock()
	})
	if accepted || called != 1 || job.Input["phone"] != nil || len(m.pending) != 0 {
		t.Fatal("prepared response crossed operation identity")
	}
}

func TestExpectedInputChecksStableRecordBeforeAndAfterPreparation(t *testing.T) {
	for _, phase := range []string{"direct", "before", "during", "owner-lost", "progress"} {
		t.Run(phase, func(t *testing.T) {
			m := NewManager(t.Context(), 1, nil, nil)
			defer m.cancel()
			at := time.Now().UTC()
			job := &Job{ID: "waiting", Email: "first@example.invalid", Status: "phone", Stage: "phone", CreatedAt: at.Add(-time.Hour), LastOperationAt: at, promptRevision: 1, Input: map[string]any{}}
			m.jobs[job.ID] = job
			m.active[job.ID] = &executionAttempt{ctx: t.Context()}
			expected := InputExpectation{OperationAt: at, Stage: "phone", RecordVersion: job.AccountRecordVersion(), PromptVersion: job.PromptVersion()}
			if phase == "direct" || phase == "before" {
				job.Email = "second@example.invalid"
			}
			prepared := 0
			input := map[string]any{"syntheticField": "fixture"}
			var accepted bool
			if phase == "direct" {
				accepted = m.InputForStageExpected(job.ID, expected, input)
			} else {
				accepted = m.InputForStageWithPreparationExpected(job.ID, expected, input, func() {
					prepared++
					m.mu.Lock()
					defer m.mu.Unlock()
					job.UpdatedAt = at.Add(time.Minute)
					switch phase {
					case "during":
						job.CreatedAt = job.CreatedAt.Add(time.Nanosecond)
					case "owner-lost":
						delete(m.active, job.ID)
					}
				})
			}
			if phase == "progress" {
				if !accepted || prepared != 1 || job.Input["syntheticField"] != "fixture" || len(m.pending) != 0 || len(m.inputPreparing) != 0 {
					t.Fatal("normal progress disarmed the original input")
				}
				return
			}
			wantPrepared := 0
			if phase == "during" || phase == "owner-lost" {
				wantPrepared = 1
			}
			if accepted || prepared != wantPrepared || job.Input["syntheticField"] != nil || len(m.pending) != 0 ||
				len(m.inputPreparing) != 0 || wantPrepared == 0 && job.Status != "phone" {
				t.Fatal("input crossed a record or prepared for another owner")
			}
		})
	}
}
