package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// Explicit Chrome opt-in. The virtual clock used for behavioral fixtures would
// hide real network, rendering and scheduling costs, so this page uses real time.
func TestFrontendLocalReadTimingInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "read-timing.jsx")
	s := localReadConsole(t, 10000, 1000)
	file := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", "local-00000000.json")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var history, accounts, unexpected atomic.Int32
	type metrics struct {
		Failed, Cold, HistoryBytes, AccountBytes               int
		History, Parse, Accounts, AccountParse, Render, Select []int
	}
	var result metrics
	done := make(chan struct{})
	var captured atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; object-src 'none'")
		switch r.Method + " " + r.URL.Path {
		case "GET /":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><meta charset="utf-8"><iframe width="1280" height="850" title="Synthetic viewport" src="/fixture"></iframe>`)
		case "GET /fixture":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/app.css"><div id="root"></div><script src="/app.js"></script>`)
		case "GET /app.js", "GET /app.css":
			name := strings.TrimPrefix(r.URL.Path, "/")
			w.Header().Set("Content-Type", map[string]string{"app.js": "application/javascript", "app.css": "text/css"}[name])
			_, _ = w.Write(assets[name])
		case "GET /favicon.ico":
			w.WriteHeader(http.StatusNoContent)
		case "GET /api/pool-monitor/runs":
			n := history.Add(1)
			expectedPage := "1"
			if n >= 42 {
				expectedPage = "2"
			}
			q := r.URL.Query()
			if q.Get("target") != "sub2api" || q.Get("operationId") != "" || q.Get("pageSize") != "15" || q.Get("page") != expectedPage {
				unexpected.Add(1)
			}
			// Exercise a genuine page-external failure and repair, after timing.
			if n == 43 || n == 44 {
				raw := original
				if n == 43 {
					raw = []byte("{")
				}
				if err := privatefile.Write(r.Context(), file, raw); err != nil {
					unexpected.Add(1)
				}
			}
			s.Handler().ServeHTTP(w, r)
		case "GET /api/jobs":
			accounts.Add(1)
			if r.URL.Query().Get("selection") != "compact" || r.URL.Query().Get("page") != "1" {
				unexpected.Add(1)
			}
			s.Handler().ServeHTTP(w, r)
		case "POST /capture":
			if !captured.CompareAndSwap(false, true) {
				unexpected.Add(1)
				w.WriteHeader(409)
				return
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&result) != nil || decoder.Decode(new(any)) != io.EOF {
				unexpected.Add(1)
			}
			w.WriteHeader(http.StatusNoContent)
			close(done)
		default:
			unexpected.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	report, err := runFrontendBrowserPaced(ctx, frontendBrowserPacedOptions{Executable: *uploadBrowser, Profile: t.TempDir(), URL: server.URL + "/", Terminal: done, RealTime: true, Stdout: &protectedBrowserOutput{}, Stderr: &protectedBrowserOutput{}})
	if err != nil {
		t.Fatal("isolated real clock", err)
	}
	if report.GrantedMS != 0 || report.ExpiredMS != 0 {
		t.Fatal("virtual time affected timing")
	}
	select {
	case <-done:
	default:
		t.Fatal("missing capture")
	}
	if result.Failed != 0 || history.Load() != 44 || accounts.Load() != 41 || unexpected.Load() != 0 || result.Cold <= 0 || result.HistoryBytes <= 0 || result.AccountBytes <= 0 {
		t.Fatalf("fixture phase=%d history=%d accounts=%d unexpected=%d", result.Failed, history.Load(), accounts.Load(), unexpected.Load())
	}
	for _, values := range [][]int{result.History, result.Parse, result.Accounts, result.AccountParse, result.Render, result.Select} {
		if len(values) != 40 {
			t.Fatal("missing latency samples")
		}
		for _, value := range values {
			if value < 0 || value > 12_000_000 {
				t.Fatal("invalid duration")
			}
		}
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(fmt.Sprintf("real-clock-us %s", data))
}
