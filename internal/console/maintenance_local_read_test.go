package console

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

const localReadPath = "/api/jobs/download-batch?format=sub2api"

func localReadAccount(j *jobs.Job) map[string]any {
	stamp := j.LastOperationAt
	if stamp.IsZero() {
		stamp = j.UpdatedAt
	}
	return map[string]any{"id": j.ID, "email": j.Email, "createdAt": j.CreatedAt, "lastOperationAt": stamp, "canDownload": j.ResultSaved}
}

func localReadBody(rows ...map[string]any) map[string]any {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row["id"].(string)
	}
	return map[string]any{"ids": ids, "accounts": rows}
}

func assertLocalReadRefusal(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status || w.Header().Get("Content-Disposition") != "" || w.Header().Get("Cache-Control") != "no-store" ||
		strings.Contains(w.Body.String(), "fixture-refresh") || strings.Contains(w.Body.String(), "synthetic-access") {
		t.Fatalf("expected private refusal HTTP %d, got %d, attached=%v", status, w.Code, w.Header().Get("Content-Disposition") != "")
	}
	if status == http.StatusServiceUnavailable && (!strings.Contains(w.Body.String(), "MAINTENANCE_ACTIVE") || !strings.Contains(w.Body.String(), "not_accepted")) {
		t.Error("maintenance refusal lost the admission receipt")
	}
}

