package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFixtureAccountCommandConfirmation(t *testing.T) {
	ids := []string{"fixture-1", "fixture-2"}
	valid := map[string]string{"fixture-1": "account-fixture-1", "fixture-2": "account-fixture-2"}
	if !fixtureVersionsMatch(ids, valid, fixtureAccountVersion) {
		t.Fatal("current selection rejected")
	}
	for _, selected := range [][]string{nil, ids[:1], {"fixture-1", "fixture-1"}, {"fixture-1", "fixture-3"}} {
		if fixtureVersionsMatch(selected, valid, fixtureAccountVersion) {
			t.Fatal("accepted versions for a different selection")
		}
	}
	if fixtureVersionsMatch(ids, nil, fixtureAccountVersion) || fixtureVersionsMatch(ids, valid, fixtureAuthorizationRevision) {
		t.Fatal("accepted missing versions or another type of version")
	}
}

func TestFixtureWaitingInputAndCancellation(t *testing.T) {
	job := map[string]any{"id": "fixture-1", "lastOperationAt": "2026-11-01T00:00:00Z", "accountRecordVersion": "r1", "status": "email_otp", "operationStatus": "waiting", "promptVersion": "17"}
	const input = `{"action":"resend_email","value":"","expectation":{"stage":"email_otp","operationAt":"2026-11-01T00:00:00Z"}}`
	request := func(action, body, prompt, restart string) bool {
		r := httptest.NewRequest(http.MethodPost, "/api/jobs/fixture-1/"+action, strings.NewReader(body))
		r.Header.Set("X-Account-Record-Version", "r1")
		r.Header.Set("X-Account-Operation-At", "2026-11-01T00:00:00Z")
		if prompt != "" {
			r.Header.Set("X-Account-Prompt-Version", prompt)
		}
		if restart != "" {
			r.Header.Set("X-Account-Restart-Version", restart)
		}
		return fixtureRunningRequest(r, job, action)
	}
	if !request("input", input, "17", "") || request("input", input, "", "") || request("input", input, "16", "") ||
		request("input", strings.Replace(input, "email_otp", "phone", 1), "17", "") || request("input", input, "17", "1") {
		t.Fatal("waiting input was not bound to the current prompt and stage")
	}
	job["status"] = "phone"
	if !request("sms-number", "", "17", "") || request("sms-number", "", "", "") {
		t.Fatal("phone input did not require the current prompt")
	}
	if !request("cancel", "", "", "") || request("cancel", "", "17", "") {
		t.Fatal("cancellation incorrectly used the prompt version")
	}
	jobs := []map[string]any{job}
	active, queued, initial := fixtureCancellationScope(jobs)
	job["restartVersion"] = "4"
	_, _, restarted := fixtureCancellationScope(jobs)
	if active != 1 || queued != 0 || initial == restarted || !request("cancel", "", "", "4") || request("cancel", "", "", "") {
		t.Fatal("cancellation did not track the pending restart")
	}
	fixtureStopJob(job)
	if _, _, version := fixtureCancellationScope(jobs); version != "empty" || request("cancel", "", "", "") {
		t.Fatal("stopped account remained active")
	}
}

func TestInsightFixtureRefreshAndCancelVersions(t *testing.T) {
	f := newInsightFixture()
	f.hold = true
	f.settings.Enabled = false
	post := func(path, body string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/account-insights"+path, strings.NewReader(body))
		w := httptest.NewRecorder()
		if !f.handle(w, r, func(w http.ResponseWriter, status int, _ any) { w.WriteHeader(status) }) {
			t.Fatal("unhandled request")
		}
		return w.Code
	}
	const refresh = `{"ids":["fixture-1"],"accountVersions":{"fixture-1":"account-fixture-1"},"authorizationRevisions":{"fixture-1":"grant-fixture-1"}}`
	for _, body := range []string{`{"ids":["fixture-1"]}`, `{"all":true,"ids":[]}`, `{"all":true,"accountVersions":{}}`,
		strings.Replace(refresh, "account-fixture-1", "stale", 1), strings.Replace(refresh, "grant-fixture-1", "stale", 1)} {
		if post("/refresh", body) != 400 || len(f.pending) != 0 {
			t.Fatal("stale or mixed selection started a query")
		}
	}
	s, _ := f.current("fixture-1")
	if !s.CanQuery || s.Automatic || s.RefreshState != "eligible" || post("/refresh", refresh) != 202 || len(f.pending) != 1 {
		t.Fatal("disabling the timer blocked an explicit refresh")
	}
	const cancel = "/queries/fixture-1/cancel"
	if post(cancel, `{}`) != 400 || post(cancel, `{"queryId":"other"}`) != 409 ||
		post(cancel, `{"queryId":"synthetic-query-1","authorizationRevision":"wrong"}`) != 409 || len(f.pending) != 1 {
		t.Fatal("invalid cancellation affected an active query")
	}
	if post(cancel, `{"queryId":"synthetic-query-1"}`) != 200 || len(f.pending) != 0 || post("/refresh", `{"all":true}`) != 202 {
		t.Fatal("current cancellation or explicit all selection was refused")
	}
}
