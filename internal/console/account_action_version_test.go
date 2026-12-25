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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

func selectedActionPost(s *Server, path, body string, headers http.Header) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/jobs/"+path, strings.NewReader(body))
	r.Host = "127.0.0.1"
	r.Header.Set("X-Console-Token", s.token)
	r.Header.Set("Content-Type", "application/json")
	for key, values := range headers {
		for _, v := range values {
			r.Header.Add(key, v)
		}
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func actionMetadata(t *testing.T, root string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "job-meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// No worker is started. A stale command must not mutate even the local queue.
func TestAccountActionCannotFollowReusedID(t *testing.T) {
	for _, action := range []string{"retry", "relogin", "regenerate", "setup-2fa", "complete-2fa", "add-password", "cancel", "relogin-batch", "setup-2fa-batch", "add-password-batch", "reauthorize-batch"} {
		t.Run(action, func(t *testing.T) {
			s, m, root := trashConsole(t)
			first := submitTrashIdentityFixture(t, m, "original", "original@synthetic.invalid")
			other := submitTrashIdentityFixture(t, m, "other", "other@synthetic.invalid")
			if _, err := m.TrashAccounts(t.Context(), []string{first.ID}); err != nil {
				t.Fatal(err)
			}
			if _, err := m.PurgeTrash(t.Context(), []string{m.ListTrash()[0].ID}); err != nil {
				t.Fatal(err)
			}
			current := submitTrashIdentityFixture(t, m, first.ID, "new@synthetic.invalid")
			path, body := first.ID+"/"+action, "{}"
			headers := http.Header{"X-Account-Version": {first.AccountVersion()}}
			if strings.HasSuffix(action, "-batch") {
				path, headers = action, nil
				body = accountInsightJSON(t, map[string]any{"ids": []string{other.ID, first.ID}, "accountVersions": map[string]string{other.ID: other.AccountVersion(), first.ID: first.AccountVersion()}})
			}
			if action == "cancel" {
				var err error
				if current, err = m.Retry(current.ID); err != nil {
					t.Fatal(err)
				}
				headers = http.Header{"X-Account-Record-Version": {first.AccountRecordVersion()}, "X-Account-Operation-At": {current.AccountOperationTime().Format(time.RFC3339Nano)}}
			}
			before := actionMetadata(t, root)
			w := selectedActionPost(s, path, body, headers)
			got, _ := m.Get(current.ID)
			peer, _ := m.Get(other.ID)
			if w.Code != 409 || !bytes.Equal(before, actionMetadata(t, root)) || got.Status != current.Status || peer.Status != other.Status || strings.Contains(w.Body.String(), current.Email) {
				t.Fatalf("stale action returned HTTP %d, status %s/%s, metadata changed=%t", w.Code, got.Status, peer.Status, !bytes.Equal(before, actionMetadata(t, root)))
			}
		})
	}
}

func TestAccountActionVersionsAreCompleteAndSurviveOnlyDisplayEdits(t *testing.T) {
	s, m, root := trashConsole(t)
	a := submitTrashIdentityFixture(t, m, "a", "alpha@synthetic.invalid")
	b := submitTrashIdentityFixture(t, m, "b", "beta@synthetic.invalid")
	when := time.Date(2032, 3, 6, 0, 0, 0, 0, time.UTC)
	if _, err := m.SetManualExpiryContext(t.Context(), a.ID, &when); err != nil {
		t.Fatal(err)
	}
	before := actionMetadata(t, root)
	for _, versions := range []any{nil, []any{}, map[string]any{}, map[string]any{"a": a.AccountVersion()}, map[string]any{"a": a.AccountVersion(), "b": nil}, map[string]any{"a": a.AccountVersion(), "b": ""}, map[string]any{"a": a.AccountVersion(), "b": b.AccountVersion(), "c": "other"}} {
		body := accountInsightJSON(t, map[string]any{"ids": []string{a.ID, b.ID}, "accountVersions": versions})
		if got := selectedActionPost(s, "relogin-batch", body, nil); got.Code != 400 || !bytes.Equal(before, actionMetadata(t, root)) {
			t.Fatalf("incomplete version binding: %d", got.Code)
		}
	}
	for _, values := range [][]string{nil, {""}, {a.AccountVersion(), a.AccountVersion()}} {
		if got := selectedActionPost(s, "a/retry", "{}", http.Header{"X-Account-Version": values}); got.Code != 400 || !bytes.Equal(before, actionMetadata(t, root)) {
			t.Fatalf("ambiguous version binding: %d", got.Code)
		}
	}
	if got := selectedActionPost(s, "relogin-batch", accountInsightJSON(t, map[string]any{"ids": []string{a.ID, b.ID}}), nil); got.Code != http.StatusBadRequest || !bytes.Equal(before, actionMetadata(t, root)) {
		t.Fatal("unbound batch was accepted", got.Code)
	}
	good := accountInsightJSON(t, map[string]any{"ids": []string{a.ID, b.ID}, "accountVersions": map[string]string{"a": a.AccountVersion(), "b": b.AccountVersion()}})
	if got := selectedActionPost(s, "relogin-batch", good, nil); got.Code != 200 {
		t.Fatalf("display edit blocked original scope: %d", got.Code)
	}
	after := actionMetadata(t, root)
	for _, id := range []string{a.ID, b.ID} {
		if j, _ := m.Get(id); j.Status != jobs.StatusQueued {
			t.Fatal("accepted scope not queued")
		}
	}
	if got := selectedActionPost(s, "relogin-batch", good, nil); got.Code != 409 || !bytes.Equal(after, actionMetadata(t, root)) {
		t.Fatalf("queue replay: %d", got.Code)
	}
}

func TestCancelAllUsesActualOwnershipAcrossDirectoryAndCompactPages(t *testing.T) {
	s, m, root := trashConsole(t)
	a, err := m.Submit(jobs.Spec{ID: "pending-a", Email: "alpha@synthetic.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) string {
		t.Helper()
		page := readDirectory(t, s, http.MethodGet, path, nil)
		scope, _ := page["cancellation"].(map[string]any)
		version, _ := scope["version"].(string)
		if scope["count"] != float64(1) || version == "" {
			t.Errorf("%s did not report the one outstanding operation", path)
			return "missing-version"
		}
		return version
	}
	scope := read("/api/jobs?selection=compact")
	if scope != read("/api/account-directory?type=accounts") {
		t.Fatal("directory disagrees with account page")
	}
	if !m.Cancel(a.ID) {
		t.Fatal("fixture did not remove the original queue entry")
	}
	b, err := m.Submit(jobs.Spec{ID: "pending-b", Email: "beta@synthetic.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	current := read("/api/jobs?selection=compact")
	if current == scope {
		t.Error("equal counts cannot identify the cancellation scope")
	}
	before := actionMetadata(t, root)
	stop := func(values ...string) *httptest.ResponseRecorder {
		return selectedActionPost(s, "cancel-all", "", http.Header{"X-Account-Cancellation-Version": values})
	}
	res := stop(scope)
	after, _ := m.Get(b.ID)
	if res.Code != 409 || after.Status != jobs.StatusQueued || !bytes.Equal(before, actionMetadata(t, root)) {
		t.Fatalf("old stop-all button affected replacement queue: HTTP %d status %s", res.Code, after.Status)
	}
	if stop().Code != 400 || stop("").Code != 400 || stop(current, current).Code != 400 || !bytes.Equal(before, actionMetadata(t, root)) {
		t.Fatal("ambiguous scope was accepted")
	}
	if stop(current).Code != 200 {
		t.Fatal("current cancellation refused")
	}
	if j, _ := m.Get(b.ID); j.Status != jobs.StatusCanceled {
		t.Fatal("current operation not canceled")
	}
	if stop(current).Code != 409 || stop("empty").Code != 409 {
		t.Fatal("replayed cancellation was accepted")
	}
}

func TestCancelAllScopeIncludesPendingNonRepresentative(t *testing.T) {
	s, m, _ := trashConsole(t)
	first, err := m.Submit(jobs.Spec{ID: "older", Email: "shared@synthetic.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	submitTrashIdentityFixture(t, m, "newer", first.Email)
	for _, path := range []string{"/api/jobs?selection=compact", "/api/account-directory?type=accounts"} {
		page := readDirectory(t, s, http.MethodGet, path, nil)
		scope, _ := page["cancellation"].(map[string]any)
		stats := page["stats"].(map[string]any)
		if page["total"] != float64(1) || stats["queued"] != float64(0) || scope["count"] != float64(1) {
			t.Fatalf("queue owner hidden behind representative: total %v, queued representatives %v, cancellation %v", page["total"], stats["queued"], scope["count"])
		}
	}
}

func TestStopRequestChecksEachNewRestartDuringSameWorker(t *testing.T) {
	for _, mode := range []string{"single", "all"} {
		t.Run(mode, func(t *testing.T) {
			s, m, root := trashConsole(t)
			entered, hold := make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(hold) })
			t.Cleanup(func() { finish(); _ = m.Shutdown(context.Background()) })
			var calls atomic.Int32
			m.SetRunner(func(ctx context.Context, _ *jobs.Job, _ func(jobs.JobEvent)) error {
				if calls.Add(1) == 1 {
					close(entered)
					<-ctx.Done()
					<-hold
					return ctx.Err()
				}
				return nil
			})
			job, err := m.Submit(jobs.Spec{ID: "restart", Email: "restart@synthetic.invalid"})
			if err != nil {
				t.Fatal(err)
			}
			m.Start()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("original runner did not enter")
			}
			capture := func() (http.Header, string) {
				t.Helper()
				j := readDirectory(t, s, http.MethodGet, "/api/jobs/"+job.ID, nil)
				h := http.Header{}
				for header, key := range map[string]string{
					"X-Account-Record-Version":  "accountRecordVersion",
					"X-Account-Operation-At":    "lastOperationAt",
					"X-Account-Restart-Version": "restartVersion",
				} {
					if v, ok := j[key].(string); ok {
						h.Set(header, v)
					}
				}
				d := readDirectory(t, s, http.MethodGet, "/api/jobs?selection=compact", nil)
				scope := d["cancellation"].(map[string]any)
				if scope["count"] != float64(1) {
					t.Fatal("pending restart was counted as two runners")
				}
				return h, scope["version"].(string)
			}
			stop := func(h http.Header, scope string) int {
				if mode == "single" {
					return selectedActionPost(s, job.ID+"/cancel", "", h).Code
				}
				return selectedActionPost(s, "cancel-all", "", http.Header{"X-Account-Cancellation-Version": {scope}}).Code
			}
			row, scope := capture()
			for _, v := range []string{"synthetic-edit-A", "synthetic-edit-B", "synthetic-edit-A"} {
				resp := frontendRequest(s, "POST", "/api/jobs", map[string]any{"email": job.Email, "password": v}, s.token)
				if resp.Code != 200 {
					t.Fatalf("update did not reach the in-flight worker: HTTP %d", resp.Code)
				}
				before := actionMetadata(t, root)
				if status := stop(row, scope); status != 409 || !bytes.Equal(before, actionMetadata(t, root)) {
					t.Fatalf("stale confirmation withdrew a different restart: HTTP %d", status)
				}
				old := row.Get("X-Account-Restart-Version")
				row, scope = capture()
				revision := row.Get("X-Account-Restart-Version")
				var saved struct {
					Job struct{ RestartVersion string }
				}
				if revision == "" || revision == old || json.Unmarshal(resp.Body.Bytes(), &saved) != nil || saved.Job.RestartVersion != revision {
					t.Fatal("command and row do not identify the same replacement")
				}
			}
			if mode == "single" {
				for _, values := range [][]string{{""}, {"0"}, {"01"}, {"-1"}, {"1", "1"}, {"18446744073709551616"}} {
					bad := row.Clone()
					bad["X-Account-Restart-Version"] = values
					if stop(bad, scope) != 400 {
						t.Fatal("malformed restart selection was downgraded")
					}
				}
			}
			if code := stop(row, scope); code != 200 {
				t.Fatalf("new confirmation could not stop the requested restart: HTTP %d", code)
			}
			finish()
			waitConsoleState(t, m, job.ID, func(*jobs.Job) bool { return m.ActivitySnapshot().Drained })
			if calls.Load() != 1 {
				t.Fatal("withdrawn restart still ran")
			}
		})
	}
}

func TestWaitingAccountReadRejectsWrongOwnerOrRun(t *testing.T) {
	s, m, _ := trashConsole(t)
	j, err := m.Submit(jobs.Spec{ID: "waiting", Email: "waiting@synthetic.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	const marker = "synthetic-private-marker"
	if err := m.UpdateTOTPSetup(j.ID, marker, "", "", false); err != nil {
		t.Fatal(err)
	}
	m.Emit(jobs.JobEvent{JobID: j.ID, Stage: "totp_setup_otp", Status: jobs.StatusWaitingInput})
	stamp := j.AccountOperationTime().UTC().Format(time.RFC3339Nano)
	for _, tc := range []struct {
		label, record, at string
		want              int
	}{
		{"other-record", "different-record", stamp, 409},
		{"other-operation", j.AccountRecordVersion(), j.AccountOperationTime().Add(time.Nanosecond).Format(time.RFC3339Nano), 409},
		{"partial", j.AccountRecordVersion(), "", 400},
		{"current", j.AccountRecordVersion(), stamp, 200},
	} {
		t.Run(tc.label, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/jobs/"+j.ID+"/totp-setup", nil)
			req.Host = "127.0.0.1"
			req.Header.Set("X-Console-Token", s.token)
			req.Header.Set("X-Account-Record-Version", tc.record)
			if tc.at != "" {
				req.Header.Set("X-Account-Operation-At", tc.at)
			}
			res := httptest.NewRecorder()
			s.Handler().ServeHTTP(res, req)
			if res.Code != tc.want || res.Header().Get("Cache-Control") != "no-store" || res.Code != 200 && strings.Contains(res.Body.String(), marker) {
				t.Fatalf("incorrect disclosure boundary: HTTP %d", res.Code)
			}
			if res.Code == 200 && (!strings.Contains(res.Body.String(), j.AccountRecordVersion()) || !strings.Contains(res.Body.String(), stamp)) {
				t.Fatal("current reply lacked record and operation binding")
			}
		})
	}
}
