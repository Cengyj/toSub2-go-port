package console

import (
	"bytes"
	"encoding/json"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

// Anchor the expected reminder to the returned record, independent of the
// test machine's clock and the production default helper.
func initialRotationForRow(t *testing.T, row map[string]any, kind string) string {
	t.Helper()
	timestamp := "createdAt"
	if kind == "credential" {
		timestamp = "importedAt"
	}
	raw, _ := row[timestamp].(string)
	start, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || start.IsZero() {
		t.Fatalf("missing or invalid %s in new record", timestamp)
	}
	return start.UTC().Add(5 * time.Hour).Format(time.RFC3339Nano)
}

func TestPlanRotationHTTPNewAccountStartsAtFiveHours(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	w := frontendRequest(s, http.MethodPost, "/api/jobs", map[string]any{"email": "rotation-new@example.test"}, s.token)
	var receipt struct {
		Created bool           `json:"created"`
		Job     map[string]any `json:"job"`
	}
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || !receipt.Created {
		t.Fatal("single account creation failed", w.Code)
	}
	job := receipt.Job
	if job["rotationAt"] != initialRotationForRow(t, job, "account") || job["manualExpiresAt"] != "" || job["expiresAt"] != "" {
		t.Fatal("new account did not receive a five-hour reminder independent of expiry")
	}
}

func TestPlanRotationHTTPCredentialImportDefaultsOnce(t *testing.T) {
	s := newManualInventoryTestServer(t)
	importItem := func(batchID, status string) map[string]any {
		t.Helper()
		var form bytes.Buffer
		writer := multipart.NewWriter(&form)
		if err := writer.WriteField("operationId", batchID); err != nil {
			t.Fatal(err)
		}
		file, err := writer.CreateFormFile("files", "fixture.json")
		if err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(file).Encode(credentialObservationDocument("rotation")); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/inventory/imports", &form)
		request.Host = "127.0.0.1"
		request.Header.Set("Content-Type", writer.FormDataContentType())
		request.Header.Set("X-Console-Token", s.token)
		result := httptest.NewRecorder()
		s.Handler().ServeHTTP(result, request)
		var batch inventory.Batch
		if result.Code != http.StatusOK || json.Unmarshal(result.Body.Bytes(), &batch) != nil ||
			len(batch.Results) != 1 || batch.Results[0].Status != status || batch.Results[0].ID == "" {
			t.Fatal("credential import did not report the expected outcome", status, result.Code)
		}
		w := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+batch.Results[0].ID, nil, s.token)
		var row map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &row) != nil || row["id"] != batch.Results[0].ID {
			t.Fatal("credential readback failed", w.Code)
		}
		return row
	}
	row := importItem("rotation-new", "saved")
	if row["rotationAt"] != initialRotationForRow(t, row, "credential") || row["manualExpiresAt"] != "" || row["expiresAt"] != "2099-01-01T00:00:00Z" {
		t.Fatal("first import mixed its five-hour default with a manual or token expiry")
	}
	for _, tc := range []struct{ batch, value string }{
		{"rotation-custom", "2030-02-12T04:14:05Z"}, {"rotation-long-term", ""},
	} {
		w := frontendRequest(s, http.MethodPost, "/api/inventory/items/"+row["id"].(string)+"/rotation", map[string]any{
			"revision": row["revision"], "generation": row["generation"], "rotationAt": tc.value,
		}, s.token)
		if w.Code != http.StatusOK {
			t.Fatal("could not edit credential reminder", w.Code)
		}
		again := importItem(tc.batch, "duplicate")
		if again["id"] != row["id"] || again["importedAt"] != row["importedAt"] || again["rotationAt"] != tc.value ||
			again["manualExpiresAt"] != "" || again["expiresAt"] != row["expiresAt"] {
			t.Fatal("repeat import changed the selected reminder or token expiry")
		}
		row = again
	}
}

