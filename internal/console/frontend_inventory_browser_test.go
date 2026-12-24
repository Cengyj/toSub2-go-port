package console

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/evanw/esbuild/pkg/api"
)

var inventoryBrowserScreenshotDir = flag.String("inventory-browser-screenshots", "", "optional absolute directory for successful synthetic monitor screenshots")

// A test-only host mounts the production inventory components against an
// isolated transport. Production App navigation is covered by the directory
// and protocol fixtures. Intercepted replies exercise late component responses
// even after the old request has already been aborted.
func TestFrontendInventoryInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-browser.jsx")
	for _, scenario := range []struct {
		width int
		theme string
	}{{1440, "dark"}, {1280, "light"}, {390, "dark"}, {320, "light"}} {
		t.Run(fmt.Sprintf("%d/%s", scenario.width, scenario.theme), func(t *testing.T) {
			// Observe upload polling and the full hidden/offline interval in one session.
			inventoryBrowserScenarioWithBudget(t, assets, scenario.width, scenario.theme, nil, 35000)
		})
	}
}

func inventoryBrowserAssets(t *testing.T, entry string) map[string][]byte {
	t.Helper()
	if *uploadBrowser == "" {
		t.Skip("opt-in real browser requires -upload-browser")
	}
	web, err := filepath.Abs("../../web")
	if err != nil {
		t.Fatal(err)
	}
	aliases := map[string]string{"react": "react/react.production.js", "react-dom": "react-dom/react-dom.production.js", "react-dom/client": "react-dom/react-dom-client.production.js", "scheduler": "scheduler/scheduler.production.js", "lucide-react": "lucide-react/index.js"}
	for name, relative := range aliases {
		aliases[name] = filepath.Join(web, "vendor", relative)
	}
	// These four isolated transports exercise the legacy component adapter and
	// its established receipt/draft behavior. The minimal host is test-only;
	// all real Go protocol and directory fixtures still bundle production App.
	var plugins []api.Plugin
	switch entry {
	case "inventory-browser.jsx", "inventory-policy.jsx", "monitor-browse.jsx", "inventory-freshness.jsx":
		plugins = append(plugins, api.Plugin{Name: "standalone-inventory-test-shell", Setup: func(build api.PluginBuild) {
			build.OnResolve(api.OnResolveOptions{Filter: `/src/app\.jsx$|^\./app\.jsx$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				return api.OnResolveResult{Path: filepath.Join(web, "test", "legacy-inventory-app.jsx")}, nil
			})
			build.OnResolve(api.OnResolveOptions{Filter: `components/inventory/page\.jsx$`}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
				return api.OnResolveResult{Path: filepath.Join(web, "test", "legacy-inventory-page.jsx")}, nil
			})
		}})
	}
	built := api.Build(api.BuildOptions{AbsWorkingDir: web, EntryPoints: []string{"test/" + entry}, Bundle: true, Write: false, Outfile: "app.js", Alias: aliases, Plugins: plugins, Define: map[string]string{"process.env.NODE_ENV": "\"production\""}})
	if len(built.Errors) != 0 {
		t.Fatal(built.Errors)
	}
	assets := map[string][]byte{}
	for _, file := range built.OutputFiles {
		assets[filepath.Base(file.Path)] = file.Contents
	}
	return assets
}

func inventoryBrowserScenario(t *testing.T, assets map[string][]byte, width int, theme string, handler http.Handler) string {
	t.Helper()
	return inventoryBrowserScenarioWithBudget(t, assets, width, theme, handler, frontendBrowserVirtualBudgetMS)
}

func inventoryBrowserScenarioWithBudget(t *testing.T, assets map[string][]byte, width int, theme string, handler http.Handler, budgetMS int) string {
	t.Helper()
	return inventoryBrowserScenarioWithClock(t, assets, width, theme, handler, budgetMS, false)
}

func inventoryBrowserScenarioWithClock(t *testing.T, assets map[string][]byte, width int, theme string, handler http.Handler, budgetMS int, realTime bool) string {
	t.Helper()
	capture := newProtectedSettingsBrowserCapture()
	var unexpected atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; object-src 'none'")
		if handler != nil && (strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/fixture/counts") {
			handler.ServeHTTP(w, r)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><iframe width="%d" height="850" title="Synthetic viewport" src="/fixture?theme=%s#inventory"></iframe>`, width, theme)
		case "GET /fixture":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/app.css"><div id="root"></div><script src="/app.js"></script>`)
		case "GET /app.js", "GET /app.css":
			name := strings.TrimPrefix(r.URL.Path, "/")
			w.Header().Set("Content-Type", map[string]string{"app.js": "application/javascript", "app.css": "text/css"}[name])
			_, _ = w.Write(assets[name])
		case "GET /favicon.ico":
			w.WriteHeader(http.StatusNoContent)
		case "POST /capture":
			var result protectedSettingsBrowserResult
			input := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
			input.DisallowUnknownFields()
			if input.Decode(&result) == nil && input.Decode(new(any)) == io.EOF {
				capture.accept(result)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			unexpected.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second+time.Duration(budgetMS-frontendBrowserVirtualBudgetMS)*time.Millisecond)
	defer cancel()
	profile := t.TempDir()
	var screenshotPath string
	var screenshotClip *frontendBrowserScreenshotClip
	if *inventoryBrowserScreenshotDir != "" && (width == 1440 || width == 390) {
		switch strings.Split(t.Name(), "/")[0] {
		case "TestFrontendUnifiedMonitorInBrowser", "TestFrontendMonitorOverviewInBrowser", "TestFrontendMonitorManualWaitingRecoveryInBrowser":
			if !filepath.IsAbs(*inventoryBrowserScreenshotDir) {
				t.Fatal("inventory browser screenshot directory must be absolute")
			}
			name := regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(t.Name(), "-") + ".png"
			screenshotPath = filepath.Join(*inventoryBrowserScreenshotDir, name)
			// The static host above positions its bordered synthetic iframe at
			// the document's default 8px margin; include its 2px frame border.
			screenshotClip = &frontendBrowserScreenshotClip{X: 8, Y: 8, Width: float64(width + 4), Height: 854, Scale: 1}
		}
	}
	browser, err := runFrontendBrowserPaced(ctx, frontendBrowserPacedOptions{Executable: *uploadBrowser, Profile: profile, URL: server.URL + "/", Terminal: capture.done,
		Stdout: &protectedBrowserOutput{}, Stderr: &protectedBrowserOutput{}, AllowProfileDownloads: handler != nil, VirtualBudgetMS: budgetMS, RealTime: realTime,
		ScreenshotClip: screenshotClip, ScreenshotOnSuccess: func() bool { return capture.result.OK }})
	t.Logf("inventory: virtual_ms=%d wall_ms=%d", browser.ExpiredMS, browser.WallMS)
	if err != nil {
		select {
		case <-capture.done:
			t.Logf("terminal page receipt before process failure: ok=%t", capture.result.OK)
			if !capture.result.OK {
				t.Logf("terminal page behavior before process failure: %s", capture.result.Error)
			}
		default:
			t.Log("no terminal page receipt before process failure")
		}
		if phase := regexp.MustCompile(`data-inventory-check="[^"]*"`).Find(browser.DOM); len(phase) > 0 {
			t.Logf("last fixture check: %s", phase)
		}
		t.Fatalf("isolated Chrome: %v", err)
	}
	select {
	case <-capture.done:
		if !capture.result.OK {
			t.Fatalf("inventory behavior: %s", capture.result.Error)
		}
	default:
		t.Fatal("inventory browser did not complete")
	}
	if count := unexpected.Load(); count != 0 {
		t.Fatalf("unexpected HTTP requests: %d", count)
	}
	if screenshotPath != "" {
		if len(browser.ScreenshotPNG) == 0 {
			t.Fatal("successful synthetic fixture did not return its requested screenshot")
		}
		if err := os.MkdirAll(filepath.Dir(screenshotPath), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(screenshotPath, browser.ScreenshotPNG, 0600); err != nil {
			t.Fatal(err)
		}
		t.Logf("successful synthetic monitor screenshot: %s", screenshotPath)
	}
	return filepath.Join(profile, "fixture-downloads")
}
