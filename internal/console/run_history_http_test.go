package console

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/store"
)

const historyReadPath = "/api/inventory/runs?target=sub2api&operationId=&page=1&pageSize=15"

// Only the production read handlers are exposed. No scheduler, monitor,
// external client, or platform credential store is started by this fixture.
func localReadConsole(t testing.TB, count, accounts int) *Server {
	t.Helper()
	root := t.TempDir()
	disk, err := store.New(root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "inventory-control-v1", "sub2api", "runs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		at := time.Unix(1700000000+int64(i), 0).UTC()
		run := replenish.Run{Schema: 1, Target: "sub2api", OperationID: fmt.Sprintf("local-%08d", i), At: at, FinishedAt: at.Add(time.Second), Action: "preview", Code: "plan_ready"}
		data, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, run.OperationID+".json")
		if runtime.GOOS == "windows" {
			err = privatefile.Write(t.Context(), file, data)
		} else {
			err = os.WriteFile(file, data, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	m := jobs.NewManager(t.Context(), 20, disk, nil)
	vault := credentials.NewMemoryStore()
	m.SetCredentialStore(vault)
	if accounts > 0 {
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		rows := make([]map[string]any, accounts)
		for n := range rows {
			logs := make([]string, 20)
			for i := range logs {
				logs[i] = "Synthetic completed operation; no private data"
			}
			rows[n] = map[string]any{"id": fmt.Sprintf("scale-%04d", n), "email": fmt.Sprintf("scale-%04d@example.test", n), "created_at": at.Add(time.Duration(n) * time.Second), "updated_at": at, "status": "imported", "authorization_method": "chatgpt", "logs": logs}
		}
		if err := disk.WriteJSON(t.Context(), "job-meta.json", map[string]any{"version": 2, "jobs": rows, "trash": []any{}}); err != nil {
			t.Fatal(err)
		}
		if err := m.Restore(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	s := NewServer(config.Config{OutputRoot: root, StartupToken: "synthetic-token"}, m, embed.FS{}, nil, vault)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := errors.Join(s.CloseContext(ctx), m.Shutdown(ctx)); err != nil {
			t.Error(err)
		}
	})
	if err := s.InitializationError(); err != nil {
		t.Fatal(err)
	}
	return s
}

func verifyHistoryRead(t testing.TB, body []byte, count int) {
	t.Helper()
	var page struct {
		Total int             `json:"total"`
		Items []replenish.Run `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil || page.Total != count || page.Items == nil || len(page.Items) != min(15, count) {
		t.Fatalf("history response total=%d rows=%d err=%v", page.Total, len(page.Items), err)
	}
	for i, row := range page.Items {
		if row.OperationID != fmt.Sprintf("local-%08d", count-1-i) || row.Target != "sub2api" || row.Code != "plan_ready" || row.FinishedAt.IsZero() {
			t.Fatalf("history mismatch at row %d", i)
		}
	}
}

func TestRunHistoryHTTPReadBoundary(t *testing.T) {
	s := localReadConsole(t, 37, 0)
	for _, count := range []int{37, 37} {
		res := frontendRequest(s, http.MethodGet, historyReadPath, nil, "synthetic-token")
		if res.Code != 200 || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(res.Code)
		}
		verifyHistoryRead(t, res.Body.Bytes(), count)
	}
	if res := frontendRequest(s, http.MethodGet, historyReadPath, nil, ""); res.Code != 403 {
		t.Fatal("private read accepted without token", res.Code)
	}
	file := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", "local-00000000.json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), file, []byte("{")); err != nil {
		t.Fatal(err)
	}
	res := frontendRequest(s, http.MethodGet, historyReadPath, nil, "synthetic-token")
	if res.Code < 500 || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("off-page corruption appeared successful", res.Code)
	}
	if err := privatefile.Write(t.Context(), file, data); err != nil {
		t.Fatal(err)
	}
	res = frontendRequest(s, http.MethodGet, historyReadPath, nil, "synthetic-token")
	if res.Code != 200 {
		t.Fatal("repair was invisible", res.Code)
	}
	verifyHistoryRead(t, res.Body.Bytes(), 37)
}

func BenchmarkLocalRunHistoryHTTP(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("rows-%d", n), func(b *testing.B) {
			s := localReadConsole(b, n, 0)
			server := httptest.NewServer(s.Handler())
			defer server.Close()
			client := server.Client()
			client.Timeout = 15 * time.Second
			read := func() ([]byte, int64) {
				req, err := http.NewRequestWithContext(b.Context(), "GET", server.URL+historyReadPath, nil)
				if err != nil {
					b.Fatal(err)
				}
				req.Header.Set("X-Console-Token", "synthetic-token")
				start := time.Now()
				response, err := client.Do(req)
				if err != nil {
					b.Fatal(err)
				}
				body, err := io.ReadAll(response.Body)
				err = errors.Join(err, response.Body.Close())
				elapsed := time.Since(start).Nanoseconds()
				if err != nil || response.StatusCode != 200 || response.Header.Get("Cache-Control") != "no-store" {
					b.Fatal(response.StatusCode, err)
				}
				return body, elapsed
			}
			first, _ := read()
			verifyHistoryRead(b, first, n)
			var samples []int64
			b.ReportAllocs()
			for b.Loop() {
				body, elapsed := read()
				b.StopTimer()
				verifyHistoryRead(b, body, n)
				if !slices.Equal(first, body) {
					b.Fatal("response changed during steady reads")
				}
				samples = append(samples, elapsed)
				b.StartTimer()
			}
			slices.Sort(samples)
			b.ReportMetric(float64(samples[len(samples)/2]), "p50-ns")
			b.ReportMetric(float64(samples[(len(samples)-1)*95/100]), "p95-ns")
			b.ReportMetric(float64(len(first)), "response-B")
		})
	}
}