func TestPlanRotationHTTPSeparatesReminderExpiryAndSameIDRows(t *testing.T) {
	s, item, _, job := directoryFixture(t)
	accountPath := "/api/jobs/" + job.ID
	itemPath := "/api/inventory/items/" + item.ID
	post := func(path string, body any, status int) map[string]any {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, path, body, s.token)
		var result map[string]any
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s returned HTTP %d, want %d with a non-cacheable receipt", path, w.Code, status)
		}
		for _, forbidden := range []string{"directory-private-login-secret", "synthetic-access-", "synthetic-refresh-"} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatal("display edit exposed private data")
			}
		}
		return result
	}
	checkRows := func(accountRotation, accountExpiry, itemRotation, itemExpiry string) {
		t.Helper()
		data := readDirectory(t, s, http.MethodGet, "/api/account-directory", nil)
		rows := accountSelectionRows(t, data, "items")
		if len(rows) != 4 {
			t.Fatal("display edits changed the directory size")
		}
		for _, row := range rows {
			kind := row["type"].(string)
			subject := row[kind].(map[string]any)
			wantRotation, wantExpiry := initialRotationForRow(t, subject, kind), ""
			switch row["id"] {
			case "account:" + job.ID:
				wantRotation, wantExpiry = accountRotation, accountExpiry
				if subject["accountVersion"] != job.AccountVersion() || subject["expiresAt"] != wantExpiry ||
					subject["queryUpdatedAt"] != job.QueryUpdatedAt().Format(time.RFC3339Nano) {
					t.Fatal("rotation changed an account operation or effective expiry")
				}
			case "credential:" + item.ID:
				wantRotation, wantExpiry = itemRotation, itemExpiry
				if subject["generation"] != float64(item.Generation) {
					t.Fatal("rotation changed the grant generation")
				}
			}
			if subject["rotationAt"] != wantRotation || subject["manualExpiresAt"] != wantExpiry ||
				subject["planDegraded"] != false {
				t.Fatal("directory display fields missing, mixed or assigned to another record")
			}
		}
	}

	accountDefault := job.CreatedAt.UTC().Add(5 * time.Hour).Format(time.RFC3339Nano)
	itemDefault := item.ImportedAt.UTC().Add(5 * time.Hour).Format(time.RFC3339Nano)
	checkRows(accountDefault, "", itemDefault, "")
	const accountTime = "2030-01-02T02:15:00Z"
	const itemTime = "2031-07-05T00:12:00.123456789Z"
	const expiry = "2035-07-18T04:00:00Z"
	account := trashIdentityFixture(job)
	account["rotationAt"] = accountDefault
	body := map[string]any{"account": account, "rotationAt": "2030-01-02 10:15:00", "timeZone": "Asia/Shanghai"}
	expiryAccount := expiryAccountFixture(job)
	saved := post(accountPath+"/expiration", map[string]any{"account": expiryAccount, "expiresAt": expiry}, http.StatusOK)["job"].(map[string]any)
	if saved["rotationAt"] != accountDefault {
		t.Fatal("right-side deadline changed the initial reminder")
	}
	saved = post(accountPath+"/rotation", body, http.StatusOK)["job"].(map[string]any)
	if saved["rotationAt"] != accountTime || saved["manualExpiresAt"] != expiry || saved["expiresAtSource"] != "manual" {
		t.Fatal("rotation failed timezone conversion or changed the manual override")
	}
	conflict := post(accountPath+"/rotation", body, http.StatusConflict)
	if conflict["code"] != "ACCOUNT_SELECTION_CHANGED" || conflict["uncertain"] != false || conflict["job"] != nil {
		t.Fatal("stale same-value account write did not require a fresh selection")
	}
	checkRows(accountTime, expiry, itemDefault, "")

	itemBody := map[string]any{"revision": item.Revision, "generation": item.Generation, "rotationAt": "2031-07-05T08:12:00.123456789+08:00"}
	saved = post(itemPath+"/rotation", itemBody, http.StatusOK)["item"].(map[string]any)
	if saved["rotationAt"] != itemTime || saved["manualExpiresAt"] != "" || saved["revision"] != float64(item.Revision+1) {
		t.Fatal("credential rotation lost precision, changed expiry or omitted a version bump")
	}
	if post(itemPath+"/rotation", itemBody, http.StatusConflict)["code"] != "query_superseded" {
		t.Fatal("stale credential write did not require a fresh version")
	}
	saved = post(itemPath+"/expiration", map[string]any{"expiresAt": expiry, "revision": item.Revision + 1, "generation": item.Generation}, http.StatusOK)["item"].(map[string]any)
	if saved["rotationAt"] != itemTime || saved["manualExpiresAt"] != expiry {
		t.Fatal("credential expiry overwrote rotation")
	}
	checkRows(accountTime, expiry, itemTime, expiry)
	post(itemPath+"/expiration", map[string]any{"expiresAt": "", "rotationAt": accountTime, "revision": item.Revision + 2, "generation": item.Generation}, http.StatusBadRequest)
	checkRows(accountTime, expiry, itemTime, expiry)

	// An equivalent explicit offset is the same original reminder.
	account["rotationAt"] = "2030-01-02T10:15:00+08:00"
	post(accountPath+"/rotation", map[string]any{"account": account, "rotationAt": ""}, http.StatusOK)
	checkRows("", expiry, itemTime, expiry)
	itemBody["revision"], itemBody["rotationAt"] = item.Revision+2, ""
	post(itemPath+"/rotation", itemBody, http.StatusOK)
	checkRows("", expiry, "", expiry)
	current, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || !current.ExpiresAt.Equal(item.ExpiresAt) || current.SubscriptionExpiresAt != item.SubscriptionExpiresAt {
		t.Fatal("rotation or manual expiry changed a token or subscription expiry", err)
	}
}

