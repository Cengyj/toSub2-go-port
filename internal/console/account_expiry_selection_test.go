package console

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

func expiryAccountFixture(job *jobs.Job) map[string]any {
	return map[string]any{"id": job.ID, "email": job.Email, "createdAt": job.CreatedAt, "manualExpiresAt": job.ManualExpiresAt}
}

func requireExpirySelectionConflict(t *testing.T, s *Server, id string, account map[string]any, value string) {
	t.Helper()
	path := filepath.Join(s.cfg.OutputRoot, "job-meta.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	w := frontendRequest(s, http.MethodPost, "/api/jobs/"+id+"/expiration", map[string]any{"account": account, "expiresAt": value}, s.token)
	var reply map[string]any
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &reply) != nil ||
		reply["code"] != "ACCOUNT_SELECTION_CHANGED" || reply["outcome"] != "failed" || reply["uncertain"] != false ||
		reply["job"] != nil || strings.Contains(w.Body.String(), "@") || !strings.Contains(w.Body.String(), "刷新") ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("stale expiry edit did not receive a safe refusal, HTTP %d", w.Code)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected edit changed durable metadata", err)
	}
}

func TestAccountExpirySelectionRejectsReusedOrRemovedID(t *testing.T) {
	for _, replacement := range []string{"same", "different", "absent"} {
		t.Run(replacement, func(t *testing.T) {
			s, m, _ := trashConsole(t)
			old := submitTrashIdentityFixture(t, m, "reused", "original@example.test")
			row := expiryAccountFixture(old)
			if w := frontendRequest(s, http.MethodPost, "/api/account-trash/move", map[string]any{"ids": []string{old.ID}, "accounts": []any{trashIdentityFixture(old)}}, s.token); w.Code != 200 || len(m.ListTrash()) != 1 {
				t.Fatal("could not prepare original group", w.Code)
			}
			if n, err := m.PurgeTrash(t.Context(), []string{m.ListTrash()[0].ID}); err != nil || n != 1 {
				t.Fatal("could not purge original group", err)
			}
			if replacement != "absent" {
				email := old.Email
				if replacement == "different" {
					email = "replacement@example.test"
				}
				submitTrashIdentityFixture(t, m, old.ID, email)
			}
			requireExpirySelectionConflict(t, s, old.ID, row, "2031-01-02T03:04:05Z")
			if current, ok := m.Get(old.ID); ok && current.ManualExpiresAt != "" {
				t.Fatal("stale edit reached a replacement")
			}
		})
	}
}

func TestAccountExpirySelectionCompareOriginalOverrideAndClear(t *testing.T) {
	s, m, _ := trashConsole(t)
	job := submitTrashIdentityFixture(t, m, "expiry-selection", "iser@example.test")
	path := "/api/jobs/" + job.ID + "/expiration"
	row := expiryAccountFixture(job)
	for key, value := range map[string]any{"id": "different", "email": "iſer@example.test", "createdAt": job.CreatedAt.Add(time.Nanosecond), "manualExpiresAt": "2031-02-01T01:00:00Z"} {
		invalid := maps.Clone(row)
		invalid[key] = value
		requireExpirySelectionConflict(t, s, job.ID, invalid, "")
	}
	requireExpirySelectionConflict(t, s, job.ID, map[string]any{"id": job.ID, "email": job.Email, "createdAt": time.Time{}, "manualExpiresAt": ""}, "")
	post := func(value, want string) {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, path, map[string]any{"account": row, "expiresAt": value, "timeZone": "Asia/Shanghai"}, s.token)
		var reply struct{ Job map[string]any }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Job["manualExpiresAt"] != want || reply.Job["id"] != job.ID {
			t.Fatalf("valid conditional edit returned HTTP %d or lost its result", w.Code)
		}
	}
	row["email"] = " İSER@EXAMPLE.TEST "
	post("2031-01-02 03:04", "2031-01-01T19:04:00Z")
	requireExpirySelectionConflict(t, s, job.ID, row, "")
	requireExpirySelectionConflict(t, s, job.ID, row, "2031-01-01T19:04:00Z")
	row["manualExpiresAt"] = "2031-01-01T19:04:00Z"
	post("", "")
	requireExpirySelectionConflict(t, s, job.ID, row, "2033-01-01T00:00:00Z")
	current, _ := m.Get(job.ID)
	if current.ManualExpiresAt != "" || current.Status != jobs.StatusImported || current.Attempts != 0 {
		t.Fatal("metadata edit changed execution or lost the explicit clear")
	}
}

