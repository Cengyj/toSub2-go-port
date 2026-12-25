package console

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func submitTrashIdentityFixture(t *testing.T, m *jobs.Manager, id, email string) *jobs.Job {
	t.Helper()
	job, err := m.Submit(jobs.Spec{ID: id, Email: email, ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func trashIdentityFixture(job *jobs.Job) map[string]any {
	return map[string]any{"id": job.ID, "email": job.Email, "createdAt": job.CreatedAt.Format(time.RFC3339Nano)}
}

func confirmedTrashMoveJSON(t *testing.T, m *jobs.Manager, id string) string {
	t.Helper()
	job, ok := m.Get(id)
	if !ok {
		t.Fatal("missing trash fixture account")
	}
	return accountInsightJSON(t, map[string]any{"ids": []string{id}, "accounts": []any{trashIdentityFixture(job)}})
}

func TestTrashHTTPMoveRequiresExplicitAccountsBeforePausing(t *testing.T) {
	s, m, root := trashConsole(t)
	job := submitTrashIdentityFixture(t, m, "selected", "selected@example.test")
	m.SetTrashPauseHook(func(context.Context, []*jobs.Job) error {
		t.Error("an unconfirmed selection reached the pause hook")
		return context.Canceled
	})
	path := filepath.Join(root, "job-meta.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{job.ID}
	for _, tc := range []struct {
		path string
		body map[string]any
		want int
	}{
		{"/api/account-trash/move", map[string]any{"ids": ids}, http.StatusBadRequest},
		{"/api/account-trash/move", map[string]any{"ids": ids, "accounts": []any{trashIdentityFixture(job)}, "confirmPermanent": true}, http.StatusBadRequest},
		{"/api/jobs/delete-batch", map[string]any{"ids": ids}, http.StatusNotFound},
		{"/api/jobs/delete-batch", map[string]any{"ids": ids, "accounts": []any{trashIdentityFixture(job)}}, http.StatusNotFound},
	} {
		w := frontendRequest(s, http.MethodPost, tc.path, tc.body, s.token)
		if w.Code != tc.want || strings.Contains(w.Body.String(), "@") || len(m.ListTrash()) != 0 || len(m.List()) != 1 {
			t.Fatalf("unexpected response or side effect on %s, HTTP %d", tc.path, w.Code)
		}
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("unconfirmed move changed durable metadata", err)
	}
}

func TestTrashHTTPMoveRejectsReusedJobIDAfterPurge(t *testing.T) {
	for _, tc := range []struct{ name, replacementEmail string }{
		{"same-email", "first@example.test"},
		{"different-email", "second@example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, root := trashConsole(t)
			first := submitTrashIdentityFixture(t, m, "reused", "first@example.test")
			other := submitTrashIdentityFixture(t, m, "other", "other@example.test")
			body := accountInsightJSON(t, map[string]any{"ids": []string{other.ID, first.ID}, "accounts": []any{trashIdentityFixture(other), trashIdentityFixture(first)}})
			if n, err := m.TrashAccounts(t.Context(), []string{first.ID}); n != 1 || err != nil {
				t.Fatal("could not prepare old group", n, err)
			}
			if n, err := m.PurgeTrash(t.Context(), []string{m.ListTrash()[0].ID}); n != 1 || err != nil {
				t.Fatal("could not purge old group", n, err)
			}
			replacement := submitTrashIdentityFixture(t, m, first.ID, tc.replacementEmail)
			if replacement.CreatedAt.Equal(first.CreatedAt) {
				t.Fatal("fixture did not replace creation time")
			}
			meta := filepath.Join(root, "job-meta.json")
			before, err := os.ReadFile(meta)
			if err != nil {
				t.Fatal(err)
			}
			paused := 0
			m.SetTrashPauseHook(func(context.Context, []*jobs.Job) error { paused++; return nil })
			w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body)
			var receipt struct {
				Moved       int
				AffectedIDs []string
				Outcome     string
				Error       string
			}
			if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &receipt) != nil ||
				receipt.Outcome != "failed" || receipt.Moved != 0 || len(receipt.AffectedIDs) != 0 ||
				!strings.Contains(receipt.Error, "刷新") || strings.Contains(w.Body.String(), "@") {
				t.Fatalf("stale account must require reconfirmation without leaking identity, HTTP %d", w.Code)
			}
			after, err := os.ReadFile(meta)
			if err != nil || !bytes.Equal(before, after) || paused != 0 || len(m.List()) != 2 || len(m.ListTrash()) != 0 {
				t.Fatal("stale selection paused or moved a replacement or its valid peer", err)
			}
			fresh := accountInsightJSON(t, map[string]any{"ids": []string{replacement.ID}, "accounts": []any{trashIdentityFixture(replacement)}})
			if w := trashRequest(s, http.MethodPost, "/api/account-trash/move", fresh); w.Code != http.StatusOK || paused != 1 || len(m.ListTrash()) != 1 {
				t.Fatal("new confirmation did not recover", w.Code)
			}
			if _, ok := m.Get(other.ID); !ok {
				t.Fatal("unrelated account was moved")
			}
		})
	}
}

func TestTrashHTTPMoveRequiresCurrentRepresentativeAndAllowsMetadata(t *testing.T) {
	s, m, _ := trashConsole(t)
	old := submitTrashIdentityFixture(t, m, "history-a", "group@example.test")
	stale := accountInsightJSON(t, map[string]any{"ids": []string{old.ID}, "accounts": []any{trashIdentityFixture(old)}})
	current := submitTrashIdentityFixture(t, m, "history-b", "Group@example.test")
	if w := trashRequest(s, http.MethodPost, "/api/account-trash/move", stale); w.Code != http.StatusConflict || len(m.List()) != 2 || len(m.ListTrash()) != 0 {
		t.Fatal("old representative included a newer same-email account without confirmation", w.Code)
	}
	second := submitTrashIdentityFixture(t, m, "second", "second@example.test")
	selected := trashIdentityFixture(current)
	selected["email"] = " GROUP@EXAMPLE.TEST "
	body := accountInsightJSON(t, map[string]any{"ids": []string{current.ID, second.ID}, "accounts": []any{trashIdentityFixture(second), selected}})
	unrelated := submitTrashIdentityFixture(t, m, "unrelated", "unrelated@example.test")
	expires := time.Date(2030, 2, 3, 4, 5, 6, 0, time.UTC)
	if _, err := m.SetManualExpiryContext(t.Context(), current.ID, &expires); err != nil {
		t.Fatal(err)
	}
	w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body)
	if w.Code != http.StatusOK || len(m.ListTrash()) != 2 || !strings.Contains(w.Body.String(), `"affectedIds":["history-a","history-b","second"]`) {
		t.Fatal("fresh confirmation failed to retain the full history", w.Code)
	}
	if active := m.List(); len(active) != 1 || active[0].ID != unrelated.ID {
		t.Fatal("unexpected active account after confirmed move")
	}
	if w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"affectedIds":[]`) || !strings.Contains(w.Body.String(), `"outcome":"failed"`) {
		t.Fatal("stale retry claimed histories from an earlier move", w.Code)
	}
	for _, action := range []string{"restore", "purge"} {
		payload := accountInsightJSON(t, map[string]any{"ids": []string{m.ListTrash()[0].ID}, "accounts": []any{selected}, "confirmPermanent": true})
		w := trashRequest(s, http.MethodPost, "/api/account-trash/"+action, payload)
		if w.Code != http.StatusBadRequest || len(m.ListTrash()) != 2 || len(m.List()) != 1 {
			t.Fatal("active-account confirmation crossed into a retained-record action", action, w.Code)
		}
	}
}

func TestTrashHTTPMoveRejectsMalformedOrMismatchedAccountScope(t *testing.T) {
	s, m, _ := trashConsole(t)
	a := submitTrashIdentityFixture(t, m, "a", "a@example.test")
	b := submitTrashIdentityFixture(t, m, "b", "b@example.test")
	m.SetTrashPauseHook(func(context.Context, []*jobs.Job) error {
		t.Error("malformed or stale selection reached the pause hook")
		return context.Canceled
	})
	first, second := trashIdentityFixture(a), trashIdentityFixture(b)
	changed := func(field string, value any) map[string]any {
		row := trashIdentityFixture(a)
		row[field] = value
		return row
	}
	for _, tc := range []struct {
		name     string
		ids      []string
		accounts any
		status   int
	}{
		{"null", []string{"a"}, nil, 400},
		{"empty", []string{"a"}, []any{}, 400},
		{"not-array", []string{"a"}, first, 400},
		{"null-row", []string{"a"}, []any{nil}, 400},
		{"missing-time", []string{"a"}, []any{map[string]any{"id": "a", "email": a.Email}}, 400},
		{"null-time", []string{"a"}, []any{changed("createdAt", nil)}, 400},
		{"number-time", []string{"a"}, []any{changed("createdAt", 1)}, 400},
		{"empty-ID", []string{"a"}, []any{changed("id", "")}, 400},
		{"empty-email", []string{"a"}, []any{changed("email", " ")}, 400},
		{"subset", []string{"a", "b"}, []any{first}, 400},
		{"superset", []string{"a"}, []any{first, second}, 400},
		{"different-ID", []string{"a"}, []any{second}, 400},
		{"duplicate-row", []string{"a", "b"}, []any{first, first}, 400},
		{"duplicate-ID", []string{"a", "a"}, []any{first}, 400},
		{"ambiguous-row", []string{"a"}, []any{changed("ID", "a")}, 400},
		{"typed-row", []string{"a"}, []any{changed("type", "credential")}, 400},
		{"credential-ID", []string{"a"}, []any{changed("credentialId", "a")}, 400},
		{"wrong-email", []string{"a"}, []any{changed("email", b.Email)}, 409},
		{"different-nanosecond", []string{"a"}, []any{changed("createdAt", a.CreatedAt.Add(time.Nanosecond))}, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := accountInsightJSON(t, map[string]any{"ids": tc.ids, "accounts": tc.accounts})
			if w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body); w.Code != tc.status || strings.Contains(w.Body.String(), "@") {
				t.Fatalf("invalid account scope returned HTTP %d, want %d", w.Code, tc.status)
			}
		})
	}
	for _, field := range []string{"type", "entryType", "credentialId", "inventoryId", "credential", "account"} {
		body := accountInsightJSON(t, map[string]any{"ids": []string{"a"}, field: "credential"})
		if w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body); w.Code != 400 {
			t.Errorf("directory marker %s accepted or ignored, HTTP %d", field, w.Code)
		}
	}
	if len(m.List()) != 2 || len(m.ListTrash()) != 0 {
		t.Fatal("invalid confirmation changed accounts")
	}
}

func TestTrashHTTPMoveOnlyReleasesItsOwnSMSGates(t *testing.T) {
	s, m, _ := trashConsole(t)
	a := submitTrashIdentityFixture(t, m, "same-group-a", "same-group@example.test")
	b := submitTrashIdentityFixture(t, m, "same-group-b", a.Email)
	body := accountInsightJSON(t, map[string]any{"ids": []string{b.ID}, "accounts": []any{trashIdentityFixture(b)}})
	s.smsMu.Lock()
	s.smsTrashing[a.ID] = true
	s.smsMu.Unlock()
	w := trashRequest(s, http.MethodPost, "/api/account-trash/move", body)
	s.smsMu.Lock()
	held := s.smsTrashing[a.ID]
	delete(s.smsTrashing, a.ID)
	s.smsMu.Unlock()
	if w.Code != http.StatusConflict || !held || len(m.ListTrash()) != 0 {
		t.Fatal("refused move released another operation's fence", w.Code, held)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.SetTrashPauseHook(func(_ context.Context, targets []*jobs.Job) error {
		s.smsMu.Lock()
		defer s.smsMu.Unlock()
		if len(targets) != 2 {
			t.Error("pause scope lost same-email history")
		}
		for _, job := range targets {
			s.smsTrashing[job.ID] = true
		}
		cancel()
		return nil
	})
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/account-trash/move", strings.NewReader(body))
	r.Host = "127.0.0.1"
	r.Header.Set("X-Console-Token", "synthetic-console-token")
	r.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	s.smsMu.Lock()
	held = s.smsTrashing[a.ID] || s.smsTrashing[b.ID]
	s.smsMu.Unlock()
	if held || w.Code != http.StatusServiceUnavailable || len(m.ListTrash()) != 0 || len(m.List()) != 2 ||
		!strings.Contains(w.Body.String(), `"affectedIds":[]`) || !strings.Contains(w.Body.String(), `"outcome":"unknown"`) {
		t.Fatal("interruption leaked the pause fence or claimed success before commit", w.Code, held)
	}
}