func TestPlanRotationHTTPRejectsIncompleteMixedOrStaleEdits(t *testing.T) {
	s, item, _, job := directoryFixture(t)
	accountPath := "/api/jobs/" + job.ID + "/rotation"
	itemPath := "/api/inventory/items/" + item.ID + "/rotation"
	account := trashIdentityFixture(job)
	account["rotationAt"] = job.RotationAt
	const desired = "2031-08-13T10:05:06Z"
	accountBody := map[string]any{"account": account, "rotationAt": desired}
	itemBody := map[string]any{"revision": item.Revision, "generation": item.Generation, "rotationAt": desired}
	reject := func(path string, body any, status int) {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, path, body, s.token)
		if w.Code != status || strings.Contains(w.Body.String(), "@") || strings.Contains(w.Body.String(), "private-canary") {
			t.Fatalf("%s returned HTTP %d, want %d without echoing input", path, w.Code, status)
		}
		if strings.Contains(w.Body.String(), "到期时间") {
			t.Fatal("rotation validation referred to the separate expiration editor")
		}
	}
	for path, valid := range map[string]map[string]any{accountPath: accountBody, itemPath: itemBody} {
		if w := frontendRequest(s, http.MethodPost, path, valid, "wrong"); w.Code != http.StatusForbidden {
			t.Fatal("rotation bypassed console authentication", w.Code)
		}
		if w := frontendRequest(s, http.MethodGet, path, nil, s.token); w.Code < 400 {
			t.Fatal("GET permitted rotation mutation")
		}
		for key := range valid {
			body := maps.Clone(valid)
			delete(body, key)
			reject(path, body, http.StatusBadRequest)
			body[key] = nil
			reject(path, body, http.StatusBadRequest)
		}
		for _, bad := range []map[string]any{
			{"rotationAt": false}, {"rotationAt": " "}, {"rotationAt": "private-canary"}, {"RotationAt": ""},
			{"rotationAt": "2031-01-01 12:00"}, {"timeZone": nil}, {"timeZone": 8}, {"timeZone": "../private-canary"},
			{"rotationAt": "2030-03-10 02:30", "timeZone": "America/New_York"},
			{"rotationAt": "2030-11-03 01:30", "timeZone": "America/New_York"},
			{"rotationAt": "2031-01-01T00:00:00+24:00"}, {"rotationAt": "2031-01-01T00:00:00-08:60"},
			{"manualExpiresAt": desired}, {"expiresAt": desired}, {"planDegraded": false},
		} {
			body := maps.Clone(valid)
			maps.Copy(body, bad)
			reject(path, body, http.StatusBadRequest)
		}
	}
	reject(accountPath, itemBody, http.StatusBadRequest)
	reject(itemPath, accountBody, http.StatusBadRequest)
	reject(accountPath, map[string]any{"account": expiryAccountFixture(job), "rotationAt": desired}, http.StatusBadRequest)
	for key := range account {
		row := maps.Clone(account)
		delete(row, key)
		reject(accountPath, map[string]any{"account": row, "rotationAt": desired}, http.StatusBadRequest)
		row[key] = nil
		reject(accountPath, map[string]any{"account": row, "rotationAt": desired}, http.StatusBadRequest)
	}
	for _, bad := range []map[string]any{
		{"id": "credential:" + job.ID}, {"email": " "}, {"createdAt": false}, {"type": "credential"}, {"manualExpiresAt": ""},
		{"rotationAt": " "}, {"rotationAt": "private-canary"}, {"rotationAt": 0}, {"rotationAt": "2031-01-02 10:10"}, {"RotationAt": ""},
		{"rotationAt": "2031-01-01T00:00:00-24:00"}, {"rotationAt": "2031-01-01T00:00:00+08:60"},
	} {
		row := maps.Clone(account)
		maps.Copy(row, bad)
		reject(accountPath, map[string]any{"account": row, "rotationAt": desired}, http.StatusBadRequest)
	}
	for key, value := range map[string]any{"id": "other", "email": "other@example.test", "createdAt": job.CreatedAt.Add(time.Nanosecond), "rotationAt": desired} {
		row := maps.Clone(account)
		row[key] = value
		reject(accountPath, map[string]any{"account": row, "rotationAt": ""}, http.StatusConflict)
	}
	for _, key := range []string{"revision", "generation"} {
		body := maps.Clone(itemBody)
		body[key] = 0
		reject(itemPath, body, http.StatusBadRequest)
		body[key] = itemBody[key].(int64) + 1
		reject(itemPath, body, http.StatusConflict)
	}
	if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, s.token); w.Code != http.StatusOK {
		t.Fatal("could not enable maintenance", w.Code)
	}
	reject(accountPath, accountBody, http.StatusServiceUnavailable)
	reject(itemPath, itemBody, http.StatusServiceUnavailable)
	current, _ := s.jobs.Get(job.ID)
	credential, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || !reflect.DeepEqual(job, current) || !reflect.DeepEqual(item, credential) {
		t.Fatal("refused rotation requests changed a record", err)
	}
}
