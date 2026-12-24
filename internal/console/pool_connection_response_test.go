package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/sub2api"
)

// Stall the first response at WriteHeader and complete a second connection
// save there. It needs all the same leases, including the protected revision
// when the first request is applying saved Sub2API settings.
func TestPoolConnectionReleasesWriterBeforeSendingReceipt(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("connection save contacted the remote")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer remote.Close()
	config := func(group int) map[string]any {
		return map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{group}}
	}
	const protected = "/api/integration-settings/sub2api"
	const monitor = "/api/sub2api/monitor"
	const cpa = "/api/cpa/settings"
	cpaRequest := func(revision int) map[string]any {
		return map[string]any{"baseUrl": remote.URL, "adminApiKey": "synthetic-cpa-key", "revision": revision}
	}
	for _, test := range []struct {
		name, method, path string
		body               map[string]any
		status             int
	}{
		{"cpa", http.MethodPost, cpa, cpaRequest(0), http.StatusOK},
		{"cpa-conflict", http.MethodPost, cpa, cpaRequest(2), http.StatusConflict},
		{"sub2", http.MethodPost, monitor, map[string]any{"protectedRevision": 1, "config": config(7)}, http.StatusOK},
		{"sub2-rules", http.MethodPost, monitor, map[string]any{"protectedRevision": 1, "enabled": true}, http.StatusConflict},
		{"sub2-uncertain", http.MethodPost, monitor, map[string]any{"protectedRevision": 1, "config": config(7)}, http.StatusServiceUnavailable},
		{"protected", http.MethodPut, protected, map[string]any{"revision": 0, "config": config(7)}, http.StatusOK},
		{"protected-invalid", http.MethodPut, protected, map[string]any{"revision": 0, "config": map[string]any{}}, http.StatusBadRequest},
		{"confirm", http.MethodPost, protected + "/confirm", map[string]any{"revision": 1}, http.StatusOK},
		{"confirm-conflict", http.MethodPost, protected + "/confirm", map[string]any{"revision": 2}, http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := isolatedPoolPolicyFixture(t)
			protector, err := credentials.NewMemoryStateProtector()
			if err != nil {
				t.Fatal(err)
			}
			s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
			seed := test.path == monitor || test.path == protected+"/confirm"
			if seed {
				first := frontendRequest(s, http.MethodPut, protected, map[string]any{"revision": 0, "config": config(7)}, s.token)
				if first.Code != http.StatusOK {
					t.Fatal("protected fixture failed", first.Code)
				}
			}
			revision := 0
			if seed || test.status == http.StatusOK {
				revision = 1
			}
			if test.name == "sub2-uncertain" {
				s.monitorConfigure = func(client *sub2api.Client, cfg sub2api.MonitorConfig, hooks sub2api.MonitorHooks) error {
					if err := s.monitor.Configure(client, cfg, hooks); err != nil {
						return err
					}
					return privatefile.ErrDurabilityUncertain
				}
			}
			data, err := json.Marshal(test.body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(test.method, test.path, bytes.NewReader(data))
			req.Host = "127.0.0.1"
			req.Header.Set("X-Console-Token", s.token)
			checked := false
			w := &poolPolicyResponseProbe{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
				if !s.poolMonitorMu.TryLock() {
					t.Fatal("HTTP response held the monitor publication mutex")
				}
				s.poolMonitorMu.Unlock()
				var next *httptest.ResponseRecorder
				if test.path == cpa {
					next = frontendRequest(s, http.MethodPost, cpa, cpaRequest(revision), s.token)
				} else {
					next = frontendRequest(s, http.MethodPut, protected, map[string]any{"revision": revision, "config": config(8)}, s.token)
				}
				if next.Code != http.StatusOK {
					t.Fatal("HTTP response held a connection lease", next.Code)
				}
				checked = true
			}}
			s.Handler().ServeHTTP(w, req)
			var reply struct {
				Revision  int
				GroupIDs  []int
				Error     string
				Outcome   string
				Uncertain bool
			}
			if !checked || w.Code != test.status || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
				t.Fatal("unexpected connection response", w.Code)
			}
			if test.status == http.StatusServiceUnavailable && (!reply.Uncertain || reply.Outcome != "unknown") {
				t.Fatal("unconfirmed replacement lost its unknown outcome")
			}
			if test.status != http.StatusOK {
				if reply.Error == "" {
					t.Fatal("connection error missing")
				}
			} else if test.path == monitor {
				if !slices.Equal(reply.GroupIDs, []int{7}) {
					t.Fatal("subsequent save changed the original groups")
				}
			} else if reply.Revision != 1 {
				t.Fatal("subsequent save changed the original revision", reply.Revision)
			}
		})
	}
}
