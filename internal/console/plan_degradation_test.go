package console

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func TestPlanDegradationHTTPKeepsSameIDAccountAndCredentialSeparate(t *testing.T) {
	s, item, _, job := directoryFixture(t)
	accountPath := "/api/jobs/" + job.ID + "/plan-degradation"
	itemPath := "/api/inventory/items/" + item.ID + "/plan-degradation"
	checkRows := func(accountLabel, itemLabel bool) {
		t.Helper()
		data := readDirectory(t, s, http.MethodGet, "/api/account-directory", nil)
		rows := accountSelectionRows(t, data, "items")
		if len(rows) != 4 {
			t.Fatal("metadata edit added or removed directory entries")
		}
		for _, row := range rows {
			kind := row["type"].(string)
			subject := row[kind].(map[string]any)
			want := row["id"] == "account:"+job.ID && accountLabel || row["id"] == "credential:"+item.ID && itemLabel
			if subject["planDegraded"] != want {
				t.Fatal("directory label absent, non-boolean or assigned to another row")
			}
			if subject["rotationAt"] != initialRotationForRow(t, subject, kind) || subject["manualExpiresAt"] != "" {
				t.Fatal("label update changed the default reminder or the independent manual expiry")
			}
		}
	}
	post := func(path string, body any, want int) map[string]any {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, path, body, s.token)
		var result map[string]any
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("invalid label receipt, HTTP %d, want %d", w.Code, want)
		}
		for _, forbidden := range []string{"directory-private-login-secret", "synthetic-access-", "synthetic-refresh-"} {
			if strings.Contains(w.Body.String(), forbidden) {
				t.Fatal("label edit exposed private data")
			}
		}
		return result
	}
	checkRows(false, false)
	account := trashIdentityFixture(job)
	revision := item.Revision
	for _, value := range []bool{true, false} {
		account["planDegraded"] = !value
		body := map[string]any{"account": account, "planDegraded": value}
		saved := post(accountPath, body, http.StatusOK)["job"].(map[string]any)
		if saved["planDegraded"] != value || saved["id"] != job.ID || saved["accountVersion"] != job.AccountVersion() {
			t.Fatal("account label missing or affected the operation version")
		}
		conflict := post(accountPath, body, http.StatusConflict)
		if conflict["code"] != "ACCOUNT_SELECTION_CHANGED" || conflict["outcome"] != "failed" || conflict["uncertain"] != false || conflict["job"] != nil {
			t.Fatal("stale account edit returned the wrong outcome")
		}
		checkRows(value, !value)
		body = map[string]any{"revision": revision, "generation": item.Generation, "planDegraded": value}
		saved = post(itemPath, body, http.StatusOK)["item"].(map[string]any)
		revision++
		if saved["planDegraded"] != value || saved["id"] != item.ID || saved["revision"] != float64(revision) || saved["generation"] != float64(item.Generation) {
			t.Fatal("credential label missing or changed the grant generation")
		}
		if post(itemPath, body, http.StatusConflict)["code"] != "query_superseded" {
			t.Fatal("stale item revision did not require readback")
		}
		checkRows(value, value)
	}
}

func TestPlanDegradationHTTPRejectsInvalidOrUnauthorizedEdits(t *testing.T) {
	s, item, _, job := directoryFixture(t)
	accountPath := "/api/jobs/" + job.ID + "/plan-degradation"
	itemPath := "/api/inventory/items/" + item.ID + "/plan-degradation"
	account := trashIdentityFixture(job)
	account["planDegraded"] = false
	accountBody := map[string]any{"account": account, "planDegraded": true}
	itemBody := map[string]any{"revision": item.Revision, "generation": item.Generation, "planDegraded": true}
	reject := func(path string, body any, want int) {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, path, body, s.token)
		if w.Code != want || strings.Contains(w.Body.String(), "@") || strings.Contains(w.Body.String(), "synthetic") {
			t.Fatalf("invalid or sensitive label request, HTTP %d, want %d", w.Code, want)
		}
	}
	for path, valid := range map[string]map[string]any{accountPath: accountBody, itemPath: itemBody} {
		if w := frontendRequest(s, http.MethodPost, path, valid, "wrong"); w.Code != http.StatusForbidden {
			t.Fatal("label edit bypassed console authentication", w.Code)
		}
		if w := frontendRequest(s, http.MethodGet, path, valid, s.token); w.Code < 400 {
			t.Fatal("GET permitted a label mutation")
		}
		for key := range valid {
			incomplete := maps.Clone(valid)
			delete(incomplete, key)
			reject(path, incomplete, http.StatusBadRequest)
			incomplete[key] = nil
			reject(path, incomplete, http.StatusBadRequest)
		}
		for key, val := range map[string]any{"planDegraded": "synthetic", "PlanDegraded": false, "manualExpiresAt": "", "rotationAt": "", "planType": "pro"} {
			body := maps.Clone(valid)
			body[key] = val
			reject(path, body, http.StatusBadRequest)
		}
	}
	reject(accountPath, itemBody, http.StatusBadRequest)
	reject(itemPath, accountBody, http.StatusBadRequest)
	for key, val := range map[string]any{"id": "credential:" + job.ID, "email": " ", "createdAt": nil, "planDegraded": nil, "ID": job.ID, "type": "credential"} {
		invalid := maps.Clone(account)
		invalid[key] = val
		reject(accountPath, map[string]any{"account": invalid, "planDegraded": true}, http.StatusBadRequest)
	}
	for key, val := range map[string]any{"id": "other", "email": "other@example.test", "createdAt": job.CreatedAt.Add(time.Nanosecond), "planDegraded": true} {
		stale := maps.Clone(account)
		stale[key] = val
		reject(accountPath, map[string]any{"account": stale, "planDegraded": true}, http.StatusConflict)
	}
	for _, key := range []string{"revision", "generation"} {
		invalid := maps.Clone(itemBody)
		invalid[key] = 0
		reject(itemPath, invalid, http.StatusBadRequest)
		invalid[key] = itemBody[key].(int64) + 1
		reject(itemPath, invalid, http.StatusConflict)
	}
	if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, s.token); w.Code != http.StatusOK {
		t.Fatal("could not enable maintenance", w.Code)
	}
	reject(accountPath, accountBody, http.StatusServiceUnavailable)
	reject(itemPath, itemBody, http.StatusServiceUnavailable)
	current, _ := s.jobs.Get(job.ID)
	credential, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || !reflect.DeepEqual(job, current) || !reflect.DeepEqual(item, credential) {
		t.Fatal("refused label requests changed a record", err)
	}
}

func TestPlanDegradationUncertainResponseRequiresVerification(t *testing.T) {
	s := newManualInventoryTestServer(t)
	w := httptest.NewRecorder()
	s.writeAccountDisplayEdit(w, nil, errors.Join(jobs.ErrAdmissionUncertain, errors.New("synthetic-private")), "降智标记", jobs.ErrPlanDegradationChanged)
	var receipt map[string]any
	if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &receipt) != nil ||
		receipt["uncertain"] != true || receipt["job"] != nil || strings.Contains(w.Body.String(), "synthetic-private") {
		t.Fatal("uncertain label write exposed a private cause or reported success")
	}
}
