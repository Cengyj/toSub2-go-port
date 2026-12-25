package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"
)

// Capture the same fields as the directory at confirmation time. Tests for
// stale, malformed or absent bindings construct their requests explicitly.
func confirmedAccountRows(s *Server, ids ...string) []map[string]any {
	rows := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		j, ok := s.jobs.Get(id)
		if !ok {
			continue
		}
		rows = append(rows, map[string]any{
			"id": id, "email": j.Email, "createdAt": j.CreatedAt,
			"lastOperationAt": j.AccountOperationTime(), "canDownload": j.ResultSaved,
			"accountVersion": j.AccountVersion(),
		})
	}
	return rows
}

// currentAccountCommand builds a request from the current test directory.
// It preserves supplied bindings so stale and partial selections stay stale.
func currentAccountCommand(s *Server, method, path string, body any, token string) *http.Request {
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	route, _, _ := strings.Cut(path, "?")
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("X-Console-Token", token)
	var fields map[string]json.RawMessage
	if len(data) != 0 {
		_ = json.Unmarshal(data, &fields)
	}
	var ids []string
	_ = json.Unmarshal(fields["ids"], &ids)
	put := func(name string, value any) {
		if fields == nil || fields[name] != nil {
			return
		}
		fields[name], _ = json.Marshal(value)
		data, _ = json.Marshal(fields)
	}
	switch route {
	case "/api/sub2api/upload", "/api/cpa/upload", "/api/jobs/download-batch", "/api/jobs/export-source":
		put("accounts", confirmedAccountRows(s, ids...))
	case "/api/jobs/relogin-batch", "/api/jobs/reauthorize-batch", "/api/jobs/setup-2fa-batch", "/api/jobs/add-password-batch":
		versions := make(map[string]string, len(ids))
		for _, id := range ids {
			if j, ok := s.jobs.Get(id); ok {
				versions[id] = j.AccountVersion()
			}
		}
		put("accountVersions", versions)
	case "/api/jobs/cancel-all":
		headers.Set("X-Account-Cancellation-Version", s.jobs.PublicAccountsFiltered(nil).Cancellation.Version)
	default:
		if id, action, ok := strings.Cut(strings.TrimPrefix(route, "/api/jobs/"), "/"); ok {
			if j, found := s.jobs.Get(id); found {
				switch action {
				case "logs":
					headers.Set("X-Account-Record-Version", j.AccountRecordVersion())
				case "account-info":
					headers.Set("X-Account-Created-At", j.CreatedAt.Format(time.RFC3339Nano))
					headers.Set("X-Account-Version", j.AccountVersion())
				case "cancel", "input", "sms-number", "totp-setup":
					headers.Set("X-Account-Record-Version", j.AccountRecordVersion())
					headers.Set("X-Account-Operation-At", j.AccountOperationTime().Format(time.RFC3339Nano))
					if action == "input" {
						put("expectation", map[string]any{"stage": j.Status, "operationAt": j.AccountOperationTime()})
					}
					if (action == "input" || action == "sms-number") && j.PromptVersion() != "" {
						headers.Set("X-Account-Prompt-Version", j.PromptVersion())
					}
					if action == "cancel" && j.RestartVersion() != "" {
						headers.Set("X-Account-Restart-Version", j.RestartVersion())
					}
				case "retry", "regenerate", "relogin", "setup-2fa", "complete-2fa", "add-password":
					headers.Set("X-Account-Version", j.AccountVersion())
				}
			}
		}
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Host, r.Header = "127.0.0.1", headers
	return r
}

func currentAccountRequest(s *Server, method, path string, body any, token string) *httptest.ResponseRecorder {
	r := currentAccountCommand(s, method, path, body, token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}
