package console

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

func TestBatchImportKeepsTimeShapedPasswordsAndPostBodies(t *testing.T) {
	const email = "expiry@example.test"
	const factor = "JBSWY3DPEHPK3PXP"
	const address = "https://mail.example.test/messages"
	for _, tc := range []struct {
		name, fields, format, password, totp, mail, body string
	}{
		{"password", "16.30", "", "16.30", "", "", ""},
		{"password-factor", "16:30----" + factor, "account", "16:30", factor, "", ""},
		{"post-body", "fixture-password----" + factor + "----16.30", "mail-post", "fixture-password", factor, "", "16.30"},
		{"totp-url", "fixture-password----" + factor + "----" + address, "", "fixture-password", factor, address, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries, err := parseBatchEntries(email+"----"+tc.fields, "", nil, tc.format)
			if err != nil || len(entries) != 1 {
				t.Fatalf("parse failed: %v", err)
			}
			in := entries[0].Input
			for _, field := range []string{"manualExpiresAt", "rotationAt", "planDegraded"} {
				if _, present := in[field]; present {
					t.Fatal("import supplied a display field", field)
				}
			}
			for key, want := range map[string]string{"password": tc.password, "totpSecret": tc.totp, "mailApiUrl": tc.mail, "mailRequestBody": tc.body} {
				if got, _ := in[key].(string); got != want {
					t.Errorf("incorrect %s", key)
				}
			}
		})
	}
}

func TestBatchImportRejectsLegacyExpiryBeforeWritingAnyRow(t *testing.T) {
	s, m := newMonitorTestServer(t)
	const factor = "JBSWY3DPEHPK3PXP"
	for _, tc := range []struct{ name, format, fields string }{
		{"short", "", "private-canary----" + factor + "----16.30"},
		{"month-day", "auto", "private-canary----" + factor + "----7-18 08:00"},
		{"single-hour", "account", "private-canary----" + factor + "----7-18 8:00"},
		{"full-date", "", "private-canary----" + factor + "----2026-10-20 16:30"},
		{"absolute", "", "private-canary----" + factor + "----2030-10-20T16:30:00+08:00"},
		{"utc", "", "private-canary----" + factor + "----2030-10-20T08:30:00Z"},
		{"no-password", "", "----" + factor + "----16:30"},
		{"empty-totp", "", "private-canary--------16.30"},
		{"empty-totp-month-day", "", "private-canary--------7-18 8:00"},
		{"mail-url", "", "private-canary----https://mail.example.test/messages----" + factor + "----16.30"},
		{"mail-url-trailing-hyphen", "", "https://mail.example.test/messages----private-canary-----" + factor + "----16.30"},
		{"embedded-separator-trailing-hyphen", "account", "private-canary----middle-----" + factor + "----16:30"},
		{"base32-password", "", "ABCDEFGHIJKLMNOP----" + factor + "----16.30"},
		{"post-mail", "mail-post", "private-canary----fixture-body----" + factor + "----16.30"},
		{"auto-post-mail", "", "private-canary----mailbox=synthetic----" + factor + "----7-18 8:00"},
		{"invalid-totp", "", "private-canary----invalid-key----16.30"},
		{"invalid-hour", "", "private-canary----" + factor + "----25.30"},
		{"invalid-calendar", "", "private-canary----" + factor + "----2026-02-30 16:30"},
		{"partial-date", "", "private-canary----" + factor + "----7-18"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{
				"text":         "valid@example.test\ninvalid@example.test----" + tc.fields,
				"importFormat": tc.format, "timeZone": "Asia/Shanghai",
			}
			w := frontendRequest(s, http.MethodPost, "/api/jobs/batch", body, "test")
			message := w.Body.String()
			if w.Code != http.StatusBadRequest || len(m.List()) != 0 || !strings.Contains(message, "第2行") ||
				!strings.Contains(message, "轮转") || strings.Contains(message, "private-canary") || strings.Contains(message, factor) {
				t.Fatal("legacy expiry did not safely reject the whole batch with guidance", w.Code)
			}
		})
	}
}

