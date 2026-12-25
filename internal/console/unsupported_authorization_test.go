package console

import (
	"net/http"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func TestUnsupportedAuthorizationCannotReuseOldGrant(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	for _, status := range []string{jobs.StatusSucceeded, "resume_available", jobs.StatusFailed} {
		job := &jobs.Job{ID: "old-account", Email: "fixture@example.invalid", Status: status, ResultSaved: true, LastAuthAutomated: true, Input: map[string]any{"password": "synthetic"}, AuthorizationMethod: "old-provider"}
		for _, row := range []map[string]any{s.publicJob(job), s.publicSelectionJob(job)} {
			if row["authorizationMethod"] != "unsupported" || row["canForceRelogin"] != true {
				t.Fatal("old identity was lost or fresh login unavailable", status)
			}
			for _, flag := range []string{"canDownload", "canRetry", "canResume", "canRegenerate", "canSetupTotp", "canResetTotp", "canAddPassword"} {
				if row[flag] != false {
					t.Fatal("old grant can still be used", flag, status)
				}
			}
		}
		if s.publicJob(job)["autoRepairEligible"] != false {
			t.Fatal("old identity admitted to automatic repair")
		}
		p := s.accountPresentation(job, jobs.TOTPListState{CompletionPending: true})
		if p.selection.CanForceRelogin || !p.selection.CanCompleteTOTP {
			t.Fatal("local factor recovery must precede fresh login")
		}
	}
}

func TestUnsupportedAuthorizationDiscoveryAndNewLogin(t *testing.T) {
	for _, batch := range []bool{false, true} {
		s, m := newMonitorTestServer(t)
		writeSafetyDocument(t, filepath.Join(s.cfg.OutputRoot, "foreign", "sub2api-import-oauth.json"), map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]string{"email": "retired@example.test", "client_id": "foreign-client"}}}})
		if err := m.SyncOutputs(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		j, ok := m.Get("foreign")
		if !ok || j.AuthorizationMethod != jobs.AuthorizationMethodUnsupported || s.publicJob(j)["canForceRelogin"] != true {
			t.Fatal("original job is not available for a new login")
		}
		other := importTOTPActionFixture(t, m, "unrelated", false)
		ids := []string{other.ID, j.ID}
		if w := frontendRequest(s, http.MethodPost, localReadPath, confirmedPrivateSelection(s, ids...), s.token); w.Code != http.StatusConflict || w.Header().Get("Content-Disposition") != "" || m.ActivitySnapshot().Queued != 0 {
			t.Fatal("mixed download admitted unsupported account", w.Code)
		}
		for _, route := range []string{"setup-2fa-batch", "reauthorize-batch"} {
			response := currentAccountRequest(s, http.MethodPost, "/api/jobs/"+route, map[string]any{"ids": ids}, "test")
			if response.Code != http.StatusConflict || m.ActivitySnapshot().Queued != 0 {
				t.Fatal("mixed request admitted", route, response.Code)
			}
		}
		path, body := "/api/jobs/foreign/relogin", map[string]any{}
		if batch {
			path = "/api/jobs/relogin-batch"
			body["ids"] = []string{j.ID}
		}
		w := currentAccountRequest(s, http.MethodPost, path, body, "test")
		current, _ := m.Get(j.ID)
		if w.Code != http.StatusOK || current.AuthorizationMethod != "chatgpt" || current.Operation != "relogin" || current.ResultSaved || current.Status != jobs.StatusQueued {
			t.Fatal("fresh login unavailable or reused old grant", w.Code)
		}
	}
}