func TestAccountExpirySelectionRejectsMalformedConfirmations(t *testing.T) {
	s, m, _ := trashConsole(t)
	job := submitTrashIdentityFixture(t, m, "invalid", "invalid@example.test")
	path := "/api/jobs/" + job.ID + "/expiration"
	row := expiryAccountFixture(job)
	reject := func(account any) {
		t.Helper()
		w := frontendRequest(s, http.MethodPost, path, map[string]any{"expiresAt": "", "account": account}, s.token)
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "@") {
			t.Errorf("incomplete confirmation was accepted or leaked, HTTP %d", w.Code)
		}
	}
	for _, invalid := range []any{nil, false, 0, "", []any{}, map[string]any{}} {
		reject(invalid)
	}
	for key := range row {
		invalid := maps.Clone(row)
		delete(invalid, key)
		reject(invalid)
		invalid[key] = nil
		reject(invalid)
	}
	for key, value := range map[string]any{"id": "credential:invalid", "ID": job.ID, "email": " ", "createdAt": false, "manualExpiresAt": " ", "type": "credential", "inventoryId": "invalid"} {
		invalid := maps.Clone(row)
		invalid[key] = value
		reject(invalid)
	}
	for _, invalid := range []any{false, 0, "invalid-date"} {
		account := maps.Clone(row)
		account["manualExpiresAt"] = invalid
		reject(account)
	}
	for _, raw := range []string{`{"expiresAt":""}`, `{"expiresAt":"2032-03-04T05:06:00Z"}`, `{"expiresAt":"","account":null,"account":{}}`, `{"expiresAt":"","type":"credential"}`, `{"expiresAt":"","accounts":[]}`} {
		if w := trashRequest(s, http.MethodPost, path, raw); w.Code != http.StatusBadRequest {
			t.Error("missing or ambiguous identity permitted an ID-only edit", w.Code)
		}
	}
	if current, _ := m.Get(job.ID); current.ManualExpiresAt != "" {
		t.Fatal("unconfirmed edit changed the expiry")
	}
}

func TestAccountExpirySelectionRequiresExactPausedCreationTime(t *testing.T) {
	s, m, root := trashConsole(t)
	const fixture = `{"version":2,"jobs":[{"id":"old","email":"paused@example.test","status":"imported","recovery_paused":true}],"trash":[]}`
	if err := os.WriteFile(filepath.Join(root, "job-meta.json"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	paused, ok := m.Get("old")
	if !ok || !paused.CreatedAt.IsZero() {
		t.Fatal("fixture did not retain its zero creation time")
	}
	row := expiryAccountFixture(paused)
	for _, action := range []string{"missing", "null", "explicit"} {
		switch action {
		case "missing":
			delete(row, "createdAt")
		case "null":
			row["createdAt"] = nil
		case "explicit":
			row["createdAt"] = time.Time{}
		}
		w := frontendRequest(s, http.MethodPost, "/api/jobs/old/expiration", map[string]any{"account": row, "expiresAt": "2030-06-01T00:00:00Z"}, s.token)
		if action == "explicit" && w.Code != 200 || action != "explicit" && w.Code != 400 {
			t.Fatal("creation time was confused with an omitted or null value", action, w.Code)
		}
	}
	if current, ok := m.Get("old"); !ok || !current.CreatedAt.IsZero() || !current.RecoveryPaused || current.Attempts != 0 {
		t.Fatal("expiry edit reactivated the paused record")
	}
	for _, restart := range []bool{false, true} {
		if restart {
			st, err := store.New(root)
			if err != nil {
				t.Fatal(err)
			}
			m = jobs.NewManager(t.Context(), 1, st, nil)
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		current, ok := m.Get("old")
		if !ok || current.UpdatedAt.IsZero() || !current.AccountOperationTime().IsZero() {
			t.Errorf("restart=%t: local date invented an operation on a paused history", restart)
		}
	}
}