func TestMaintenanceLocalReadFollowsAuthenticatedSingleDownload(t *testing.T) {
	s, m := newMonitorTestServer(t)
	saveDownloadGrant(t, s, m, "first", "first@example.test", protocol.DefaultCodexClientID)
	saveDownloadGrant(t, s, m, "second", "second@example.test", protocol.DefaultCodexClientID)
	job, _ := m.Get("first")
	other, _ := m.Get("second")
	waiting, err := m.Submit(jobs.Spec{ID: "waiting", Email: "waiting@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	first, second := localReadAccount(job), localReadAccount(other)
	single := localReadBody(first)
	legacy := map[string]any{"ids": []string{job.ID}}
	batch := localReadBody(first, second)
	post := func(path string, body any) *httptest.ResponseRecorder {
		return frontendRequest(s, http.MethodPost, path, body, s.token)
	}
	check := func(stage string, paused, drained bool, active int) {
		t.Run(stage, func(t *testing.T) {
			for _, format := range []string{"sub2api", "cpa"} {
				t.Run(format, func(t *testing.T) {
					query := "?format=" + format
					get := frontendRequest(s, http.MethodGet, "/api/jobs/first/download"+query, nil, s.token)
					current := post("/api/jobs/download-batch"+query, single)
					for _, response := range []*httptest.ResponseRecorder{get, current} {
						checkDownloadHeaders(t, response, "first@example.test.json", "application/json")
						checkDownloadCredential(t, response.Body.Bytes(), format, "first@example.test", "fixture-refresh-first")
					}
				})
			}
			if !paused {
				checkDownloadHeaders(t, post(localReadPath, legacy), "first@example.test.json", "application/json")
				checkDownloadHeaders(t, post(localReadPath, batch), "credentials.zip", "application/zip")
			} else {
				// Neither duplicate IDs nor a batch with only one saved result
				// qualifies as a confirmed single-account read.
				for _, body := range []any{legacy, batch, localReadBody(first, localReadAccount(waiting)), localReadBody(localReadAccount(waiting)),
					map[string]any{"ids": []string{"first", "first"}, "accounts": []any{first}},
					map[string]any{"ids": []string{"first"}, "jobIds": []string{"first"}, "accounts": []any{first}},
					map[string]any{"ids": []string{"second"}, "accounts": []any{first}}} {
					assertLocalReadRefusal(t, post(localReadPath, body), http.StatusServiceUnavailable)
				}
				for _, path := range []string{"/api/jobs/download-batch", "/api/jobs/export-source", "/api/jobs/delete-batch", "/api/cpa/upload", "/api/sub2api/upload"} {
					assertLocalReadRefusal(t, post(path, single), http.StatusServiceUnavailable)
				}
			}
			state := s.maintenanceStatus()
			if state.Enabled != paused || state.Drained != drained || state.ActiveRequests != active {
				t.Fatalf("unexpected maintenance state enabled=%t drained=%t active=%d", state.Enabled, state.Drained, state.ActiveRequests)
			}
		})
	}
	check("ordinary", false, false, 0)
	finish, err := s.maintenance.Enter()
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if got := post("/api/maintenance", map[string]any{"revision": 0, "enabled": true}); got.Code != 200 {
		t.Fatal("could not start maintenance", got.Code)
	}
	check("draining", true, false, 1)
	finish()
	if !s.maintenanceStatus().Drained {
		t.Fatal("existing request did not drain")
	}
	check("drained", true, true, 0)
	if got := post("/api/maintenance", map[string]any{"revision": 1, "enabled": false}); got.Code != 200 {
		t.Fatal("could not finish maintenance", got.Code)
	}
	check("resumed", false, false, 0)
}

func TestMaintenanceLocalReadRequiresCurrentIdentityAndAuthority(t *testing.T) {
	s, m := newMonitorTestServer(t)
	saveDownloadGrant(t, s, m, "selected", "selected@example.test", protocol.DefaultCodexClientID)
	job, _ := m.Get("selected")
	current := localReadAccount(job)
	if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	s.applyMaintenance()
	if !s.maintenanceStatus().Drained {
		t.Fatal("fixture not drained")
	}
	post := func(row map[string]any) *httptest.ResponseRecorder {
		return frontendRequest(s, http.MethodPost, localReadPath, localReadBody(row), s.token)
	}
	assertLocalReadRefusal(t, frontendRequest(s, http.MethodPost, localReadPath, localReadBody(current), "wrong"), http.StatusForbidden)
	raw, _ := json.Marshal(localReadBody(current))
	req := httptest.NewRequest(http.MethodPost, localReadPath, bytes.NewReader(raw))
	req.Host = "127.0.0.1"
	req.Header.Set("Origin", "https://other.example.invalid")
	req.Header.Set("X-Console-Token", s.token)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	assertLocalReadRefusal(t, w, http.StatusForbidden)
	for key, value := range map[string]any{"email": "different@example.invalid", "createdAt": job.CreatedAt.Add(-time.Nanosecond), "lastOperationAt": current["lastOperationAt"].(time.Time).Add(-time.Nanosecond)} {
		row := maps.Clone(current)
		row[key] = value
		assertLocalReadRefusal(t, post(row), http.StatusConflict)
	}
	for _, key := range []string{"email", "createdAt", "lastOperationAt", "canDownload"} {
		row := maps.Clone(current)
		delete(row, key)
		assertLocalReadRefusal(t, post(row), http.StatusBadRequest)
		row[key] = nil
		assertLocalReadRefusal(t, post(row), http.StatusBadRequest)
	}
	for _, query := range []string{"?format=", "?format=cpa&format=sub2api", "?format=other"} {
		assertLocalReadRefusal(t, frontendRequest(s, http.MethodPost, "/api/jobs/download-batch"+query, localReadBody(current), s.token), http.StatusBadRequest)
	}
	for _, invalid := range []any{nil, []any{}, []any{current, current}} {
		assertLocalReadRefusal(t, frontendRequest(s, http.MethodPost, localReadPath, map[string]any{"ids": []string{job.ID}, "accounts": invalid}, s.token), http.StatusBadRequest)
	}
	for _, kind := range []string{"account", "credential"} {
		row := maps.Clone(current)
		row["type"] = kind
		assertLocalReadRefusal(t, post(row), http.StatusBadRequest)
	}
	checkDownloadHeaders(t, post(current), "selected@example.test.json", "application/json")
	m.UpdateResult(job.ID, false, "")
	assertLocalReadRefusal(t, post(current), http.StatusConflict)
}

func TestMaintenanceLocalReadPreservesRecoveryGate(t *testing.T) {
	s, m, seed, _ := recoveryAPIWithVault(t)
	if err := writeFlowExport(s.cfg.OutputRoot, seed.ID, seed.Email); err != nil {
		t.Fatal(err)
	}
	m.UpdateResult(seed.ID, true, "")
	job, _ := m.Get(seed.ID)
	if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	s.applyMaintenance()
	get := frontendRequest(s, http.MethodGet, "/api/jobs/"+job.ID+"/download?format=sub2api", nil, s.token)
	post := frontendRequest(s, http.MethodPost, localReadPath, localReadBody(localReadAccount(job)), s.token)
	for _, w := range []*httptest.ResponseRecorder{get, post} {
		assertLocalReadRefusal(t, w, http.StatusConflict)
		if !strings.Contains(w.Body.String(), "2FA") {
			t.Fatal("download lost the existing recovery check")
		}
	}
}
