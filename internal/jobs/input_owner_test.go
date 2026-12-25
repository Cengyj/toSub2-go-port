package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestInputRequiresAnAdmittedOwner(t *testing.T) {
	for _, phase := range []string{"before", "during"} {
		t.Run(phase, func(t *testing.T) {
			m := NewManager(t.Context(), 1, nil, nil)
			defer m.Shutdown(context.Background())
			job, err := m.Submit(Spec{ID: "input-owner", Email: "input-owner@example.test"})
			if err != nil {
				t.Fatal(err)
			}
			m.Emit(JobEvent{JobID: job.ID, Stage: "phone", Status: StatusWaitingInput, Prompt: "fixture"})
			current, _ := m.Get(job.ID)
			expected := InputExpectation{RecordVersion: current.AccountRecordVersion(), OperationAt: current.LastOperationAt, Stage: current.Status, PromptVersion: current.PromptVersion()}
			detach := func() {
				// Simulate losing the last owner without replacing the record,
				// operation timestamp, or public prompt.
				m.mu.Lock()
				defer m.mu.Unlock()
				m.pending = nil
			}
			if phase == "before" {
				detach()
			}
			prepared := false
			ok := m.InputForStageWithPreparationExpected(job.ID, expected, map[string]any{"phone": "fixture"}, func() {
				prepared = true
				detach()
			})
			if ok || prepared != (phase == "during") {
				t.Fatal("unowned prompt was accepted or prepared", ok, prepared)
			}
			got, _ := m.Get(job.ID)
			if !got.LastOperationAt.Equal(current.LastOperationAt) || got.CurrentPhone != "" || got.Status == StatusQueued {
				t.Fatal("orphaned prompt started another operation")
			}
			if values, _ := m.InputCopy(job.ID); values["phone"] != nil {
				t.Fatal("orphaned input was retained")
			}
		})
	}
}

func TestPromptEventCarriesOnlyLocalCurrentExpectation(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	defer m.Shutdown(context.Background())
	job, err := m.Submit(Spec{ID: "local-prompt", Email: "local-prompt@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	events, unsubscribe := m.Subscribe(2)
	defer unsubscribe()
	m.Emit(JobEvent{JobID: job.ID, Stage: "totp", Status: StatusWaitingInput, Prompt: "fixture", Expectation: InputExpectation{Stage: "untrusted"}})
	next := func() JobEvent {
		t.Helper()
		select {
		case event, open := <-events:
			if !open {
				t.Fatal("event stream closed")
			}
			return event
		case <-time.After(2 * time.Second):
			t.Fatal("event was not published")
			return JobEvent{}
		}
	}
	event := next()
	current, _ := m.Get(job.ID)
	want := InputExpectation{OperationAt: current.LastOperationAt, Stage: "mfa_otp", RecordVersion: current.AccountRecordVersion(), PromptVersion: current.PromptVersion()}
	if event.Expectation != want || want.PromptVersion == "" || want.OperationAt.IsZero() {
		t.Fatal("event not bound to the displayed prompt")
	}
	raw, err := json.Marshal(event)
	if err != nil || bytes.Contains(raw, []byte(want.RecordVersion)) || bytes.Contains(raw, []byte("xpectation")) {
		t.Fatal("internal prompt binding escaped in event JSON")
	}
	m.Emit(JobEvent{JobID: job.ID, Status: StatusRunning, Stage: "working", Expectation: want})
	if progress := next(); progress.Expectation != (InputExpectation{}) {
		t.Fatal("untrusted event retained a local prompt binding")
	}
}

// Queue and credential edit tests exercise inputLocked directly without
// inventing a public prompt for a job that has not started running.
func applyJobTestInput(m *Manager, id string, values map[string]any) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inputLocked(id, "", values)
}

func currentTestPrompt(m *Manager, id, stage string) InputExpectation {
	job, _ := m.Get(id)
	if job == nil || job.Status != stage {
		return InputExpectation{}
	}
	return job.InputExpectation()
}
