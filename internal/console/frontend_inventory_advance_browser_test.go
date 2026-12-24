package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

func TestInventoryAdvancePolicyAdmission(t *testing.T) {
	s := newManualInventoryTestServer(t)
	p := replenish.DefaultPolicy()
	p.ConfigRevision = s.inventoryConnection("sub2api").Revision
	for _, tc := range []struct {
		name, code string
		status     int
		change     func(*replenish.Policy)
	}{
		{"version", "advance_version_changed", 409, func(p *replenish.Policy) { p.AdvanceVersion = 2 }},
		{"missing time", "advance_policy_invalid", 400, func(p *replenish.Policy) { p.AdvanceEnabled = true }},
		{"invalid lead", "advance_policy_invalid", 400, func(p *replenish.Policy) {
			p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes = true, 120, 120
		}},
		{"invalid percent", "advance_policy_invalid", 400, func(p *replenish.Policy) { p.AdvancePercent = 101 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := p
			tc.change(&bad)
			reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/sub2api/policy", bad, "test")
			var receipt struct{ Code, Outcome, Error string }
			if reply.Code != tc.status || json.Unmarshal(reply.Body.Bytes(), &receipt) != nil || receipt.Code != tc.code || receipt.Outcome != "not_accepted" || receipt.Error == "" {
				t.Fatalf("policy admission did not give a definite actionable rejection: %d %s", reply.Code, reply.Body.String())
			}
		})
	}
	state, err := s.replenish.Status("sub2api")
	if err != nil || state.Policy.Revision != 0 || state.Policy.AdvanceEnabled {
		t.Fatal("invalid save changed the policy", err)
	}
}

type advanceProtocolFixture struct {
	t         *testing.T
	app       *Server
	mu        sync.Mutex
	apiMu     sync.Mutex
	rows      []map[string]any
	creates   int
	deletes   int
	policy    replenish.Policy
	originals []inventory.Item
	firstOp   string
	runs      []replenish.Run
	// Runs under mu immediately before a complete target list is returned.
	beforeList func()
}

