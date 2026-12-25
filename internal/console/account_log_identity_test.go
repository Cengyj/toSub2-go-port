package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func TestTrashLogPageWarnsWhenTheWholeBoundArchiveIsMissing(t *testing.T) {
	s, m, root := trashConsole(t)
	j := submitTrashIdentityFixture(t, m, "archived", "archived@example.invalid")
	m.Emit(jobs.JobEvent{JobID: j.ID, Stage: "synthetic", Prompt: "synthetic summary"})
	if _, err := m.TrashAccounts(t.Context(), []string{j.ID}); err != nil {
		t.Fatal(err)
	}
	group := m.ListTrash()[0].ID
	path := "/api/account-trash/" + group + "/logs?jobId=" + j.ID
	check := func(incomplete bool) {
		t.Helper()
		var page jobs.LogPage
		reply := trashRequest(s, http.MethodGet, path, "")
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &page) != nil ||
			!strings.Contains(page.Logs, "synthetic summary") || (page.Warning != "") != incomplete {
			t.Fatalf("unexpected history disclosure: status=%d warning=%t wantWarning=%t", reply.Code, page.Warning != "", incomplete)
		}
	}
	check(false)
	dir, saved := filepath.Join(root, j.ID, "operation-logs"), filepath.Join(t.TempDir(), "retained")
	if err := os.Rename(dir, saved); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("read recreated a missing directory")
	}
	if err := os.Rename(saved, dir); err != nil {
		t.Fatal(err)
	}
	check(false)
}

// ReadLogPage checks the context while assembling its page, after the route
// selected the owner. Run a competing transition there, without timers.
type logReadTransition struct {
	context.Context
	once sync.Once
	run  func()
}

func (c *logReadTransition) Err() error {
	c.once.Do(c.run)
	return c.Context.Err()
}

func TestLogPageDiscardsReadAfterOwnerChanged(t *testing.T) {
	for _, mode := range []string{"active-same-email", "active-other-email", "trash-same-email", "trash-other-email", "trash-restored", "trash-moved-again", "active-updated"} {
		t.Run(mode, func(t *testing.T) {
			s, m, _ := trashConsole(t)
			const id, email = "reused-log-id", "first@example.invalid"
			original := submitTrashIdentityFixture(t, m, id, email)
			m.Emit(jobs.JobEvent{JobID: id, Stage: "synthetic", Prompt: "original log marker"})
			move := func() string {
				reply := trashRequest(s, http.MethodPost, "/api/account-trash/move", confirmedTrashMoveJSON(t, m, id))
				if reply.Code != 200 || len(m.ListTrash()) != 1 {
					t.Fatal("move", reply.Code)
				}
				return m.ListTrash()[0].ID
			}
			const activePath = "/api/jobs/" + id + "/logs"
			archivePath := func(group string) string { return "/api/account-trash/" + group + "/logs?jobId=" + id }
			path, group := activePath, ""
			if strings.HasPrefix(mode, "trash-") {
				group = move()
				path = archivePath(group)
				if duplicate := trashRequest(s, http.MethodGet, path+"&jobId=other", ""); duplicate.Code != 400 || strings.Contains(duplicate.Body.String(), "marker") {
					t.Error("ambiguous history selection returned a log page")
				}
			}
			if control := currentAccountRequest(s, http.MethodGet, path, nil, s.token); control.Code != 200 || !strings.Contains(control.Body.String(), "original log marker") {
				t.Fatal("missing control page", control.Code)
			} else if group != "" {
				var archive map[string]any
				if json.Unmarshal(control.Body.Bytes(), &archive) != nil || archive["archiveId"] != group || archive["id"] != id || archive["accountRecordVersion"] != nil {
					t.Fatal("archive page was not bound to exactly one group")
				}
			}
			fresh, ran := activePath, false
			ctx := &logReadTransition{Context: t.Context(), run: func() {
				ran = true
				if mode == "active-updated" {
					m.Emit(jobs.JobEvent{JobID: id, Stage: "synthetic", Prompt: "later live marker"})
					return
				}
				if mode == "trash-restored" || mode == "trash-moved-again" {
					if n, err := m.RestoreTrash(t.Context(), []string{group}); err != nil || n != 1 {
						t.Fatal("restore", n, err)
					}
					if mode == "trash-moved-again" {
						fresh = archivePath(move())
					}
					return
				}
				if group == "" {
					group = move()
				}
				if n, err := m.PurgeTrash(t.Context(), []string{group}); err != nil || n != 1 {
					t.Fatal("purge", n, err)
				}
				replacement := email
				if strings.HasSuffix(mode, "other-email") {
					replacement = "another@example.invalid"
				}
				submitTrashIdentityFixture(t, m, id, replacement)
				m.Emit(jobs.JobEvent{JobID: id, Stage: "synthetic", Prompt: "replacement log marker"})
				if strings.HasPrefix(mode, "trash-") {
					fresh = archivePath(move())
				}
			}}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			w := httptest.NewRecorder()
			if group == "" {
				r.Header.Set("X-Account-Record-Version", original.AccountRecordVersion())
				s.jobAction(w, r)
			} else {
				s.accountTrashAPI(w, r)
			}
			if !ran {
				t.Fatal("owner transition did not run inside the page read")
			}
			if mode == "active-updated" {
				if w.Code != 200 || !strings.Contains(w.Body.String(), "original log marker") {
					t.Fatal("live progress invalidated an unchanged owner")
				}
			} else {
				var reply map[string]json.RawMessage
				if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &reply) != nil ||
					reply["logs"] != nil || reply["entries"] != nil || reply["id"] != nil || strings.Contains(w.Body.String(), "marker") {
					t.Errorf("superseded read must return a conflict without page data, HTTP %d", w.Code)
				}
			}
			current := currentAccountRequest(s, http.MethodGet, fresh, nil, s.token)
			if current.Code != 200 || strings.Contains(mode, "email") &&
				(!strings.Contains(current.Body.String(), "replacement log marker") || strings.Contains(current.Body.String(), "original log marker")) {
				t.Fatal("current owner could not read its own history", current.Code)
			}
		})
	}
}

