package jobs

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func assertInactiveInputRejected(t *testing.T, m *Manager, id string, values map[string]any) {
	t.Helper()
	before, ok := m.Get(id)
	if !ok {
		t.Fatal("missing inactive account")
	}
	activity := m.ActivitySnapshot()
	if applyJobTestInput(m, id, values) {
		t.Fatal("input restarted an inactive account")
	}
	after, ok := m.Get(id)
	if !ok || !reflect.DeepEqual(before, after) || m.ActivitySnapshot() != activity {
		t.Fatal("rejected input changed the account, operation or queue")
	}
}

func TestNewOperationDiscardsPriorOneTimeInputsAndKeepsCredentials(t *testing.T) {
	for _, action := range []string{"retry", "queue", "requeue", "auto-repair"} {
		t.Run(action, func(t *testing.T) {
			m := NewManager(context.Background(), 1, nil, nil)
			defer m.Shutdown(context.Background())
			job, err := m.Submit(Spec{ID: "fresh-input", Email: "owner@example.test", Input: map[string]any{"password": "keep-password", "totpSecret": "JBSWY3DPEHPK3PXP", "email_otp": "old-email", "mfa_otp": "old-mfa", "phone_otp": "old-phone", "code": "old-code", "value": "old-value"}})
			if err != nil {
				t.Fatal(err)
			}
			m.Cancel(job.ID)
			values := map[string]any{"email_otp": "explicit-new-input"}
			switch action {
			case "retry":
				_, err = m.RetryWithValues(job.ID, values)
			case "queue":
				_, err = m.QueueOperation(job.ID, "relogin", values)
			case "requeue":
				_, err = m.Requeue(job.ID, "relogin")
			case "auto-repair":
				_, err = m.QueueAutoRepair(job.ID, []int{1}, "synthetic-backend")
			}
			if err != nil {
				t.Fatal(err)
			}
			current, _ := m.InputCopy(job.ID)
			if current["password"] != "keep-password" || current["totpSecret"] != "JBSWY3DPEHPK3PXP" {
				t.Fatal("account credential removed")
			}
			for _, key := range []string{"mfa_otp", "phone_otp", "code", "value"} {
				if _, ok := current[key]; ok {
					t.Fatalf("old input survived: %s", key)
				}
			}
			if action != "requeue" && action != "auto-repair" && current["email_otp"] != "explicit-new-input" {
				t.Fatal("explicit new input lost")
			}
			if (action == "requeue" || action == "auto-repair") && current["email_otp"] != nil {
				t.Fatal("requeue retained old code")
			}
		})
	}
}

func TestInactiveInputCannotRestartOrSeedExplicitRetry(t *testing.T) {
	m := NewManager(context.Background(), 1, nil, nil)
	m.SetRunner(func(ctx context.Context, job *Job, emit func(JobEvent)) error {
		if _, ok := m.ConsumeInput(job.ID, "email_otp", "emailOtp", "code", "value"); ok {
			return errors.New("ended operation's email code was replayed")
		}
		if code, ok := m.ConsumeInput(job.ID, "totp", "mfa_otp"); !ok || code != "new-mfa" {
			return errors.New("explicit new MFA input was not delivered")
		}
		if password, ok := m.ConsumeInput(job.ID, "password"); !ok || password != "keep-password" {
			return errors.New("normal account password was lost")
		}
		return nil
	})
	defer m.Shutdown(context.Background())
	job, err := m.Submit(Spec{ID: "ended-input", Email: "owner@example.test", Input: map[string]any{
		"password": "keep-password", "emailOtp": "old-email", "totp": "old-mfa", "code": "old-code", "value": "old-value",
	}})
	if err != nil {
		t.Fatal(err)
	}
	m.Cancel(job.ID)
	assertInactiveInputRejected(t, m, job.ID, map[string]any{"email_otp": "delayed", "password": "delayed-password"})
	if _, err = m.RetryWithValues(job.ID, map[string]any{"mfa_otp": "new-mfa"}); err != nil {
		t.Fatal(err)
	}
	// A queued edit belongs to the explicit retry and must preserve its input.
	if !applyJobTestInput(m, job.ID, map[string]any{"phone": "+12025550123"}) || m.ActivitySnapshot().Queued != 1 {
		t.Fatal("queued operation input was rejected or duplicated the retry")
	}
	m.Start()
	completed := waitForStatus(t, m, job.ID, StatusCompleted)
	if completed.Attempts != 1 || completed.Error != "" {
		t.Fatal("explicit retry did not complete exactly one fresh operation")
	}
}
