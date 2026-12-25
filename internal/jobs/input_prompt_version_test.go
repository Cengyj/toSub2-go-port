package jobs

import "testing"

func TestPromptVersionFollowsOneWaitingInterval(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	j, err := m.Submit(Spec{ID: "prompts", Email: "owner@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	get := func() *Job {
		current, _ := m.Get(j.ID)
		return current
	}
	for _, stage := range []string{"password", "email_otp", "phone", "sms_otp", "mfa_otp", "totp_setup_otp"} {
		if get().PromptVersion() != "" {
			t.Fatal("non-waiting state exposed prompt authority")
		}
		m.Emit(JobEvent{JobID: j.ID, Stage: stage, Status: StatusWaitingInput})
		first := get()
		expected := InputExpectation{RecordVersion: first.AccountRecordVersion(), OperationAt: first.LastOperationAt, Stage: first.Status, PromptVersion: first.PromptVersion()}
		m.Emit(JobEvent{JobID: j.ID, Stage: "mail_status", Prompt: "progress"})
		m.Emit(JobEvent{JobID: j.ID, Stage: first.Status, Status: "awaiting_input"})
		if expected.PromptVersion == "" || !first.SameAccountPrompt(get()) {
			t.Fatalf("%s: progress changed the current prompt", stage)
		}
		missingRecord, missingPrompt := expected, expected
		missingRecord.RecordVersion = ""
		missingPrompt.PromptVersion = ""
		for _, incomplete := range []InputExpectation{missingRecord, missingPrompt} {
			if m.InputForStageWithPreparationExpected(j.ID, incomplete, nil, func() {
				t.Fatal("incomplete confirmation reached preparation")
			}) || !first.SameAccountPrompt(get()) {
				t.Fatal("incomplete confirmation changed the prompt")
			}
		}
		m.Emit(JobEvent{JobID: j.ID, Stage: stage, Status: StatusRunning})
		if get().PromptVersion() != "" {
			t.Fatalf("%s: validation retained authority for an answer", stage)
		}
		m.Emit(JobEvent{JobID: j.ID, Stage: stage, Status: StatusWaitingInput})
		next := get()
		if !next.SameAccountAttempt(first) || next.PromptVersion() == "" || next.PromptVersion() == expected.PromptVersion {
			t.Fatalf("%s: re-entry reused prompt authority", stage)
		}
		prepared := 0
		if m.InputForStageWithPreparationExpected(j.ID, expected, nil, func() { prepared++ }) || prepared > 0 {
			t.Fatalf("%s: obsolete answer reached preparation", stage)
		}
		if stage == "sms_otp" {
			if m.InputAutomaticSMSForPrompt(j.ID, "123456", first) || m.UpdateSMSForPrompt(first, "fake", "fake", "", "error", "old") {
				t.Fatal("late poll or provider error reached a second prompt")
			}
			if _, exists := m.ConsumeInput(j.ID, "phone_otp"); exists || get().SMSError != "" {
				t.Fatal("late poll mutated job")
			}
			if !m.InputAutomaticSMSForPrompt(j.ID, "654321", next) {
				t.Fatal("new poll was rejected")
			}
			if value, exists := m.ConsumeInput(j.ID, "phone_otp"); !exists || value != "654321" {
				t.Fatal("missing fresh code")
			}
		}
		m.Emit(JobEvent{JobID: j.ID, Stage: stage, Status: StatusRunning})
	}
}
