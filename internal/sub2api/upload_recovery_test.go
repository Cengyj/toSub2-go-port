package sub2api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestUpdatedUploadRecoversOnlyConfirmedOAuthAccount(t *testing.T) {
	const accountPath = "/api/v1/admin/accounts/734"
	row := func(status string) map[string]any {
		return map[string]any{"id": 734, "status": status, "type": "oauth", "platform": "openai", "schedulable": false}
	}
	temp := func(reason string) map[string]any {
		r := row("active")
		r["temp_unschedulable_until"] = time.Now().Add(time.Hour).Format(time.RFC3339)
		r["temp_unschedulable_reason"] = reason
		return r
	}
	wrongKind := row("error")
	wrongKind["type"] = "apikey"
	cleared := row("active")
	cleared["temp_unschedulable_until"] = nil
	for _, tc := range []struct {
		name         string
		detail       map[string]any
		clearStatus  int
		check        map[string]any
		wantRestored bool
		wantPartial  bool
	}{
		{"permanent 401 with scheduling off", row("error"), 200, nil, true, false},
		{"manual pause", row("inactive"), 0, nil, false, false},
		{"scheduling off", row("active"), 0, nil, false, false},
		{"expired", row("expired"), 0, nil, false, false},
		{"temporary full-access 401", temp("OAuth 401: unauthorized"), 200, nil, true, false},
		{"account rule 401", temp(`{"status_code":401,"scope":"account"}`), 200, nil, true, false},
		{"unrelated cooldown", temp("HTTP 429 mentions OAuth 401: expired"), 0, nil, false, false},
		{"read forbidden", nil, 0, nil, false, true},
		{"different ID", map[string]any{"id": 735, "status": "error", "platform": "openai", "type": "oauth"}, 0, nil, false, true},
		{"different type", wrongKind, 0, nil, false, true},
		{"unknown status", row("unrecognized"), 0, nil, false, true},
		{"clear forbidden", row("error"), 403, nil, false, true},
		{"lost clear receipt", row("error"), 502, row("active"), true, false},
		{"response names another account", row("error"), 201, row("error"), false, true},
		{"missing clear receipt and status inaccessible", row("error"), 502, nil, false, true},
		{"temporary 401 cleared", temp("OAuth 401: expired"), 502, cleared, true, false},
		{"temporary 401 retained", temp("OAuth 401: expired"), 502, temp("OAuth 401: expired"), false, true},
		{"temporary 401 hidden on readback", temp("OAuth 401: expired"), 502, row("active"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sequence []string
			read := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-api-key") != testScopedKey || r.URL.RawQuery != "" {
					t.Error("incorrect scope")
				}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/"+scopedImportPath:
					sequence = append(sequence, "import")
					writeUploadFixture(t, w, scopedResult("updated", 734, ""))
				case r.Method == http.MethodGet && r.URL.Path == accountPath:
					read++
					data := tc.detail
					if read == 1 {
						sequence = append(sequence, "detail")
					} else {
						sequence = append(sequence, "verify")
						data = tc.check
					}
					if data == nil {
						http.Error(w, "secret-echo", 403)
						return
					}
					writeUploadFixture(t, w, map[string]any{"code": 0, "data": data})
				case r.Method == http.MethodPost && r.URL.Path == accountPath+"/clear-error":
					sequence = append(sequence, "clear")
					if tc.clearStatus == 0 || r.ContentLength > 0 {
						t.Error("unexpected recovery or body")
						w.WriteHeader(400)
						return
					}
					w.WriteHeader(tc.clearStatus)
					id := 734
					if tc.clearStatus == 201 {
						id++
					}
					writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{"id": id, "status": "active", "secret": "secret-echo"}})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer s.Close()
			finished := 0
			c := New(Config{BaseURL: s.URL, APIKey: testScopedKey, StartGrantTransfer: func(context.Context, map[string]any) (func(error) error, error) {
				return func(err error) error {
					finished++
					if err != nil {
						t.Error("grant acceptance lost")
					}
					return nil
				}, nil
			}})
			accounts := []map[string]any{uploadFixtureAccount("one@example.test", "synthetic-one")}
			if tc.wantPartial {
				accounts = append(accounts, uploadFixtureAccount("two@example.test", "synthetic-two"))
			}
			raw, err := c.Upload(t.Context(), uploadFixturePayload(accounts...))
			result := PublicUploadResult(raw)
			want := []string{"import", "detail"}
			if tc.clearStatus > 0 {
				want = append(want, "clear")
			}
			if tc.clearStatus == 502 || tc.clearStatus == 201 {
				want = append(want, "verify")
			}
			var recoveryErr *UploadRecoveryError
			if !reflect.DeepEqual(want, sequence) || finished != 1 || (err != nil) != tc.wantPartial || errors.As(err, &recoveryErr) != tc.wantPartial || IsMutationOutcomeUnknown(err) {
				t.Fatalf("sequence=%v checkpoint=%d err=%v", sequence, finished, err)
			}
			if result["updated"] != float64(1) || !reflect.DeepEqual(result["updated_account_ids"], []int64{734}) ||
				(result["success"] == float64(0)) != tc.wantPartial || (result["recovery_unconfirmed"] == float64(1)) != tc.wantPartial ||
				(result["not_attempted"] == float64(1)) != tc.wantPartial || (result["restored"] == float64(1)) != tc.wantRestored ||
				result["failed"] != float64(0) || result["unknown"] != float64(0) || strings.Contains(SafeError(err), "secret-echo") {
				t.Fatalf("incorrect public outcome %v %v", result, err)
			}
			// A 200 clear reply omits the switch even though the pre-clear
			// detail says false. Only a verified final row can confirm it.
			wantOff := float64(0)
			if !tc.wantPartial && (tc.clearStatus == 0 || tc.clearStatus == http.StatusBadGateway) {
				wantOff = 1
			}
			if result["scheduling_on"] != float64(0) || result["scheduling_off"] != wantOff {
				t.Fatal("switch evidence did not match the final confirmed response", result)
			}
		})
	}
}

