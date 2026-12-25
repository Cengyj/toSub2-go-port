package console

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/jobs"
)

func TestManualProbeAPIAccountVersionBindsOnlyCurrentReadsAndStarts(t *testing.T) {
	s, calls := qualityAPIFixture(t, nil)
	j, err := s.jobs.Submit(jobs.Spec{ID: "normal-10", Email: "first@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	other := *j
	other.Email = "second@example.test"
	current, replaced := j.AccountVersion(), other.AccountVersion()
	const path = "/api/account-quality/manual"
	const read = path + "?id=normal-10"
	w := accountInsightAPIRequest(s, http.MethodGet, read+"&accountVersion="+current, "")
	var idle application.ManualProbeRecord
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &idle) != nil || idle.AuthorizationRevision == "" || current == replaced {
		t.Fatal("initial read did not provide a usable control")
	}
	revision := idle.AuthorizationRevision
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"", 400},
		{"&authorizationRevision=" + revision, 400},
		{"&requestId=", 400},
		{"&requestId=unseen-request", 400},
		{"&requestId=unseen-request&authorizationRevision=" + revision, 200},
		{"&accountVersion=" + current + "&authorizationRevision=", 400},
		{"&accountVersion=" + current, 200},
		{"&accountVersion=" + current + "&authorizationRevision=" + revision, 200},
		{"&accountVersion=" + replaced + "&authorizationRevision=" + revision, 409},
		{"&accountVersion=" + current + "&authorizationRevision=other", 409},
		{"&accountVersion=", 400},
		{"&accountVersion=%20a", 400},
		{"&accountVersion=" + strings.Repeat("a", 257), 400},
		{"&accountVersion=a&accountVersion=a", 400},
		{"&accountVersion=a&requestId=manual-original", 400},
	} {
		w = accountInsightAPIRequest(s, http.MethodGet, read+tc.query, "")
		if w.Code != tc.want {
			t.Errorf("manual read %s returned %d, want %d", tc.query, w.Code, tc.want)
		}
		if tc.want == 200 && w.Code == 200 {
			var row map[string]any
			if json.Unmarshal(w.Body.Bytes(), &row) != nil || row["state"] != "idle" || row["accountVersion"] != current || row["authorizationRevision"] != revision {
				t.Error("current manual read did not confirm both versions")
			}
		}
	}
	const start = `{"id":"normal-10","requestId":"manual-original","task":"pelican-svg"`
	for _, tc := range []struct {
		body string
		want int
	}{
		{start + `}`, 400},
		{start + `,"authorizationRevision":"` + revision + `"}`, 400},
		{start + `,"accountVersion":"` + replaced + `","authorizationRevision":"` + revision + `"}`, 409},
		{start + `,"accountVersion":"` + current + `","authorizationRevision":"old"}`, 409},
		{start + `,"accountVersion":"` + current + `"}`, 400},
		{start + `,"accountVersion":null,"authorizationRevision":"old"}`, 400},
		{start + `,"accountVersion":"","authorizationRevision":"old"}`, 400},
		{start + `,"accountVersion":"a","accountVersion":"a","authorizationRevision":"old"}`, 400},
		{strings.Replace(start, "normal-10", "credential:normal-10", 1) + `,"accountVersion":"a","authorizationRevision":"old"}`, 400},
	} {
		w = accountInsightAPIRequest(s, http.MethodPost, path, tc.body)
		if w.Code != tc.want {
			t.Errorf("manual admission status %d, want %d", w.Code, tc.want)
		}
	}
	w = accountInsightAPIRequest(s, http.MethodPost, path+"/cancel", `{"id":"normal-10","requestId":"manual-original","accountVersion":"a","authorizationRevision":"old"}`)
	if w.Code != 400 || calls.Load() != 0 || s.quality.Activity() != 0 || s.quality.ManualProbe(j.ID).RequestID != "" {
		t.Fatal("current selection leaked into receipt actions or admitted a request")
	}
}

func TestManualQualityAPIReadsAreIdleAndExplicitActionsAreValidated(t *testing.T) {
	s, calls := qualityAPIFixture(t, nil)
	j, err := s.jobs.Submit(jobs.Spec{ID: "normal-10", Email: "manual-idle@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	w := accountInsightAPIRequest(s, http.MethodGet, "/api/account-quality/manual?id=normal-10&accountVersion="+j.AccountVersion(), "")
	var idle application.ManualProbeRecord
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &idle) != nil || idle.State != "idle" || idle.Task != "pelican-svg" || calls.Load() != 0 {
		t.Fatal("manual read initiated a probe or lost the idle contract")
	}
	start := func(id, task string, includePrompt bool) string {
		body := map[string]any{
			"id": id, "requestId": "manual-api-01", "task": task,
			"accountVersion": j.AccountVersion(), "authorizationRevision": idle.AuthorizationRevision,
		}
		if includePrompt {
			body["prompt"] = "arbitrary"
		}
		return accountInsightJSON(t, body)
	}
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/api/account-quality/manual", `{"id":"normal-10","requestId":"manual-api-01","task":"pelican-svg"}`, 400},
		{"/api/account-quality/manual", start("normal-10", "pelican-svg", true), 400},
		{"/api/account-quality/manual", start("normal-10", "arbitrary", false), 400},
		{"/api/account-quality/manual", start("../escape", "pelican-svg", false), 400},
		{"/api/account-quality/manual/cancel", `{"id":"normal-10","requestId":"not-running","task":"","authorizationRevision":"r1"}`, 400},
		{"/api/account-quality/manual/cancel", `{"id":"normal-10","requestId":"not-running","accountVersion":"v","authorizationRevision":"r1"}`, 400},
		{"/api/account-quality/manual/cancel", `{"id":"normal-10","requestId":"not-running"}`, 400},
		{"/api/account-quality/manual/cancel", `{"id":"normal-10","requestId":"not-running","authorizationRevision":"` + idle.AuthorizationRevision + `"}`, 409},
	} {
		w = accountInsightAPIRequest(s, http.MethodPost, tc.path, tc.body)
		if w.Code != tc.status {
			t.Fatalf("invalid manual action status=%d want=%d", w.Code, tc.status)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("manual routes invoked automatic quality runner")
	}
}
