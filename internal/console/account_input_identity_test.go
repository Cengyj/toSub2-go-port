package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func TestAccountInputRequiresBoundActionAndWaitingRecord(t *testing.T) {
	for _, route := range []string{"action", "fields"} {
		t.Run(route, func(t *testing.T) {
			s, m := newMonitorTestServer(t)
			m.SetRunner(func(ctx context.Context, _ *jobs.Job, emit func(jobs.JobEvent)) error {
				emit(jobs.JobEvent{Stage: "email_otp", Status: jobs.StatusWaitingInput})
				<-ctx.Done()
				return ctx.Err()
			})
			defer m.Shutdown(context.Background())
			const id = "waiting-input"
			if _, err := m.Submit(jobs.Spec{ID: id, Email: "local@example.invalid"}); err != nil {
				t.Fatal(err)
			}
			m.Start()
			waitConsoleState(t, m, id, func(j *jobs.Job) bool { return j.Status == "email_otp" })
			j, _ := m.Get(id)
			before, _ := m.InputCopy(id)
			const record, operation = "X-Account-Record-Version", "X-Account-Operation-At"
			at := j.LastOperationAt.Format(time.RFC3339Nano)
			other := *j
			other.Email = "previous@example.invalid"
			post := func(headers http.Header, expectation bool) *httptest.ResponseRecorder {
				body := map[string]any{"syntheticField": "fixture"}
				if route == "action" {
					body = map[string]any{"action": "resend_email"}
				}
				if expectation {
					body["expectation"] = map[string]any{"stage": j.Status, "operationAt": at}
				}
				req := httptest.NewRequest(http.MethodPost, "/api/jobs/"+id+"/input", strings.NewReader(accountInsightJSON(t, body)))
				req.Host = "127.0.0.1"
				req.Header = headers.Clone()
				req.Header.Set("X-Console-Token", s.token)
				req.Header.Set("Content-Type", "application/json")
				res := httptest.NewRecorder()
				s.Handler().ServeHTTP(res, req)
				return res
			}
			version := j.AccountRecordVersion()
			current := promptHeaders(j)
			for _, tc := range []struct {
				name        string
				headers     http.Header
				expectation bool
				status      int
			}{
				{"same-clock-replacement", http.Header{record: {other.AccountRecordVersion()}, operation: {at}, "X-Account-Prompt-Version": {j.PromptVersion()}}, true, 409},
				{"missing-prompt", http.Header{record: {version}, operation: {at}}, true, 400},
				{"missing-expectation", current, false, 400},
				{"missing-headers", http.Header{}, true, 400},
				{"conflicting-clocks", http.Header{record: {version}, operation: {j.LastOperationAt.Add(time.Nanosecond).Format(time.RFC3339Nano)}}, true, 400},
				{"missing-time", http.Header{record: {version}}, true, 400},
				{"missing-record", http.Header{operation: {at}}, true, 400},
				{"empty-record", http.Header{record: {""}, operation: {at}}, true, 400},
				{"duplicate", http.Header{record: {version, version}, operation: {at}}, true, 400},
				{"wrong-scope", http.Header{"X-Account-Version": {j.AccountVersion()}}, true, 400},
				{"mixed-scopes", http.Header{record: {version}, operation: {at}, "X-Account-Version": {j.AccountVersion()}}, true, 400},
			} {
				if route == "fields" {
					tc.status = http.StatusBadRequest
				}
				w := post(tc.headers, tc.expectation)
				after, _ := m.InputCopy(id)
				now, _ := m.Get(id)
				if w.Code != tc.status || !reflect.DeepEqual(before, after) || now.Status != j.Status || !now.UpdatedAt.Equal(j.UpdatedAt) {
					t.Fatalf("%s: rejected selection changed state or returned HTTP %d instead of %d", tc.name, w.Code, tc.status)
				}
			}
			w := post(current, true)
			if route == "fields" {
				if w.Code != http.StatusBadRequest {
					t.Fatal("untyped input was accepted")
				}
				return
			}
			var receipt struct {
				OK  bool `json:"ok"`
				Job struct {
					ID, Status, AccountRecordVersion string
				} `json:"job"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || !receipt.OK || receipt.Job.ID != id ||
				receipt.Job.Status != "working" || receipt.Job.AccountRecordVersion != version {
				t.Fatal("current waiting input did not receive a bound receipt", w.Code)
			}
			if duplicate := post(current, true); duplicate.Code != http.StatusConflict {
				t.Fatal("repeated click reentered a closed prompt")
			}
		})
	}
}

func TestAcceptedAccountInputNeverReturnsAReplacement(t *testing.T) {
	s, m := newMonitorTestServer(t)
	defer m.Shutdown(context.Background())
	current, err := m.Submit(jobs.Spec{ID: "same", Email: "new@example.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	previous := *current
	previous.Email = "old@example.invalid"
	for _, tc := range []struct {
		name, id, version string
		at                time.Time
	}{
		{"record-changed", current.ID, previous.AccountRecordVersion(), current.LastOperationAt},
		{"operation-changed", current.ID, current.AccountRecordVersion(), current.LastOperationAt.Add(-time.Nanosecond)},
		{"removed", "gone", current.AccountRecordVersion(), current.LastOperationAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.writeAcceptedInput(w, tc.id, &jobs.InputExpectation{OperationAt: tc.at, RecordVersion: tc.version, Stage: "email_otp"})
			var receipt map[string]any
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt["ok"] != true || receipt["outcome"] != "accepted" ||
				receipt["job"] != nil || strings.Contains(w.Body.String(), current.Email) || !strings.Contains(w.Body.String(), "不要重复提交") {
				t.Fatal("accepted input was rejected, obscured, or leaked a later owner")
			}
		})
	}
}
