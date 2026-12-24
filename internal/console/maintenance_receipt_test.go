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

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
)

func TestMaintenanceDrainDistinguishesBusyFromUnavailableLease(t *testing.T) {
	root := filepath.Join(t.TempDir(), "output")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	s := &Server{jobs: jobs.NewManager(t.Context(), 1, nil, nil), maintenance: maintenance.New(root)}
	defer s.maintenance.Close()
	release, err := maintenance.AcquireTask(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	s.applyMaintenance()
	check := func(drained, unavailable bool) {
		t.Helper()
		w := httptest.NewRecorder()
		s.maintenanceAPI(w, httptest.NewRequest(http.MethodGet, "/api/maintenance", nil))
		var current struct {
			maintenanceStatus
			Unavailable bool `json:"drainUnavailable"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &current) != nil ||
			!current.Enabled || current.Revision != 1 || current.Uncertain || !current.locallyIdle() ||
			current.Drained != drained || current.Unavailable != unavailable {
			t.Fatalf("drain state mismatch, drained=%v unavailable=%v", current.Drained, current.Unavailable)
		}
	}
	check(false, false)
	if err := release(); err != nil {
		t.Fatal(err)
	}
	// Keep the saved policy intact and make only the lease lookup fail.
	if err := os.Rename(root, root+".held"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(root, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(false, true)
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root+".held", root); err != nil {
		t.Fatal(err)
	}
	check(true, false)
}

func TestMaintenanceResponseReleasesDecisionLockBeforeWriting(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			s, _ := newMonitorTestServer(t)
			const path = "/api/maintenance"
			var revision int64
			enabled := method == http.MethodPost
			body := ""
			if enabled {
				body = `{"enabled":true,"revision":0}`
				revision = 1
			}
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Host = "127.0.0.1"
			req.Header.Set("X-Console-Token", s.token)
			req.Header.Set("Content-Type", "application/json")
			w := &poolPolicyResponseProbe{ResponseRecorder: httptest.NewRecorder(), onHeader: func() {
				if !s.maintenanceMu.TryLock() {
					t.Fatal("sending maintenance headers held the admission decision lock")
				}
				s.maintenanceMu.Unlock()
				next := frontendRequest(s, http.MethodPost, path, map[string]any{"enabled": !enabled, "revision": revision}, s.token)
				if next.Code != http.StatusOK {
					t.Fatal("a slow reader blocked the next maintenance change", next.Code)
				}
			}}
			s.Handler().ServeHTTP(w, req)
			var before maintenanceStatus
			current := s.maintenance.Status()
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &before) != nil || before.Revision != revision ||
				before.Enabled != enabled || before.Jobs.AdmissionPaused != enabled || current.Enabled == enabled || current.Revision != revision+1 {
				t.Fatal("the later decision contaminated the earlier receipt")
			}
		})
	}
}

func TestMaintenanceRequiresJobAdmissionPauseBeforeDrain(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	if err := s.maintenance.Change(t.Context(), true, 0); err != nil {
		t.Fatal(err)
	}
	if before := s.maintenanceStatus(); before.Drained || before.Jobs.AdmissionPaused {
		t.Fatal("idle counters alone declared a drain while the job manager still admitted work")
	}
	s.applyMaintenance()
	if after := s.maintenanceStatus(); !after.Drained || !after.Jobs.AdmissionPaused {
		t.Fatal("correcting admission did not allow a fresh drain check")
	}
}

func TestFrontendMaintenanceFailedPauseAndConflictUseExplicitReadback(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	const path = "/api/maintenance"
	vm := frontendInsightsVM(t, "hooks/maintenance.js")
	storeReply := func(name string, w *httptest.ResponseRecorder, want int) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("%s returned HTTP %d, want %d", name, w.Code, want)
		}
		if err := vm.Set(name, w.Body.String()); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) {
		storeReply(name, frontendRequest(s, http.MethodGet, path, nil, s.token), http.StatusOK)
	}
	change := func(name string, enabled bool, revision int, status int) {
		storeReply(name, frontendRequest(s, http.MethodPost, path, map[string]any{"enabled": enabled, "revision": revision}, s.token), status)
	}
	read("initialMode")
	// A cancelled first write closes local admission before the durable
	// replacement. Its explicit readback has enabled=true and revision=0.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(`{"enabled":true,"revision":0}`))
	r.Host = "127.0.0.1"
	r.Header.Set("X-Console-Token", s.token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	storeReply("failedPause", w, http.StatusServiceUnavailable)
	read("localPause")
	change("confirmedPause", true, 0, http.StatusOK)
	// Another page reaffirms the same mode. Change advances even on that
	// same-value write, so a previously displayed exit must be rejected.
	change("otherPause", true, 1, http.StatusOK)
	change("rejectedExit", false, 1, http.StatusConflict)
	read("latestMode")
	change("confirmedExit", false, 2, http.StatusOK)

	frontendPollingRun(t, vm, maintenanceHarness+`renderMaintenance();`)
	frontendPollingRun(t, vm, `ok(requests[0],JSON.parse(initialMode));`)
	frontendPollingRun(t, vm, `
var hook=renderMaintenance();hook.change(true);
requests[1].resolve({ok:false,status:503,json:async()=>JSON.parse(failedPause)});
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(!hook.canChange&&hook.verificationRequired,"failed write did not fence further changes");
hook.reload();ok(requests[2],JSON.parse(localPause));
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(hook.canChange&&hook.status.enabled&&hook.status.uncertain&&!hook.status.drained&&hook.status.revision===0,"local pause was promoted to durable or could not be reconfirmed");
hook.change(true);assert(JSON.parse(requests[3].options.body).revision===0,"first retry lost revision zero");ok(requests[3],JSON.parse(confirmedPause));
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(hook.status.drained&&hook.status.revision===1&&!hook.status.uncertain,"durable pause failed to drain");
hook.change(false);requests[4].resolve({ok:false,status:409,json:async()=>JSON.parse(rejectedExit)});
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(!hook.canChange&&hook.error.includes("未应用")&&hook.status.revision===1,"conflict acknowledged a stale exit or hid the refusal");
hook.reload();ok(requests[5],JSON.parse(latestMode));
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(hook.canChange&&hook.status.enabled&&hook.status.revision===2,"same-value update failed to advance the revision");
hook.change(false);const body=JSON.parse(requests[6].options.body);assert(body.revision===2&&body.enabled===false,"explicit exit used the old policy");
ok(requests[6],JSON.parse(confirmedExit));
`)
	frontendPollingRun(t, vm, `
hook=renderMaintenance();assert(hook.status.revision===3&&!hook.status.enabled&&!hook.status.drained&&requests.length===7,"exit was replayed or not applied");unmount();
`)
}