func TestUpdatedUploadCountsSwitchesSeparatelyFromClearedErrors(t *testing.T) {
	var calls []string
	next := int64(0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/accounts/")
		calls = append(calls, r.Method+" "+path)
		switch r.Method + " " + path {
		case "POST import/codex-session":
			next++
			action := "updated"
			if next == 5 {
				action = "created"
			}
			writeUploadFixture(t, w, scopedResult(action, int(next), ""))
		case "GET 1", "GET 2":
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{
				"id": next, "platform": "openai", "type": "oauth", "status": "error", "schedulable": next == 1,
			}})
		case "POST 1/clear-error", "POST 2/clear-error":
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{
				"id": next, "status": "active", "schedulable": next == 2,
			}})
		case "GET 3", "GET 4":
			var setting any = false
			if next == 4 {
				setting = "true"
			}
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{
				"id": next, "platform": "openai", "type": "oauth", "status": "active", "schedulable": setting,
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	var accounts []map[string]any
	for _, name := range []string{"one", "two", "three", "four", "five"} {
		accounts = append(accounts, uploadFixtureAccount(name+"@example.test", "synthetic-"+name))
	}
	raw, err := New(Config{BaseURL: server.URL, APIKey: testScopedKey}).Upload(t.Context(), uploadFixturePayload(accounts...))
	if err != nil {
		t.Fatal(err)
	}
	const submit = "POST import/codex-session"
	want := []string{submit, "GET 1", "POST 1/clear-error", submit, "GET 2", "POST 2/clear-error", submit, "GET 3", submit, "GET 4", submit}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("switch reporting changed the request sequence: %v", calls)
	}
	result := PublicUploadResult(raw)
	for key, count := range map[string]float64{"success": 5, "created": 1, "updated": 4, "restored": 2, "scheduling_on": 1, "scheduling_off": 2} {
		if result[key] != count {
			t.Fatalf("incorrect %s count: %v", key, result[key])
		}
	}
}
