package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func frontendRequest(s *Server, method, path string, body any, token string) *httptest.ResponseRecorder {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	r.Host = "127.0.0.1"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Console-Token", token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestFrontendBatchDownloadSelectionAndFileIntegrity(t *testing.T) {
	s, m := newMonitorTestServer(t)
	for _, id := range []string{"ready", "waiting", "broken"} {
		if _, err := m.Submit(jobs.Spec{ID: id, Email: id + "@example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"ready", "broken"} {
		m.UpdateResult(id, true, "")
		if err := os.MkdirAll(filepath.Join(s.cfg.OutputRoot, id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(s.cfg.OutputRoot, "ready", "sub2api-import-oauth.json")
	data := `{"type":"sub2api-data","version":1,"accounts":[{"name":"ready","credentials":{"email":"ready@example.com","access_token":"fixture-token"}}],"proxies":[{"id":1},{"id":1}]}`
	if err := os.WriteFile(output, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	post := func(ids []string) *httptest.ResponseRecorder {
		rows := make([]map[string]any, len(ids))
		for i, id := range ids {
			if j, found := m.Get(id); found {
				rows[i] = localReadAccount(j)
			} else {
				// Echo a complete confirmation for a job removed after selection.
				ready, _ := m.Get("ready")
				rows[i] = localReadAccount(ready)
				rows[i]["id"], rows[i]["email"] = id, id+"@example.com"
			}
		}
		return frontendRequest(s, http.MethodPost, localReadPath, map[string]any{"ids": ids, "accounts": rows}, s.token)
	}
	w := post([]string{"ready", "waiting"})
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var doc struct {
		Accounts []any `json:"accounts"`
		Proxies  []any `json:"proxies"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || len(doc.Accounts) != 1 || len(doc.Proxies) != 2 {
		t.Fatalf("single export changed proxy data or returned invalid JSON: %v", err)
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "ready@example.com.json") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing private download headers")
	}
	for _, tc := range []struct {
		ids  []string
		want int
	}{{nil, 400}, {[]string{"ready", "ready"}, 400}, {[]string{"ready", "missing"}, 404}, {[]string{"waiting"}, 409}, {[]string{"ready", "broken"}, 409}} {
		w = post(tc.ids)
		if w.Code != tc.want || strings.Contains(w.Body.String(), "fixture-token") || w.Header().Get("Content-Disposition") != "" {
			t.Fatalf("partial or invalid export: status %d wanted %d", w.Code, tc.want)
		}
	}
	if err := os.WriteFile(filepath.Join(s.cfg.OutputRoot, "broken", "sub2api-import-oauth.json"), []byte(`{"accounts":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if w = post([]string{"ready", "broken"}); w.Code != 409 {
		t.Fatal("malformed export silently skipped", w.Code)
	}
	ids := make([]string, 501)
	for i := range ids {
		ids[i] = fmt.Sprint(i)
	}
	if w = post(ids); w.Code != 400 {
		t.Fatal("missing batch limit", w.Code)
	}
}

func TestFrontendSourceExportUsesSecureCredentialsAndRejectsMissingSecrets(t *testing.T) {
	s, m := newMonitorTestServer(t)
	vault := credentials.NewMemoryStore()
	m.SetCredentialStore(vault)
	j, err := m.Submit(jobs.Spec{ID: "source", Email: "source@example.com", Input: map[string]any{
		"password": "Old-password9!", "totpSecret": "JBSWY3DPEHPK3PXP", "mailApiUrl": "https://mail.example/messages", "mailRequestMethod": "POST", "mailRequestBody": "fixture-mail-body",
	}})
	if err != nil {
		t.Fatal(err)
	}
	// Source export describes the current saved profile, including its mail
	// configuration. Running Input is deliberately stale and is not a fallback.
	if err := vault.Save(j.Email, credentials.Credentials{Password: "New-password9!", TOTPSecret: "GEZDGNBVGY3TQOJQ", MailAPIURL: "https://mail.example/messages", MailMethod: "POST", MailBody: "fixture-mail-body"}); err != nil {
		t.Fatal(err)
	}
	post := func(ids []string) *httptest.ResponseRecorder {
		return frontendRequest(s, http.MethodPost, "/api/jobs/export-source", confirmedPrivateSelection(s, ids...), s.token)
	}
	w := post([]string{j.ID})
	want := "\ufeffsource@example.com----New-password9!----fixture-mail-body----GEZDGNBVGY3TQOJQ\n"
	if w.Code != 200 || w.Body.String() != want || !strings.Contains(w.Header().Get("Content-Disposition"), "1-accounts.txt") {
		t.Fatal("source export failed to preserve the latest private credentials")
	}
	for _, ids := range [][]string{nil, {j.ID, j.ID}, {j.ID, "missing"}} {
		if w := post(ids); w.Code == 200 || strings.Contains(w.Body.String(), "New-password9!") {
			t.Fatal("invalid selection produced partial source output")
		}
	}
	if err := vault.Save(j.Email, credentials.Credentials{TOTPSecret: "GEZDGNBVGY3TQOJQ", MailAPIURL: "https://mail.example/messages", MailMethod: "POST", MailBody: "fixture-mail-body"}); err != nil {
		t.Fatal(err)
	}
	m.ConsumeInput(j.ID, "password")
	w = post([]string{j.ID})
	if w.Code != 409 || w.Header().Get("Content-Disposition") != "" {
		t.Fatal("missing stored password silently omitted from export", w.Code)
	}
	if err := vault.Save(j.Email, credentials.Credentials{Password: "Known-password9!", MailAPIURL: "https://mail.example/messages", MailMethod: "POST", MailBody: "fixture-mail-body"}); err != nil {
		t.Fatal(err)
	}
	m.ConsumeInput(j.ID, "totpSecret")
	if w := post([]string{j.ID}); w.Code != 409 {
		t.Fatal("missing stored TOTP silently omitted from export", w.Code)
	}
}

func TestFrontendSourceExportRequiresPOSTForMailBody(t *testing.T) {
	for _, method := range []string{"", "GET", "POST"} {
		for _, password := range []string{"", "Synthetic-password9!"} {
			name := method
			if name == "" {
				name = "legacy-no-method"
			}
			if password != "" {
				name += "-password"
			}
			t.Run(name, func(t *testing.T) {
				s, m := newMonitorTestServer(t)
				vault := credentials.NewMemoryStore()
				m.SetCredentialStore(vault)
				input := map[string]any{"mailApiUrl": "https://mail.example/messages", "mailRequestBody": "synthetic-original-mail-body", "totpSecret": "JBSWY3DPEHPK3PXP", "password": password}
				if method != "" {
					input["mailRequestMethod"] = method
				}
				j, err := m.Submit(jobs.Spec{ID: "mail-source", Email: "source@example.com", Input: input})
				if err != nil {
					t.Fatal(err)
				}
				if err := vault.Save(j.Email, credentials.Credentials{Password: password, TOTPSecret: "JBSWY3DPEHPK3PXP", MailAPIURL: "https://mail.example/messages", MailMethod: method, MailBody: "synthetic-original-mail-body"}); err != nil {
					t.Fatal(err)
				}
				w := frontendRequest(s, http.MethodPost, "/api/jobs/export-source", confirmedPrivateSelection(s, j.ID), s.token)
				if method != http.MethodPost {
					if w.Code != http.StatusConflict || w.Header().Get("Content-Disposition") != "" || strings.Contains(w.Body.String(), "synthetic-original-mail-body") {
						t.Fatalf("incomplete or contradictory mail settings allowed export, HTTP %d", w.Code)
					}
					return
				}
				parts := []string{j.Email}
				if password != "" {
					parts = append(parts, password)
				}
				parts = append(parts, "synthetic-original-mail-body", "JBSWY3DPEHPK3PXP")
				want := "\ufeff" + strings.Join(parts, "----") + "\n"
				if w.Code != http.StatusOK || w.Body.String() != want {
					t.Fatalf("source export discarded the POST mail body, HTTP %d", w.Code)
				}
			})
		}
	}
}

func TestFrontendTOTPSecretIsDedicatedAuthenticatedAndTransient(t *testing.T) {
	s, m := newMonitorTestServer(t)
	j, err := m.Submit(jobs.Spec{ID: "totp", Email: "totp@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	seed, uri := "JBSWY3DPEHPK3PXP", "otpauth://totp/fixture?secret=JBSWY3DPEHPK3PXP"
	m.UpdateTOTPSetup(j.ID, seed, uri, "", false)
	m.Emit(jobs.JobEvent{JobID: j.ID, Stage: "totp_setup_otp", Status: jobs.StatusWaitingInput})
	path := "/api/jobs/" + j.ID + "/totp-setup"
	if w := frontendRequest(s, "GET", path, nil, ""); w.Code != 403 || strings.Contains(w.Body.String(), seed) {
		t.Fatal("unauthenticated TOTP response")
	}
	if w := frontendRequest(s, "GET", path, nil, "test"); w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), seed) {
		t.Fatal("unbound operation returned private setup data")
	}
	w := currentAccountRequest(s, "GET", path, nil, "test")
	var result map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != 200 || result["secret"] != seed || result["uri"] != uri || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("React TOTP response contract failed")
	}
	for _, path := range []string{"/api/jobs", "/api/jobs/" + j.ID, "/api/jobs/" + j.ID + "/logs"} {
		if w := currentAccountRequest(s, "GET", path, nil, "test"); w.Code != 200 || strings.Contains(w.Body.String(), seed) || strings.Contains(w.Body.String(), "otpauth:") {
			t.Fatal("private setup secret leaked to public job response")
		}
	}
	m.Emit(jobs.JobEvent{JobID: j.ID, Status: jobs.StatusSucceeded})
	if w := currentAccountRequest(s, "GET", path, nil, "test"); w.Code != 404 {
		t.Fatal("setup secret available outside the enrollment prompt")
	}
}

func TestFrontendReauthorizeRejectsMixedBusySelectionBeforeQueueing(t *testing.T) {
	s, m := newMonitorTestServer(t)
	for _, id := range []string{"failed", "busy"} {
		_, err := m.Submit(jobs.Spec{ID: id, Email: id + "@example.com"})
		if err != nil {
			t.Fatal(err)
		}
	}
	m.Cancel("failed")
	m.Emit(jobs.JobEvent{JobID: "failed", Status: jobs.StatusFailed})
	w := currentAccountRequest(s, "POST", "/api/jobs/reauthorize-batch", map[string]any{"ids": []string{"failed", "busy"}}, "test")
	failed, _ := m.Get("failed")
	if w.Code != 409 || failed.Status != jobs.StatusFailed {
		t.Fatal("mixed reauthorization mutated eligible job before rejecting selection")
	}
	w = currentAccountRequest(s, "POST", "/api/jobs/relogin-batch", map[string]any{"ids": []string{"failed", "busy"}}, "test")
	var doc map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &doc)
	if w.Code != 200 || doc["queued"] != float64(1) || doc["skipped"] != float64(1) {
		t.Fatal("relogin must keep React skip semantics", w.Code)
	}
}

func TestFrontendMonitorConfigurationAndResultFields(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != fixtureScopedKey {
			t.Error("monitor did not use configured admin key")
		}
		writeScopedList(w, scopedErrorAccount(1, "absent@example.com"))
	}))
	defer remote.Close()
	w := applyTestSub2Connection(t, s, map[string]any{
		"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []string{"7"}, "codexFingerprintMode": "full",
	})
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), fixtureScopedKey) {
		t.Fatal("connection update failed or exposed credentials", w.Code)
	}
	body := pipelinePoolPolicyBody(t, s, "sub2api", true)
	automation := body["automationPolicy"].(poolAutomationPolicy)
	automation.AutoReloginEnabled = true
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.IntervalMinutes = 5
	body["automationPolicy"], body["inventoryPolicy"] = automation, policy
	view := applyPoolV3(t, s, body)
	if !view.Enabled || view.InventoryPolicies["sub2api"].IntervalMinutes != 5 || !view.AutomationPolicies["sub2api"].AutoReloginEnabled {
		t.Fatal("monitor save did not return the selected policy")
	}
	check, verify := poolCheckFromPage(t, s)
	w = frontendRequest(s, http.MethodPost, "/api/pool-monitor/check", check, s.token)
	var state struct {
		Running, Configured bool
		Pipeline            struct {
			FinishedAt, RepairCapability string
			RepairSummary                map[string]int
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || w.Code != http.StatusOK {
		t.Fatal("complete scoped inspection failed", w.Code, err)
	}
	verify(w)
	summary := state.Pipeline.RepairSummary
	if summary["checked"] != 1 || summary["ineligible"] != 1 || summary["started"] != 0 || state.Pipeline.RepairCapability != poolRepairCapabilitySub2 {
		t.Fatal("an incomplete scoped identity must be reported as ineligible", summary)
	}
	for _, key := range []string{"started", "excludedPlan", "failed", "ineligible", "missing", "busy", "cooldown"} {
		if _, ok := summary[key]; !ok {
			t.Fatalf("missing monitor summary %s", key)
		}
	}
	if !state.Configured || state.Pipeline.FinishedAt == "" || state.Running || strings.Contains(w.Body.String(), fixtureScopedKey) || strings.Contains(w.Body.String(), "fixture-remote-secret") {
		t.Fatal("monitor response leaked credentials or lost status")
	}
	if got := s.monitor.Configuration(); got.CodexFingerprintMode != "full" || len(got.GroupIDs) != 1 || got.GroupIDs[0] != 7 {
		t.Fatal("React monitor configuration ignored")
	}
}
