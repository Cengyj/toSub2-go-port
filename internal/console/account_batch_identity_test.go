package console

import (
	"bytes"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestAccountConfirmationUsesDirectoryEmailGrouping(t *testing.T) {
	s, m, _ := trashConsole(t)
	j := submitTrashIdentityFixture(t, m, "distinct", "iser@example.test")
	for _, tc := range []struct {
		name, email string
		status      int
	}{
		{"same", "ISER@EXAMPLE.TEST ", 200},
		{"same-normalized", "İSER@example.test", 200},
		{"fold-only", "iſer@example.test", 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := trashIdentityFixture(j)
			row["email"], row["lastOperationAt"], row["canDownload"] = tc.email, j.LastOperationAt, false
			body := accountInsightJSON(t, map[string]any{"ids": []string{j.ID}, "accounts": []any{row}})
			response := trashRequest(s, "POST", "/api/jobs/export-source", body)
			if response.Code != tc.status || (response.Header().Get("Content-Disposition") != "") != (tc.status == 200) {
				t.Fatalf("confirmation disagrees with normalized directory identity, HTTP %d", response.Code)
			}
		})
	}
}

func TestAccountConfirmationRequiresExplicitTimestampsOnLegacyHistory(t *testing.T) {
	s, m, root := trashConsole(t)
	// Paused histories are allowed to have no timestamps. Restoring visibility
	// must not resume an old task or invent a time on behalf of the user.
	const fixture = `{"version":2,"jobs":[{"id":"old","email":"legacy@example.test","status":"imported","recovery_paused":true}],"trash":[]}`
	if err := os.WriteFile(filepath.Join(root, "job-meta.json"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/jobs/export-source", "/api/account-trash/move"} {
		t.Run(path, func(t *testing.T) {
			j, ok := m.Get("old")
			if !ok || !j.CreatedAt.IsZero() || !j.LastOperationAt.IsZero() || !j.RecoveryPaused {
				t.Fatal("paused history was lost or rewritten")
			}
			confirmed := trashIdentityFixture(j)
			fields := []string{"createdAt"}
			if path == "/api/jobs/export-source" {
				confirmed["lastOperationAt"], confirmed["canDownload"] = time.Time{}, false
				fields = append(fields, "lastOperationAt")
			}
			send := func(row map[string]any) int {
				body := accountInsightJSON(t, map[string]any{"ids": []string{"old"}, "accounts": []any{row}})
				return trashRequest(s, "POST", path, body).Code
			}
			for _, field := range fields {
				invalid := maps.Clone(confirmed)
				delete(invalid, field)
				if send(invalid) != 400 {
					t.Fatal("omitted time was treated as an explicit timestamp")
				}
				invalid[field] = nil
				if send(invalid) != 400 {
					t.Fatal("null time was treated as an explicit timestamp")
				}
				invalid[field] = "2026-12-21T03:00:00Z"
				if send(invalid) != 409 {
					t.Error("timestamp mismatch was not reported as an identity change")
				}
			}
			if got := send(confirmed); got != 200 {
				t.Fatalf("fully echoed legacy identity was unusable, HTTP %d", got)
			}
		})
	}
	if len(m.ListTrash()) != 1 || len(m.List()) != 0 {
		t.Fatal("expected exactly one group to move")
	}
	if n, err := m.RestoreTrash(t.Context(), []string{m.ListTrash()[0].ID}); n != 1 || err != nil {
		t.Fatal("paused history could not be restored", err)
	}
	if j, ok := m.Get("old"); !ok || !j.RecoveryPaused || !j.CreatedAt.IsZero() || m.QueuePosition("old") != 0 {
		t.Fatal("restoration resumed the task or synthesized a date")
	}
}

func TestBatchAccountCommandsRejectTypedDirectoryInput(t *testing.T) {
	for _, op := range []string{"delete", "relogin", "reauthorize", "setup-2fa", "add-password"} {
		t.Run(op, func(t *testing.T) {
			s, m, _ := trashConsole(t)
			for _, key := range []string{"type", "entryType", "inventoryId", "credentialId", "account", "credential", "CREDENTIAL"} {
				// Use a missing account so that a regression cannot enqueue work.
				body := accountInsightJSON(t, map[string]any{"ids": []string{"synthetic-id"}, key: "credential"})
				if w := trashRequest(s, http.MethodPost, "/api/jobs/"+op+"-batch", body); w.Code != 400 {
					t.Errorf("typed %s reached account lookup: HTTP %d", key, w.Code)
				}
			}
			if op != "delete" {
				return
			}
			j := submitTrashIdentityFixture(t, m, "synthetic-id", "one@example.invalid")
			for _, test := range []struct {
				input  map[string]any
				status int
			}{
				{map[string]any{"type": "credential"}, 400},
				{map[string]any{"accounts": nil}, 400},
				{map[string]any{"accounts": []any{}}, 400},
				{map[string]any{"accounts": []any{map[string]any{"id": j.ID, "email": "other@example.invalid", "createdAt": j.CreatedAt}}}, 409},
			} {
				test.input["ids"] = []string{j.ID}
				w := trashRequest(s, "POST", "/api/jobs/delete-batch", accountInsightJSON(t, test.input))
				if w.Code != test.status || len(m.ListTrash()) != 0 || len(m.List()) != 1 {
					t.Fatalf("ambiguous batch changed real account: HTTP %d", w.Code)
				}
			}
			body := map[string]any{"jobIds": []string{j.ID}, "accounts": []any{trashIdentityFixture(j)}}
			if w := trashRequest(s, "POST", "/api/jobs/delete-batch", accountInsightJSON(t, body)); w.Code != 200 || len(m.ListTrash()) != 1 {
				t.Fatal("valid checked batch rejected", w.Code)
			}
		})
	}
}

func TestAccountPrivateSelectionsRejectDirectoryKinds(t *testing.T) {
	s, _, _ := trashConsole(t)
	for _, path := range []string{"/api/jobs/download-batch", "/api/jobs/export-source", "/api/cpa/upload", "/api/sub2api/upload"} {
		t.Run(path, func(t *testing.T) {
			for _, key := range []string{"type", "entryType", "inventoryId", "credentialId", "account", "credential"} {
				body := map[string]any{"ids": []string{"missing"}, key: "credential"}
				if path == "/api/sub2api/upload" {
					body["config"] = map[string]any{"baseUrl": "https://synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{2}}
				}
				if w := frontendRequest(s, http.MethodPost, path, body, s.token); w.Code != 400 {
					t.Errorf("typed %s reached account access: HTTP %d", key, w.Code)
				}
			}
		})
	}
}

func TestAccountSelectionRejectsConflictingLegacyIDs(t *testing.T) {
	for _, path := range []string{"/api/jobs/delete-batch", "/api/jobs/download-batch", "/api/jobs/export-source", "/api/cpa/upload", "/api/sub2api/upload"} {
		t.Run(path, func(t *testing.T) {
			s, _, _ := trashConsole(t)
			for _, ids := range []any{[]string{"missing"}, []string{}, nil} {
				body := map[string]any{"ids": ids, "JobIDs": []string{"different"}}
				if path == "/api/sub2api/upload" {
					body["config"] = map[string]any{"baseUrl": "https://synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{2}}
				}
				if w := frontendRequest(s, http.MethodPost, path, body, s.token); w.Code != 400 {
					t.Errorf("contradictory selection reached account access: HTTP %d", w.Code)
				}
			}
		})
	}
	s, m, _ := trashConsole(t)
	j := submitTrashIdentityFixture(t, m, "synthetic-id", "one@example.invalid")
	selection := map[string]any{"ids": []string{j.ID}, "jobIds": []string{"other"}}
	if w := frontendRequest(s, http.MethodPost, "/api/jobs/delete-batch", selection, s.token); w.Code != 400 || len(m.ListTrash()) != 0 {
		t.Fatalf("contradictory selection moved account: HTTP %d", w.Code)
	}
	selection["jobIds"] = selection["ids"]
	if w := frontendRequest(s, http.MethodPost, "/api/jobs/delete-batch", selection, s.token); w.Code != 200 || len(m.ListTrash()) != 1 {
		t.Fatalf("identical legacy alias rejected: HTTP %d", w.Code)
	}
}

func TestPrivateAccountSelectionChecksBeforeReadingOrSending(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	seed := savedManualUploadFixture(t, s, manager, "confirmed-upload")
	job, _ := manager.Get(seed.ID)
	var requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		writeScopedReceipt(w, "created", 41)
	}))
	defer remote.Close()
	stamp := job.LastOperationAt
	if stamp.IsZero() {
		stamp = job.UpdatedAt
	}
	confirmed := map[string]any{"id": job.ID, "email": job.Email, "createdAt": job.CreatedAt, "lastOperationAt": stamp, "canDownload": true}
	for _, path := range []string{"/api/jobs/download-batch?format=sub2api", "/api/jobs/export-source", "/api/cpa/upload", "/api/sub2api/upload"} {
		t.Run(path, func(t *testing.T) {
			submit := func(accounts any) *httptest.ResponseRecorder {
				body := map[string]any{"ids": []string{job.ID}, "accounts": accounts}
				if path == "/api/sub2api/upload" {
					body["config"] = map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
				}
				return frontendRequest(s, http.MethodPost, path, body, s.token)
			}
			for field, value := range map[string]any{"accountVersion": "previous-version", "email": "other@example.invalid", "createdAt": job.CreatedAt.Add(-time.Nanosecond), "lastOperationAt": stamp.Add(-time.Nanosecond), "canDownload": false} {
				entry := maps.Clone(confirmed)
				entry[field] = value
				got := submit([]any{entry})
				if got.Code != 409 || !bytes.Contains(got.Body.Bytes(), []byte("ACCOUNT_SELECTION_CHANGED")) || got.Header().Get("Content-Disposition") != "" {
					t.Errorf("accepted changed %s, HTTP %d", field, got.Code)
				}
			}
			for _, invalid := range []any{nil, []any{}, []any{confirmed, confirmed}, []any{map[string]any{"id": job.ID}}, []any{map[string]any{"id": job.ID, "type": "credential"}}} {
				if got := submit(invalid); got.Code != 400 {
					t.Errorf("incomplete or ambiguous selection reached operation: HTTP %d", got.Code)
				}
			}
			for _, version := range []any{nil, "", " ", 1, false} {
				invalid := maps.Clone(confirmed)
				invalid["accountVersion"] = version
				if got := submit([]any{invalid}); got.Code != 400 {
					t.Errorf("invalid operation version accepted: HTTP %d", got.Code)
				}
			}
			if requests.Load() != 0 {
				t.Fatalf("unexpected requests before confirmation: %d", requests.Load())
			}
			if path == "/api/jobs/download-batch?format=sub2api" || path == "/api/sub2api/upload" {
				current := maps.Clone(confirmed)
				current["accountVersion"] = job.AccountVersion()
				if got := submit([]any{current}); got.Code != 200 {
					t.Errorf("current selection refused: HTTP %d", got.Code)
				}
			}
		})
	}
	if requests.Load() != 1 {
		t.Errorf("fresh confirmation sent %d requests, want 1", requests.Load())
	}
}

