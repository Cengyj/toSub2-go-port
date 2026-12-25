package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func jobMetadataFixture(rows ...map[string]any) map[string]any {
	return map[string]any{"version": 2, "jobs": rows, "trash": []any{}}
}

func writeSummaryOutput(t *testing.T, root, id, email string) {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(jobMetadataFixture(map[string]any{"id": id, "email": email, "status": "imported", "created_at": "2026-12-01T00:00:00Z"}))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "job-meta.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestPublicAccountsSummaryUsesListDiscoveryAndNoOtherProjection(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	const path = "/api/account-summary"
	request := func(want int) {
		t.Helper()
		w := frontendRequest(s, http.MethodGet, path, nil, "synthetic-token")
		var response map[string]int
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response) != 1 || response["total"] != want {
			t.Fatalf("unexpected navigation count or shape, status=%d bytes=%d", w.Code, w.Body.Len())
		}
		if _, ok := response["total"]; !ok {
			t.Fatal("explicit zero missing")
		}
	}
	boot := frontendRequest(s, http.MethodGet, "/api/bootstrap", nil, "")
	var caps struct{ Features map[string]any }
	if json.Unmarshal(boot.Body.Bytes(), &caps) != nil || caps.Features["accountSummary"] != true {
		t.Error("summary not advertised")
	}
	writeSummaryOutput(t, s.cfg.OutputRoot, "summary-local", "first@example.test")
	for _, tc := range []struct {
		method, url, token string
		status             int
	}{
		{"GET", path, "", 403}, {"GET", path + "?page=2", "synthetic-token", 400},
		{"GET", path + "?selection=compact", "synthetic-token", 400}, {"POST", path, "synthetic-token", 404},
	} {
		w := frontendRequest(s, tc.method, tc.url, nil, tc.token)
		if w.Code != tc.status || len(s.jobs.List()) != 0 {
			t.Fatalf("invalid %s performed discovery or status=%d", tc.method, w.Code)
		}
	}
	if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	request(0)
	if len(s.jobs.List()) != 0 || s.maintenance.Status().ActiveRequests != 0 {
		t.Fatal("discovery during maintenance")
	}
	if err := s.maintenance.Change(t.Context(), false, 1); err != nil {
		t.Fatal(err)
	}
	request(1)
	writeSummaryOutput(t, s.cfg.OutputRoot, "summary-peer", "second@example.test")
	// Full and summary reads share the original two-second discovery gate.
	request(1)
	full := frontendRequest(s, "GET", "/api/jobs?selection=compact&page=1", nil, "synthetic-token")
	if full.Code != 200 || len(s.jobs.List()) != 1 {
		t.Fatal("page bypassed discovery throttle")
	}
	time.Sleep(2050 * time.Millisecond)
	request(2)
	if n, err := s.jobs.TrashAccounts(t.Context(), []string{"summary-peer"}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	request(1)
	trash := s.jobs.ListTrash()
	if len(trash) != 1 {
		t.Fatal("missing trash entry")
	}
	if n, err := s.jobs.RestoreTrash(t.Context(), []string{trash[0].ID}); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	request(2)
	if s.maintenance.Status().ActiveRequests != 0 {
		t.Fatal("discovery did not release admission")
	}
}

func TestPublicAccountsSummaryCanceledRequestSkipsDiscovery(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	writeSummaryOutput(t, s.cfg.OutputRoot, "summary-cancel", "cancel@example.test")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s.syncOutputs(ctx, false)
	if len(s.jobs.List()) != 0 || s.maintenance.Status().ActiveRequests != 0 {
		t.Fatal("canceled request admitted an import")
	}
}

func TestPublicAccountsSummaryDoesNotHideFailedDiscoveryDuringThrottle(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	writeSummaryOutput(t, s.cfg.OutputRoot, "summary-blocked", "blocked@example.test")
	// An occupied destination rejects the real metadata replacement.
	path := filepath.Join(s.cfg.OutputRoot, "job-meta.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	for _, read := range []string{"/api/account-summary", "/api/jobs?selection=compact&page=1"} {
		res := frontendRequest(s, "GET", read, nil, "synthetic-token")
		var got struct {
			DiscoveryIncomplete bool
			Total               int
		}
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &got) != nil || !got.DiscoveryIncomplete || got.Total != 0 || len(s.jobs.List()) != 0 {
			t.Error("failed discovery was reported as a current account count")
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.syncOutputs(t.Context(), true)
	res := frontendRequest(s, "GET", "/api/account-summary", nil, "synthetic-token")
	var got struct {
		DiscoveryIncomplete bool
		Total               int
	}
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &got) != nil || got.DiscoveryIncomplete || got.Total != 1 || len(s.jobs.List()) != 1 {
		t.Fatal("confirmed local discovery did not clear warning")
	}
}

func TestPublicAccountsCanceledPageDoesNotPublishRetainedRows(t *testing.T) {
	s := localReadConsole(t, 0, 45)
	writeSummaryOutput(t, s.cfg.OutputRoot, "cancel-page", "cancel-page@example.test")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct{ method, route, body string }{
		{"GET", "/api/jobs?page=1", ""},
		{"GET", "/api/jobs?selection=compact&page=1", ""},
		{"POST", "/api/jobs/query?selection=compact", `{"page":1,"emails":["scale-0000@example.test"]}`},
		{"GET", "/api/account-summary", ""},
	} {
		req := httptest.NewRequestWithContext(ctx, tc.method, tc.route, strings.NewReader(tc.body))
		req.Header.Set("X-Console-Token", "synthetic-token")
		req.Header.Set("Content-Type", "application/json")
		req.Host = "127.0.0.1"
		res := httptest.NewRecorder()
		s.Handler().ServeHTTP(res, req)
		if res.Body.Len() != 0 || len(s.jobs.List()) != 45 || s.maintenance.Status().ActiveRequests != 0 {
			t.Errorf("%s published canceled read or imported new rows, body=%d", tc.route, res.Body.Len())
		}
	}
}