func TestLogPageChecksStableAccountRecordBeforeReading(t *testing.T) {
	s, m, _ := trashConsole(t)
	j := submitTrashIdentityFixture(t, m, "log-owner", "one@example.invalid")
	replacement := *j
	replacement.Email = "two@example.invalid"
	visible := s.publicJob(j)
	if visible["accountRecordVersion"] != j.AccountRecordVersion() {
		t.Error("displayed row has no stable log owner")
	}
	m.Emit(jobs.JobEvent{JobID: j.ID, Stage: "synthetic", Prompt: "current log marker"})
	for _, query := range []string{"?jobId=different", "?before=&before=", "?before=invalid%"} {
		w := currentAccountRequest(s, http.MethodGet, "/api/jobs/"+j.ID+"/logs"+query, nil, s.token)
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "current log marker") {
			t.Error("ambiguous log page exposed a history")
		}
	}
	for _, tc := range []struct {
		versions []string
		want     int
	}{
		{nil, 400}, {[]string{j.AccountRecordVersion()}, 200}, {[]string{replacement.AccountRecordVersion()}, 409},
		{[]string{""}, 400}, {[]string{"invalid owner "}, 400}, {[]string{"a", "a"}, 400},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/jobs/"+j.ID+"/logs", nil)
		for _, version := range tc.versions {
			r.Header.Add("X-Account-Record-Version", version)
		}
		w := httptest.NewRecorder()
		s.jobAction(w, r)
		var reply map[string]any
		if w.Code != tc.want || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
			t.Errorf("log read HTTP %d, want %d", w.Code, tc.want)
		} else if tc.want == 200 && (reply["accountRecordVersion"] != j.AccountRecordVersion() || reply["id"] != j.ID) ||
			tc.want != 200 && (reply["logs"] != nil || reply["entries"] != nil) {
			t.Error("log owner not confirmed or refused read returned log data")
		}
	}
}