func TestPrivateSelectionTracksResultChangesButNotExpiry(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	seed := savedManualUploadFixture(t, s, manager, "result-version")
	job, _ := manager.Get(seed.ID)
	row := map[string]any{"id": job.ID, "email": job.Email, "createdAt": job.CreatedAt, "lastOperationAt": job.AccountOperationTime(), "canDownload": true}
	submit := func() int {
		return frontendRequest(s, http.MethodPost, "/api/jobs/download-batch?format=sub2api", map[string]any{"ids": []string{job.ID}, "accounts": []any{row}}, s.token).Code
	}
	if got := submit(); got != 200 {
		t.Fatalf("complete legacy selection: %d", got)
	}
	row["accountVersion"] = job.AccountVersion()
	other := maps.Clone(row)
	other["id"] = "missing-version"
	delete(other, "accountVersion")
	for _, pair := range [][]map[string]any{{row, other}, {other, row}} {
		body := map[string]any{"ids": []any{pair[0]["id"], pair[1]["id"]}, "accounts": pair}
		if got := frontendRequest(s, http.MethodPost, "/api/jobs/download-batch?format=sub2api", body, s.token); got.Code != 400 {
			t.Errorf("partial binding reached lookup: %d", got.Code)
		}
	}
	expiry := time.Now().UTC().Add(24 * time.Hour)
	afterEdit, err := manager.SetManualExpiryContext(t.Context(), job.ID, &expiry)
	if err != nil || afterEdit.AccountVersion() != job.AccountVersion() {
		t.Fatal("expiry edit did not preserve operation version")
	}
	if got := submit(); got != 200 {
		t.Errorf("expiry invalidated unchanged grant: %d", got)
	}
	manager.UpdateResult(job.ID, true, "")
	updated, _ := manager.Get(job.ID)
	if updated.AccountVersion() == job.AccountVersion() || !updated.AccountOperationTime().Equal(job.AccountOperationTime()) {
		t.Fatal("fixture did not isolate version change")
	}
	if got := submit(); got != 409 {
		t.Errorf("changed result with same identity and last operation: %d", got)
	}
	row["accountVersion"] = updated.AccountVersion()
	if got := submit(); got != 200 {
		t.Errorf("refreshed selection refused: %d", got)
	}
}