func TestBatchImportRejectsPlanMetadataInStructuredRequests(t *testing.T) {
	s, m := newMonitorTestServer(t)
	const email = "synthetic@example.test"
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"manualExpiresAt", "2030-01-02T03:04:05Z"}, {"manualExpiresAt", ""},
		{"MANUAL_EXPIRES_AT", nil}, {"manual-expires-at", "private-canary"},
		{"expiresAt", "2030-01-02T03:04:05Z"}, {"subscriptionExpiresAt", ""},
		{"rotationAt", "2030-01-02T03:04:05Z"}, {"rotationAt", ""}, {"ROTATION_AT", nil},
		{"planDegraded", true}, {"planDegraded", false}, {"plan_degraded", nil},
	} {
		fields := map[string]any{tc.key: tc.value}
		if entries, err := parseBatchEntries(email, "", fields, ""); err == nil || len(entries) != 0 {
			t.Fatal("shared input accepted local display fields", tc.key)
		}
		for _, request := range []struct {
			path string
			body map[string]any
		}{
			{"/api/jobs", map[string]any{"email": email, tc.key: tc.value}},
			{"/api/jobs", map[string]any{"email": email, "input": fields}},
			{"/api/jobs/batch", map[string]any{"text": email, tc.key: tc.value}},
			{"/api/jobs/batch", map[string]any{"text": email, "input": fields}},
			{"/api/jobs/batch", map[string]any{"emails": []string{email}, "input": fields}},
			{"/api/jobs/batch", map[string]any{"email": email, "input": fields}},
			{"/api/jobs/batch", map[string]any{"jobs": []any{map[string]any{"email": "first@example.test"}, map[string]any{"email": email, "input": fields}}}},
			{"/api/jobs/batch", map[string]any{"jobs": []any{map[string]any{"email": "first@example.test"}, map[string]any{"email": email, tc.key: tc.value}}}},
		} {
			w := frontendRequest(s, http.MethodPost, request.path, request.body, "test")
			if w.Code != http.StatusBadRequest || len(m.List()) != 0 || !strings.Contains(w.Body.String(), "套餐旁") || strings.Contains(w.Body.String(), "private-canary") {
				t.Fatal("structured request did not safely reject display fields", request.path, tc.key, w.Code)
			}
		}
	}
}

func TestBatchReimportPreservesLocalPlanMetadata(t *testing.T) {
	s, m := newMonitorTestServer(t)
	vault := credentials.NewMemoryStore()
	m.SetCredentialStore(vault)
	const email = "existing@example.test"
	const path = "/api/jobs/batch"
	w := frontendRequest(s, http.MethodPost, path, map[string]any{"text": email}, "test")
	var receipt batchImportResult
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Created != 1 || len(receipt.Jobs) != 1 || len(m.List()) != 1 {
		t.Fatal("initial import failed", w.Code)
	}
	job := m.List()[0]
	want := initialRotationForRow(t, receipt.Jobs[0], "account")
	if receipt.Jobs[0]["rotationAt"] != want || job.RotationAt != want || job.ManualExpiresAt != "" || job.Attempts != 0 {
		t.Fatal("batch creation did not store and return the five-hour default independently of expiry")
	}
	expires := time.Date(2030, 7, 18, 8, 0, 0, 0, time.UTC)
	if _, err := m.SetManualExpiryContext(t.Context(), job.ID, &expires); err != nil {
		t.Fatal(err)
	}
	rotation := expires.Add(-6 * time.Hour)
	if _, err := m.SetRotationChecked(t.Context(), job.ID, &rotation, jobs.RotationSelection{
		ID: job.ID, Email: email, CreatedAt: job.CreatedAt, RotationAt: job.RotationAt,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetPlanDegradedChecked(t.Context(), job.ID, true, jobs.PlanDegradationSelection{
		ID: job.ID, Email: email, CreatedAt: job.CreatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		text   string
		status int
	}{
		{email + "----synthetic-profile", http.StatusCreated},
		{email, http.StatusCreated},
		{email + "----rejected-profile--------16.30", http.StatusBadRequest},
	} {
		w := frontendRequest(s, http.MethodPost, path, map[string]any{"text": tc.text}, "test")
		current, ok := m.Get(job.ID)
		if w.Code != tc.status || len(m.List()) != 1 || !ok || current.ManualExpiresAt != expires.Format(time.RFC3339) ||
			current.RotationAt != rotation.Format(time.RFC3339) || !current.PlanDegraded || current.Status != jobs.StatusImported || current.Attempts != 0 {
			t.Fatal("reimport changed saved labels or started an operation", w.Code)
		}
		saved, err := vault.Load(email)
		if err != nil || saved.Password != "synthetic-profile" {
			t.Fatal("bare email or legacy suffix changed the saved profile")
		}
	}
	account := trashIdentityFixture(job)
	account["rotationAt"] = rotation.Format(time.RFC3339)
	w = frontendRequest(s, http.MethodPost, "/api/jobs/"+job.ID+"/rotation", map[string]any{"account": account, "rotationAt": ""}, s.token)
	if w.Code != http.StatusOK {
		t.Fatal("could not select long-term use", w.Code)
	}
	w = frontendRequest(s, http.MethodPost, path, map[string]any{"text": email + "----updated-profile"}, s.token)
	var repeated batchImportResult
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &repeated) != nil || repeated.Created != 0 ||
		repeated.Updated != 1 || len(repeated.Jobs) != 1 || repeated.Jobs[0]["id"] != job.ID ||
		repeated.Jobs[0]["rotationAt"] != "" || repeated.Jobs[0]["manualExpiresAt"] != expires.Format(time.RFC3339) ||
		repeated.Jobs[0]["planDegraded"] != true {
		t.Fatal("repeat import lost an explicit long-term choice or changed independent metadata", w.Code)
	}
}
