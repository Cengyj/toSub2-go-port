package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/evanw/esbuild/pkg/api"
)

// The production App and its navigation run against an isolated inventory
// transport. Intercepting a completed fetch allows intentionally late replies
// even after the old request has already been aborted by the component.
func TestFrontendInventoryInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-browser.jsx")
	for _, scenario := range []struct {
		width int
		theme string
	}{{1280, "light"}, {390, "dark"}} {
		t.Run(fmt.Sprintf("%d/%s", scenario.width, scenario.theme), func(t *testing.T) {
			inventoryBrowserScenario(t, assets, scenario.width, scenario.theme, nil)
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
	built := api.Build(api.BuildOptions{AbsWorkingDir: web, EntryPoints: []string{"test/" + entry}, Bundle: true, Write: false, Outfile: "app.js", Alias: aliases, Define: map[string]string{"process.env.NODE_ENV": "\"production\""}})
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
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	profile := t.TempDir()
	browser, err := runFrontendBrowserPaced(ctx, frontendBrowserPacedOptions{Executable: *uploadBrowser, Profile: profile, URL: server.URL + "/", Terminal: capture.done, Stdout: &protectedBrowserOutput{}, Stderr: &protectedBrowserOutput{}, AllowProfileDownloads: handler != nil})
	t.Logf("inventory: virtual_ms=%d wall_ms=%d", browser.ExpiredMS, browser.WallMS)
	if err != nil {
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
	return filepath.Join(profile, "fixture-downloads")
}
