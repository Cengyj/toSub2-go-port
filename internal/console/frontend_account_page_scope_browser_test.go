package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/settings"
)

// One clock and driver for both trees. In paired runs the opening tree has no
// driver yet, so resolve its two production imports against that tree.
func accountScopeAssets(t *testing.T) map[string][]byte {
	t.Helper()
	driver := os.Getenv("TOSUB2_APP_DRIVER")
	if driver == "" {
		return inventoryBrowserAssets(t, "account-page-scope.jsx")
	}
	data, err := os.ReadFile(driver)
	if err != nil {
		t.Fatal(err)
	}
	web, err := filepath.Abs("../../web")
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(t.TempDir(), "driver.jsx")
	source := strings.ReplaceAll(string(data), `"../src/`, `"`+filepath.ToSlash(web)+"/src/")
	if err := os.WriteFile(entry, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Join(web, "test"), entry)
	if err != nil {
		t.Fatal(err)
	}
	return inventoryBrowserAssets(t, filepath.ToSlash(rel))
}

type accountWindow struct {
	Page                                     string
	StartupUS, WindowUS, FrameUS, VerifiedUS int
}

type accountTraffic struct {
	Requests int
	Bytes    int
}

func TestFrontendAccountPageScopeInBrowser(t *testing.T) {
	if *uploadBrowser == "" {
		t.Skip("opt-in isolated real-clock Chrome")
	}
	count, pages, changes := 1, "monitor", 1
	if v := os.Getenv("TOSUB2_APP_CHANGES"); v != "" {
		changes, _ = strconv.Atoi(v)
	}
	if changes != 1 && changes != 40 {
		t.Fatal("bad change count")
	}
	if v := os.Getenv("TOSUB2_APP_WINDOWS"); v != "" {
		count, _ = strconv.Atoi(v)
	}
	if v := os.Getenv("TOSUB2_APP_PAGES"); v != "" {
		pages = v
	}
	if count < 1 || count > 40 {
		t.Fatal("bad window count")
	}
	names := strings.Split(pages, ",")
	for i, name := range names {
		switch name {
		case "inventory":
			// The separate inventory route now redirects to accounts. Keep
			// old invocations usable, reporting the real history tab tested.
			names[i] = "records"
		case "records", "settings", "monitor", "trash":
		default:
			t.Fatal("unsupported page")
		}
	}
	pages = strings.Join(names, ",")
	initial := names[0]
	if initial == "records" {
		initial = "monitor"
	}
	assets := accountScopeAssets(t)
	s := localReadConsole(t, 0, 1000)
	// No platform protector or persisted application directory is available.
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
	savedPolicy, err := os.ReadFile(s.poolMonitorFile())
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	var mu sync.Mutex
	var unexpected, changed int
	validators := make(map[string]string)
	var result struct {
		Results []accountWindow
		Changes []int
		Failed  int
	}
	traffic := map[string]map[string]accountTraffic{}
	done := make(chan struct{})
	allowed := map[string]bool{
		"/api/bootstrap": true, "/api/account-directory": true, "/api/account-directory/summary": true,
		"/api/account-insights/settings": true, "/api/account-insights/status": true, "/api/account-insights": true,
		"/api/account-trash/settings": true, "/api/account-trash": true,
		"/api/account-quality/settings": true, "/api/account-quality": true,
		"/api/inventory/targets/sub2api": true, "/api/inventory/targets/cpa": true,
		"/api/maintenance": true, "/api/pool-monitor": true, "/api/pool-monitor/runs": true,
		"/api/sub2api/monitor": true, "/api/cpa/settings": true,
		"/api/integration-settings/sms": true, "/api/integration-settings/mail": true,
		"/api/integration-settings/proxy": true, "/api/integration-settings/sub2api": true,
	}
	fixture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; object-src 'none'")
		path := r.URL.Path
		switch r.Method + " " + path {
		case "GET /":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><iframe width="1280" height="850" title="Synthetic viewport" src="/fixture?count=%d&amp;changes=%d&amp;pages=%s#%s"></iframe>`, count, changes, url.QueryEscape(pages), initial)
		case "GET /fixture":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/app.css"><div id="root"></div><script src="/app.js"></script>`)
		case "GET /app.js", "GET /app.css":
			name := strings.TrimPrefix(path, "/")
			w.Header().Set("Content-Type", map[string]string{"app.js": "application/javascript", "app.css": "text/css"}[name])
			_, _ = w.Write(assets[name])
		case "GET /favicon.ico":
			w.WriteHeader(204)
		case "POST /fixture/discover", "POST /fixture/move", "POST /fixture/restore":
			mu.Lock()
			defer mu.Unlock()
			if changed >= changes*3 || path != []string{"/fixture/discover", "/fixture/move", "/fixture/restore"}[changed%3] {
				unexpected++
				w.WriteHeader(409)
				return
			}
			var err error
			id := fmt.Sprintf("local-browser-%04d", changed/3)
			n := 1
			switch changed % 3 {
			case 0:
				dir := filepath.Join(s.cfg.OutputRoot, id)
				if err = os.Mkdir(dir, 0700); err == nil {
					err = os.WriteFile(filepath.Join(dir, "job-meta.json"), []byte(fmt.Sprintf(`{"id":"%s","email":"%s@example.test","status":"imported","created_at":"2026-12-01T00:00:%02dZ"}`, id, id, changed/3)), 0600)
				}
			case 1:
				n, err = s.jobs.TrashAccounts(r.Context(), []string{id})
			case 2:
				entries := s.jobs.ListTrash()
				if len(entries) != 1 {
					w.WriteHeader(409)
					return
				}
				n, err = s.jobs.RestoreTrash(r.Context(), []string{entries[0].ID})
			}
			if err != nil || n != 1 {
				unexpected++
				w.WriteHeader(500)
				return
			}
			changed++
			w.WriteHeader(204)
		case "POST /capture":
			mu.Lock()
			defer mu.Unlock()
			select {
			case <-done:
				unexpected++
				w.WriteHeader(409)
				return
			default:
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&result) != nil || decoder.Decode(new(any)) != io.EOF {
				unexpected++
			}
			w.WriteHeader(204)
			close(done)
		default:
			phase := r.Header.Get("X-Fixture-Phase")
			query := r.URL.Query()
			wrongPage := path == "/api/account-directory" && (query.Get("type") != "all" || query.Get("page") != "1" || query.Get("pageSize") != "20")
			if !allowed[path] || phase == "" || r.Method != http.MethodGet || wrongPage {
				mu.Lock()
				unexpected++
				mu.Unlock()
				t.Errorf("unexpected local route %s", path)
				http.NotFound(w, r)
				return
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, r)
			mu.Lock()
			valid := res.Code == http.StatusOK
			if strings.HasPrefix(path, "/api/inventory/targets/") || path == "/api/pool-monitor/runs" {
				key := r.URL.RequestURI()
				tag := res.Header().Get("ETag")
				switch res.Code {
				case http.StatusOK:
					// Only the representation actually read in this view may be revalidated.
					body := bytes.TrimSuffix(res.Body.Bytes(), []byte{'\n'})
					valid = tag == fmt.Sprintf(`"%x"`, sha256.Sum256(body))
					validators[key] = tag
				case http.StatusNotModified:
					match := r.Header.Values("If-None-Match")
					valid = tag != "" && tag == validators[key] && len(match) == 1 && match[0] == tag && res.Body.Len() == 0
				}
				valid = valid && r.Header.Get("X-Inventory-Validate") == "1"
			}
			if !valid || res.Header().Get("Cache-Control") != "no-store" {
				unexpected++
				t.Errorf("local route %s status %d", path, res.Code)
			}
			if traffic[phase] == nil {
				traffic[phase] = map[string]accountTraffic{}
			}
			rec := traffic[phase][path]
			rec.Requests++
			rec.Bytes += res.Body.Len()
			traffic[phase][path] = rec
			mu.Unlock()
			for key, values := range res.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(res.Code)
			_, _ = w.Write(res.Body.Bytes())
		}
	})
	server := httptest.NewServer(fixture)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Duration(60+16*len(names)*count+18*changes)*time.Second)
	defer cancel()
	report, err := runFrontendBrowserPaced(ctx, frontendBrowserPacedOptions{Executable: *uploadBrowser, Profile: t.TempDir(), URL: server.URL + "/", Terminal: done, RealTime: true, Stdout: &protectedBrowserOutput{}, Stderr: &protectedBrowserOutput{}})
	if err != nil || report.GrantedMS != 0 || report.ExpiredMS != 0 {
		t.Fatal("isolated real clock", err)
	}
	server.Close()
	if current, err := os.ReadFile(s.poolMonitorFile()); err != nil || !bytes.Equal(current, savedPolicy) {
		t.Fatal("browsing changed the monitor policy", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if result.Failed != 0 || unexpected != 0 || changed != changes*3 || len(result.Changes) != changes*3 || len(result.Results) != count*len(names) {
		t.Fatalf("window validation stage=%d unexpected=%d changes=%d windows=%d", result.Failed, unexpected, changed, len(result.Results))
	}
	for i, item := range result.Results {
		phase := strconv.Itoa(i)
		idle := traffic[phase+"-idle"]
		start, back := traffic[phase+"-start"], traffic[phase+"-return"]
		data := map[string]any{"window": item, "start": start, "idle": idle, "return": back}
		raw, _ := json.Marshal(data)
		t.Logf("app-window %s", raw)
		reads := idle["/api/account-directory/summary"].Requests
		if item.Page != names[i%len(names)] || item.StartupUS <= 0 || item.WindowUS < 9999000 || item.WindowUS > 10500000 || item.FrameUS <= 0 || item.VerifiedUS < item.FrameUS ||
			reads < 8 || reads > 12 || start["/api/account-directory"].Requests != 0 || idle["/api/account-directory"].Requests != 0 || back["/api/account-directory"].Requests != 1 {
			t.Fatalf("invalid observation window %d", i)
		}
		if (item.Page == "monitor" || item.Page == "records") && start["/api/pool-monitor"].Requests == 0 ||
			item.Page == "records" && start["/api/pool-monitor/runs"].Requests == 0 {
			t.Fatalf("missing monitor reads in window %d", i)
		}
	}
	if traffic["change"]["/api/account-directory"].Requests != 1 || traffic["change"]["/api/account-directory/summary"].Requests < changes*3 {
		t.Fatal("directory changes must use summaries until the single verified return")
	}
	measurements, _ := json.Marshal(map[string]any{"visibilityUS": result.Changes, "traffic": traffic["change"]})
	t.Logf("app-changes %s", measurements)
}
