package console

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func promptHeaders(j *jobs.Job) http.Header {
	h := http.Header{}
	h.Set("X-Account-Record-Version", j.AccountRecordVersion())
	h.Set("X-Account-Operation-At", j.LastOperationAt.Format(time.RFC3339Nano))
	h.Set("X-Account-Prompt-Version", j.PromptVersion())
	return h
}

func TestEarlierPhonePromptCannotReleaseNewOrder(t *testing.T) {
	s, m := newMonitorTestServer(t)
	j, err := m.Submit(jobs.Spec{ID: "prompt-change", Email: "owner@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	emit := func(stage, number string) {
		m.Emit(jobs.JobEvent{JobID: j.ID, Stage: stage, Status: jobs.StatusWaitingInput, Data: map[string]any{"currentPhone": number}})
	}
	emit("sms_otp", "+12025550122")
	first, _ := m.Get(j.ID)
	old := promptHeaders(first)
	if s.publicJob(first)["promptVersion"] != old.Get("X-Account-Prompt-Version") {
		t.Fatal("missing wait version in the public projection")
	}
	body := fmt.Sprintf(`{"action":"change_phone","expectation":{"stage":"phone_otp","operationAt":%q}}`, j.LastOperationAt.Format(time.RFC3339Nano))
	for _, values := range [][]string{{""}, {"0"}, {"01"}, {"1", "1"}, {"18446744073709551616"}} {
		bad := old.Clone()
		bad["X-Account-Prompt-Version"] = values
		if got := selectedActionPost(s, j.ID+"/input", body, bad).Code; got != http.StatusBadRequest {
			t.Fatalf("invalid prompt header HTTP %d", got)
		}
	}
	if got := selectedActionPost(s, j.ID+"/input", body, old).Code; got != http.StatusOK {
		t.Fatalf("first change HTTP %d", got)
	}
	working, _ := m.Get(j.ID)
	if _, present := s.publicJob(working)["promptVersion"]; present {
		t.Fatal("submitted prompt retained input authority")
	}
	if input, found := m.ConsumeInput(j.ID, "phone_otp"); !found || input != "p" {
		t.Fatal("missing first phone change")
	}
	emit("phone", "")
	p := &smsTestProvider{blocking: true}
	l, _ := p.GetNumber(t.Context())
	if !m.InputForStage(j.ID, "phone", map[string]any{"phone": l.Number}) {
		t.Fatal("second phone refused")
	}
	emit("sms_otp", l.Number)
	second, _ := m.Get(j.ID)
	if first.PromptVersion() == "" || second.PromptVersion() == "" || first.PromptVersion() == second.PromptVersion() || !first.SameAccountAttempt(second) {
		t.Fatal("expected two prompts on one attempt")
	}
	if !s.installSMSLease(j.ID, p, l) {
		t.Fatal("second lease refused")
	}
	for _, request := range []string{
		body,
		fmt.Sprintf(`{"action":"resend_phone","expectation":{"stage":"phone_otp","operationAt":%q}}`, j.LastOperationAt.Format(time.RFC3339Nano)),
		fmt.Sprintf(`{"action":"phone_otp","value":"123456","expectation":{"stage":"phone_otp","operationAt":%q}}`, j.LastOperationAt.Format(time.RFC3339Nano)),
		fmt.Sprintf(`{"phone_otp":"123456","expectation":{"stage":"phone_otp","operationAt":%q}}`, j.LastOperationAt.Format(time.RFC3339Nano)),
	} {
		got := selectedActionPost(s, j.ID+"/input", request, old).Code
		if got != http.StatusConflict || p.releases.Load() != 0 {
			t.Fatalf("stale input HTTP %d, new order released %d times", got, p.releases.Load())
		}
	}
	s.smsMu.Lock()
	active := s.smsLeases[j.ID]
	unchanged := active != nil && !active.submitted && active.generation == 0
	s.smsMu.Unlock()
	current, _ := m.Get(j.ID)
	if _, consumed := m.ConsumeInput(j.ID, "phone_otp"); consumed || !unchanged || current.CurrentPhone != l.Number || current.Status != "phone_otp" {
		t.Fatal("stale change touched the current prompt")
	}
	m.UpdateSMS(j.ID, "fake", "fake", l.Number, "waiting_sms", "")
	emit("phone_otp", l.Number)
	if got := selectedActionPost(s, j.ID+"/input", body, promptHeaders(second)).Code; got != http.StatusOK || p.releases.Load() != 1 {
		t.Fatalf("current request after progress HTTP %d, releases %d", got, p.releases.Load())
	}
}

func TestEarlierPromptCannotAcquireOrAttachNumber(t *testing.T) {
	s, m := newMonitorTestServer(t)
	remote, counts := newSMSAdmissionProvider(t)
	defer remote.Close()
	t.Setenv("LUBAN_SMS_API_BASE", remote.URL)
	vault, unblock := newSMSAdmissionBlockingVault(t, func(state privateSMSState) bool { return state.Action == "" })
	s.monitorVault = vault
	j, err := m.Submit(jobs.Spec{ID: "prompt-number", Email: "owner@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	ask := func() *jobs.Job {
		m.Emit(jobs.JobEvent{JobID: j.ID, Stage: "phone", Status: jobs.StatusRunning})
		m.Emit(jobs.JobEvent{JobID: j.ID, Stage: "phone", Status: jobs.StatusWaitingInput})
		current, _ := m.Get(j.ID)
		return current
	}
	first := ask()
	second := ask()
	body := fmt.Sprintf(`{"providerId":"smsbower","config":{"apiKey":"fixture-private-key","baseUrl":%q,"country":"1"}}`, remote.URL)
	for _, path := range []string{"/sms-number", "/luban-number"} {
		if got := selectedActionPost(s, j.ID+path, body, promptHeaders(first)).Code; got != http.StatusConflict || counts.numbers.Load() != 0 {
			t.Fatalf("%s stale request HTTP %d, requests %d", path, got, counts.numbers.Load())
		}
	}
	result := make(chan int, 1)
	go func() {
		result <- selectedActionPost(s, j.ID+"/sms-number", body, promptHeaders(second)).Code
	}()
	waitSMSAdmissionSignal(t, vault.entered)
	third := ask()
	unblock()
	select {
	case status := <-result:
		if status != http.StatusConflict {
			t.Fatalf("late provider reply HTTP %d", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked acquisition did not finish")
	}
	current, _ := m.Get(j.ID)
	if _, ok := m.ConsumeInput(j.ID, "phone"); ok || !current.SameAccountPrompt(third) || current.CurrentPhone != "" ||
		counts.released.Load() != 1 || counts.numbers.Load() != 1 || counts.polls.Load() != 0 {
		t.Fatal("late number reached the next prompt or was not released exactly once")
	}
	if got := selectedActionPost(s, j.ID+"/sms-number", body, promptHeaders(third)).Code; got != http.StatusOK || counts.numbers.Load() != 2 {
		t.Fatalf("fresh acquisition refused HTTP %d, requests %d", got, counts.numbers.Load())
	}
	if value, ok := m.ConsumeInput(j.ID, "phone"); !ok || value != "+12025550123" {
		t.Fatal("newly requested number not published")
	}
	s.releaseSMS(j.ID)
}