func newAdvanceProtocolFixture(t *testing.T) *advanceProtocolFixture {
	t.Helper()
	f := &advanceProtocolFixture{t: t, app: newManualInventoryTestServer(t)}
	for _, name := range []string{"advance-a", "advance-b"} {
		f.originals = append(f.originals, importManualSub2Credential(t, f.app, name))
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("unexpected advance management authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts":
			if r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "oauth" {
				t.Error("advance check did not use the complete OAuth listing")
			}
			if f.beforeList != nil {
				f.beforeList()
			}
			writeScopedList(w, f.rows...)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts/"):
			id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/admin/accounts/"))
			for _, row := range f.rows {
				if err == nil && row["id"] == id {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": row})
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":404,"message":"Account not found"}`))
		case r.Method == http.MethodPost && r.URL.Path == scopedImportEndpoint:
			var body struct {
				Notes, Content string
				GroupIDs       []int `json:"group_ids"`
				UpdateExisting *bool `json:"update_existing"`
			}
			var material struct{ Email string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Notes == "" || body.UpdateExisting == nil || *body.UpdateExisting ||
				!slices.Equal(body.GroupIDs, []int{7}) || json.Unmarshal([]byte(body.Content), &material) != nil || !strings.HasPrefix(material.Email, "advance-") {
				t.Error("advance upload did not use a saved local credential and target")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.creates++
			row := scopedErrorAccount(f.creates, material.Email)
			row["status"], row["schedulable"], row["notes"] = "active", true, body.Notes
			f.rows = append(f.rows, row)
			writeScopedReceipt(w, "created", f.creates)
		default:
			if r.Method == http.MethodDelete {
				f.deletes++
			}
			t.Error("unexpected advance target operation", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(target.Close)
	if err := f.app.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
		t.Fatal(err)
	}
	var selections []inventory.Selection
	for _, item := range f.originals {
		selections = append(selections, inventory.Selection{ID: item.ID, Revision: item.Revision})
	}
	reply := frontendRequest(f.app, http.MethodPost, "/api/inventory/targets/sub2api/manual-upload", map[string]any{
		"operationId": "advance-original-upload", "policyRevision": 0, "configRevision": f.app.inventoryConnection("sub2api").Revision, "ids": selections,
	}, "test")
	var original replenish.Run
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &original) != nil || original.Accepted != 2 {
		t.Fatalf("prepare successful original uploads: %d %s", reply.Code, reply.Body.String())
	}
	for _, item := range f.originals {
		ageAdvanceFixtureUpload(t, f.app, item.ID)
	}
	for _, name := range []string{"advance-spare-c", "advance-spare-d", "advance-spare-e"} {
		importManualSub2Credential(t, f.app, name)
	}
	p := replenish.DefaultPolicy()
	p.TargetCount, p.CooldownMinutes, p.QuotaEnabled = 2, 0, false
	p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = true, 120, 30, 50
	p.ConfigRevision = f.app.inventoryConnection("sub2api").Revision
	reply = frontendRequest(f.app, http.MethodPut, "/api/inventory/targets/sub2api/policy", p, "test")
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &f.policy) != nil {
		t.Fatalf("prepare advance policy: %d %s", reply.Code, reply.Body.String())
	}
	return f
}

// Move only the public clocks of this temporary successful upload. Its grant,
// binding, operation and receipt stay intact, as if it had been uploaded earlier.
func ageAdvanceFixtureUpload(t *testing.T, app *Server, id string) {
	t.Helper()
	stamp := time.Now().UTC().Add(-100 * time.Minute)
	path := filepath.Join(app.cfg.OutputRoot, "credential-inventory", "v1", "items", id+".json")
	raw, err := os.ReadFile(path)
	var envelope map[string]json.RawMessage
	var item inventory.Item
	if err != nil || json.Unmarshal(raw, &envelope) != nil || json.Unmarshal(envelope["item"], &item) != nil || item.UploadedAt.IsZero() {
		t.Fatal("fixture requires an existing successful upload", err)
	}
	item.UploadedAt = stamp
	for n := range item.History {
		if item.History[n].OperationID == item.OperationID && item.History[n].State == "accepted" {
			item.History[n].UploadedAt, item.History[n].At = stamp, stamp
		}
	}
	envelope["item"], err = json.Marshal(item)
	if err == nil {
		raw, err = json.Marshal(envelope)
	}
	if err != nil || privatefile.Write(t.Context(), path, raw) != nil {
		t.Fatal("could not age the temporary successful upload", err)
	}
	paths, err := filepath.Glob(filepath.Join(app.cfg.OutputRoot, "credential-inventory", "v1", "receipts", id, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		var receipt map[string]json.RawMessage
		var operation string
		if err != nil || json.Unmarshal(raw, &receipt) != nil || json.Unmarshal(receipt["operation"], &operation) != nil {
			t.Fatal("read temporary upload receipt", err)
		}
		if operation != item.OperationID || receipt["confirmedAt"] == nil {
			continue
		}
		receipt["confirmedAt"], _ = json.Marshal(stamp)
		raw, err = json.Marshal(receipt)
		if err != nil || privatefile.Write(t.Context(), path, raw) != nil {
			t.Fatal("age temporary upload receipt", err)
		}
	}
}

func (f *advanceProtocolFixture) counts(change string) map[string]any {
	f.t.Helper()
	if change == "age-next" {
		items, err := f.app.inventory.Snapshot(f.t.Context())
		if err != nil {
			f.t.Fatal(err)
		}
		for _, item := range items {
			if id, err := strconv.Atoi(item.RemoteID); err == nil && id >= 3 && !item.UploadedAt.IsZero() {
				ageAdvanceFixtureUpload(f.t, f.app, item.ID)
			}
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if change == "fail-a" || change == "fail-b" {
		id := 1
		if change == "fail-b" {
			id = 2
		}
		for _, row := range f.rows {
			if row["id"] == id {
				row["status"] = "error"
			}
		}
	}
	eligible := 0
	for _, row := range f.rows {
		if row["status"] == "active" {
			eligible++
		}
	}
	return map[string]any{"creates": f.creates, "deletes": f.deletes, "visible": len(f.rows), "eligible": eligible, "firstOperation": f.firstOp}
}

func (f *advanceProtocolFixture) act(action, id string) replenish.Run {
	f.t.Helper()
	reply := frontendRequest(f.app, http.MethodPost, "/api/inventory/targets/sub2api/"+action, map[string]any{
		"operationId": id, "policyRevision": f.policy.Revision, "configRevision": f.app.inventoryConnection("sub2api").Revision,
	}, "test")
	var run replenish.Run
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil {
		f.t.Fatalf("advance action %s: %d %s", action, reply.Code, reply.Body.String())
	}
	return run
}

func TestInventoryAdvanceLifecycleProtocol(t *testing.T) {
	f := newAdvanceProtocolFixture(t)
	preview := f.act("preview", "advance-preview-first")
	if preview.Planned != 1 || f.counts("")["creates"] != 2 {
		t.Fatalf("preview must plan one advance upload without sending: %+v", preview)
	}
	first := f.act("execute", "advance-execute-first")
	if first.Accepted != 1 || f.counts("")["creates"] != 3 {
		t.Fatalf("two approaching originals must share one advance upload: %+v", first)
	}
	if err := f.app.replenish.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.app.initializeInventory()
	replayed := f.act("execute", first.OperationID)
	if replayed.OperationID != first.OperationID || replayed.Accepted != 1 || f.counts("")["creates"] != 3 {
		t.Fatal("restarting and reading original operation duplicated an upload")
	}
	f.counts("fail-a")
	afterA := f.act("execute", "advance-after-a-error")
	if afterA.Dispatched != 0 || f.counts("")["eligible"] != 2 {
		t.Fatalf("A failed while B/C satisfy the target: %+v", afterA)
	}
	f.counts("fail-b")
	afterB := f.act("execute", "advance-after-b-error")
	if afterB.Accepted != 1 || f.counts("")["creates"] != 4 || f.counts("")["eligible"] != 2 {
		t.Fatalf("ordinary quantity rule did not refill C with D: %+v", afterB)
	}
	f.counts("age-next")
	next := f.act("execute", "advance-next-cohort")
	if next.Accepted != 1 || f.counts("")["creates"] != 5 || f.counts("")["eligible"] != 3 {
		t.Fatalf("C/D did not start their own advance cohort: %+v", next)
	}
	again := f.act("execute", "advance-repeat-next")
	if again.Dispatched != 0 || f.counts("")["creates"] != 5 || f.counts("")["deletes"] != 0 {
		t.Fatal("repeated cohort check wrote remotely", again.Code)
	}
}

func TestInventoryAdvanceDispatchRechecksHeadroom(t *testing.T) {
	f := newAdvanceProtocolFixture(t)
	preview := f.act("preview", "advance-headroom-preview")
	if preview.Planned != 1 || f.counts("")["creates"] != 2 {
		t.Fatal("initial two approaching accounts must permit one previewed advance upload")
	}
	var reads int
	f.mu.Lock()
	f.beforeList = func() {
		reads++
		if reads == 2 {
			// Another operator fills the headroom after the policy's initial
			// observation, just before the real adapter's send-time list.
			row := scopedErrorAccount(99, "external-before-send@example.test")
			row["status"], row["schedulable"] = "active", true
			f.rows = append(f.rows, row)
		}
	}
	f.mu.Unlock()
	run := f.act("execute", "advance-headroom-execute")
	f.mu.Lock()
	f.beforeList = nil
	readCount := reads
	f.mu.Unlock()
	if readCount != 2 || run.Code != "advance_headroom_full" || run.Dispatched != 0 || run.Accepted != 0 || len(run.AdvanceUploads) != 0 || f.counts("")["creates"] != 2 {
		t.Fatalf("send-time headroom check failed: reads=%d code=%s dispatched=%d accepted=%d advance=%d", readCount, run.Code, run.Dispatched, run.Accepted, len(run.AdvanceUploads))
	}
	if len(run.Claims) != 1 {
		t.Fatal("test did not reach the claimed credential's real send-time check")
	}
	item, err := f.app.inventory.Get(t.Context(), run.Claims[0].ID)
	if err != nil || item.State != "available" || item.Code != "advance_headroom_full" {
		t.Fatal("unsent headroom recheck did not release the claimed local credential", item.State, item.Code, err)
	}
	files, err := filepath.Glob(filepath.Join(f.app.cfg.OutputRoot, "inventory-control-v1", "sub2api", "advance-*.json"))
	if err != nil || len(files) != 0 {
		t.Fatal("no-send result reserved advance budget", files, err)
	}
	current := f.act("observe", "advance-external-clock-check")
	if current.Observation == nil || current.Observation.Advance == nil || current.Observation.Advance.UnknownTime != 1 || current.Observation.AdvanceLow || f.counts("")["creates"] != 2 {
		t.Fatal("external account acquired a fabricated local upload clock or authorized another create")
	}
}

func TestInventoryAdvanceDispatchRechecksActualFailure(t *testing.T) {
	f := newAdvanceProtocolFixture(t)
	preview := f.act("preview", "advance-failure-preview")
	if preview.Planned != 1 {
		t.Fatal("fixture did not begin with one eligible advance slot")
	}
	var reads int
	f.mu.Lock()
	f.beforeList = func() {
		reads++
		if reads == 2 {
			for _, row := range f.rows {
				row["status"] = "error"
			}
		}
	}
	f.mu.Unlock()
	run := f.act("execute", "advance-failure-execute")
	f.mu.Lock()
	f.beforeList = nil
	f.mu.Unlock()
	if run.Accepted != 2 || len(run.AdvanceUploads) != 0 || f.counts("")["creates"] != 4 || f.counts("")["eligible"] != 2 || f.counts("")["deletes"] != 0 {
		t.Fatalf("real failure should refill the ordinary deficit without spending advance slots: accepted=%d advance=%d counts=%v", run.Accepted, len(run.AdvanceUploads), f.counts(""))
	}
	files, err := filepath.Glob(filepath.Join(f.app.cfg.OutputRoot, "inventory-control-v1", "sub2api", "advance-*.json"))
	if err != nil || len(files) != 0 {
		t.Fatal("ordinary quantity replacements reserved advance budget", files, err)
	}
}

func TestInventoryAdvanceAutomaticCycle(t *testing.T) {
	for _, tc := range []struct {
		name, stage string
		accepted    int
	}{
		{"saved-and-repeat", "advance_batch_limit", 1},
		{"waiting-for-window", "advance_waiting", 0},
		{"headroom-full", "advance_headroom_full", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAdvanceProtocolFixture(t)
			p := f.policy
			p.Enabled = true
			if tc.name == "waiting-for-window" {
				p.LeadMinutes = 10 // Uploaded 100 minutes ago, window starts at 110.
			}
			if tc.name == "headroom-full" {
				f.mu.Lock()
				row := scopedErrorAccount(99, "external-headroom@example.test")
				row["status"], row["schedulable"] = "active", true
				f.rows = append(f.rows, row)
				f.mu.Unlock()
			}
			reply := frontendRequest(f.app, http.MethodPut, "/api/inventory/targets/sub2api/policy", p, "test")
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &f.policy) != nil {
				t.Fatal("could not enable the synthetic automatic policy", reply.Code)
			}
			// Invoke one scheduler cycle directly. No timer or second loop is
			// started, so every admitted cycle must own exactly one journal.
			cycle := func(id string, accepted int) replenish.Run {
				t.Helper()
				run, err := f.app.replenish.Act(t.Context(), "sub2api", "auto-maintain", id, f.policy.Revision, f.app.inventoryConnection("sub2api").Revision)
				if err != nil || run.Code != "automatic_complete" || run.Action != "auto-maintain" || run.Accepted != accepted ||
					run.ReplenishStage == nil || run.ReplenishStage.Code != tc.stage || run.ReplenishStage.Accepted != accepted ||
					run.CleanupStage == nil || run.CleanupStage.Code != "automatic_disabled" {
					t.Fatalf("healthy advance stage reported attention or split its cycle: code=%s stage=%+v accepted=%d err=%v", run.Code, run.ReplenishStage, run.Accepted, err)
				}
				return run
			}
			first := cycle("advance-auto-first", tc.accepted)
			second := cycle("advance-auto-repeat", 0)
			if counts := f.counts(""); counts["creates"] != 2+tc.accepted || counts["deletes"] != 0 {
				t.Fatal("automatic waiting repeated a remote mutation", counts)
			}
			history, total, err := f.app.replenish.Runs("sub2api", "", 1, 100)
			if err != nil || total != 3 || len(history) != 3 {
				t.Fatalf("two automatic cycles and the initial manual upload must produce exactly three journals: total=%d err=%v", total, err)
			}
			seen := map[string]bool{}
			for _, run := range history {
				if run.Action == "auto-maintain" {
					seen[run.OperationID] = true
					if run.Code != "automatic_complete" || run.ReplenishStage == nil || run.ReplenishStage.Code != tc.stage {
						t.Fatal("persisted automatic receipt changed stage meaning")
					}
				}
			}
			if len(seen) != 2 || !seen[first.OperationID] || !seen[second.OperationID] {
				t.Fatal("advance work did not remain inside its original automatic cycles")
			}
		})
	}
}

func testInventoryAdvanceBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-advance.jsx")
	f := newAdvanceProtocolFixture(t)
	f.app.initializePoolMonitor()
	handler := f.app.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Serialize fixture clock mutations with application requests. The real
		// target has a separate lock and remains accessible to the application.
		f.apiMu.Lock()
		defer f.apiMu.Unlock()
		if r.URL.Path == "/fixture/counts" {
			_ = json.NewEncoder(w).Encode(f.counts(r.URL.Query().Get("change")))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/inventory/targets/sub2api/execute" {
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			var run replenish.Run
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil {
				t.Error("advance browser execution failed", reply.Code)
			} else {
				f.runs = append(f.runs, run)
			}
			if f.firstOp == "" && run.Accepted == 1 {
				f.firstOp = run.OperationID
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprint(w, `{"code":"commit_unconfirmed","uncertain":true}`)
				return
			}
			for name, values := range reply.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(reply.Code)
			_, _ = w.Write(reply.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	}))
	if counts := f.counts(""); counts["creates"] != 5 || counts["deletes"] != 0 || counts["eligible"] != 3 || f.firstOp == "" {
		t.Fatal("browser advance lifecycle changed the remote write count", counts)
	}
	var saved, quiet int
	for _, run := range f.runs {
		if run.Accepted == 1 {
			saved++
		} else if run.Dispatched == 0 {
			quiet++
		}
	}
	if saved != 3 || quiet < 2 {
		t.Fatalf("browser did not finish the advance and quantity sequence: saved=%d quiet=%d", saved, quiet)
	}
}
