package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

// Both automatic cycles start from one available remote account, two usable
// local spares and 21 saved uploads from a previous run.
func testInventoryHistoricalReceiptBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-receipt-check.jsx")
	t.Run("listed", func(t *testing.T) { testHistoricalReceiptCycle(t, assets, true) })
	t.Run("listing-delayed", func(t *testing.T) { testHistoricalReceiptCycle(t, assets, false) })
}

func testHistoricalReceiptCycle(t *testing.T, assets map[string][]byte, listNew bool) {
	s := newManualInventoryTestServer(t)
	const priorCount = 21
	priorIDs := make(map[string]int, priorCount)
	var selections []inventory.Selection
	var old inventory.Item
	for n := range priorCount {
		item := importManualSub2Credential(t, s, fmt.Sprintf("historical-%02d", n))
		selections = append(selections, inventory.Selection{ID: item.ID, Revision: item.Revision})
		priorIDs[item.Email] = 101 + n
		if n == 0 {
			old = item
		}
	}
	stock := []inventory.Item{
		importManualSub2Credential(t, s, "replacement-one"),
		importManualSub2Credential(t, s, "replacement-two"),
	}
	healthy := func(id int, name string) map[string]any {
		row := scopedErrorAccount(id, name)
		row["status"], row["schedulable"], row["error_message"] = "active", true, ""
		row["current_concurrency"], row["created_at"] = 0, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
		return row
	}
	var mu sync.Mutex
	rows := []map[string]any{healthy(2, "healthy-existing")}
	var priorCreates, newCreates, detailReads, targetRequests, browserWrites int
	var replacementID string
	listStarted := make(chan struct{}, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		targetRequests++
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("incorrect management authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts":
			select {
			case listStarted <- struct{}{}:
			default:
			}
			writeScopedList(w, rows...)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/admin/accounts/"):
			detailReads++
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.Method == http.MethodPost && r.URL.Path == scopedImportEndpoint:
			var body struct {
				Notes          string
				Content        string
				GroupIDs       []int `json:"group_ids"`
				UpdateExisting *bool `json:"update_existing"`
			}
			var grant struct{ Email string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Notes == "" || body.UpdateExisting == nil || *body.UpdateExisting ||
				!slices.Equal(body.GroupIDs, []int{7}) || json.Unmarshal([]byte(body.Content), &grant) != nil {
				t.Error("create payload did not use the saved settings and grant")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if id, ok := priorIDs[grant.Email]; ok {
				priorCreates++
				writeScopedReceipt(w, "created", id)
				return
			}
			for _, item := range stock {
				if item.Email == grant.Email {
					newCreates++
					replacementID = item.ID
					if listNew {
						row := healthy(3, "replacement")
						row["notes"] = body.Notes
						rows = append(rows, row)
					}
					writeScopedReceipt(w, "created", 3)
					return
				}
			}
			t.Error("unexpected replacement material")
			w.WriteHeader(http.StatusBadRequest)
		default:
			t.Error("unexpected target request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
		t.Fatal(err)
	}

	const original = "historical-saved-upload"
	const endpoint = "/api/inventory/targets/sub2api/"
	request := map[string]any{"operationId": original, "policyRevision": 0,
		"configRevision": s.inventoryConnection("sub2api").Revision, "ids": selections}
	originalReceipt := func() replenish.Run {
		t.Helper()
		reply := frontendRequest(s, http.MethodPost, endpoint+"manual-upload", request, "test")
		var run replenish.Run
		if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil ||
			run.Accepted != priorCount || len(run.Results) != priorCount {
			t.Fatal("prior upload receipt unavailable", reply.Code, run.Code)
		}
		for n, row := range run.Results {
			if row.Outcome != "saved" || row.ID != selections[n].ID || row.RemoteID != fmt.Sprint(101+n) {
				t.Fatal("prior upload lost a delivery", n, row.Outcome)
			}
		}
		return run
	}
	prior := originalReceipt()
	old, err := s.inventory.Get(t.Context(), old.ID)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := s.inventory.Remove(t.Context(), []inventory.Selection{{ID: old.ID, Revision: old.Revision}})
	if err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal("historical local removal", changes, err)
	}
	// Reopen the pre-inspection item format, which only has Event.At for an
	// acceptance. An old run still has its original historical scope checks.
	itemPath := filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items", old.ID+".json")
	data, err := os.ReadFile(itemPath)
	var envelope map[string]any
	if err != nil || json.Unmarshal(data, &envelope) != nil {
		t.Fatal("read synthetic historical item", err)
	}
	item := envelope["item"].(map[string]any)
	delete(item, "uploadedAt")
	delete(item, "uploadTimeSource")
	for _, raw := range item["history"].([]any) {
		event := raw.(map[string]any)
		delete(event, "uploadedAt")
		delete(event, "uploadTimeSource")
	}
	data, err = json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(itemPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	const legacy = "prior-scope-check"
	legacyJSON := fmt.Sprintf(`{"schema":1,"operationId":%q,"target":"sub2api","action":"automatic","at":"2025-01-01T00:00:00Z","finishedAt":"2025-01-01T00:00:01Z","code":"satisfied",
		"receiptChecks":[{"id":%q,"operationId":%q,"email":%q,"remoteId":"101","state":"accounted","code":"saved_outside_scope","observedAt":"2025-01-01T00:00:01Z"}]}`,
		legacy, old.ID, prior.Results[0].OperationID, old.Email)
	if err := os.WriteFile(filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", legacy+".json"), []byte(legacyJSON), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.initializeInventory()
	mu.Lock()
	beforeReplay := targetRequests
	mu.Unlock()
	if replay := originalReceipt(); !slices.Equal(replay.Results, prior.Results) {
		t.Fatal("replay after restart changed an original delivery")
	}
	mu.Lock()
	afterReplay := targetRequests
	mu.Unlock()
	if afterReplay != beforeReplay {
		t.Fatal("replaying a completed operation contacted the target")
	}
	p := replenish.DefaultPolicy()
	p.Enabled, p.CleanupEnabled, p.TargetCount = true, true, 2
	p.QuotaEnabled, p.CooldownMinutes, p.IntervalMinutes = false, 0, 60
	p.ConfigRevision = s.inventoryConnection("sub2api").Revision
	if response := frontendRequest(s, http.MethodPut, endpoint+"policy", p, "test"); response.Code != http.StatusOK {
		t.Fatal("automatic policy setup", response.Code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.initializePoolMonitor()
	s.StartInventory(ctx)
	select {
	case <-listStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("automatic cycle did not read the target")
	}
	deadline := time.Now().Add(15 * time.Second)
	for s.replenish.Activity() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("automatic cycle did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := s.replenish.Status("sub2api")
	if err != nil || state.LastRun == nil || state.LastRun.Action != "auto-maintain" || state.LastRun.FinishedAt.IsZero() {
		t.Fatal("completed cycle receipt unavailable", err)
	}
	run := state.LastRun

	wantEligible, wantPending, wantCode := 2, 0, "satisfied"
	if !listNew {
		// The create response already confirmed storage. Its delayed list
		// visibility fills this round's gap without becoming an unknown write.
		wantEligible, wantCode = 1, "count_satisfied_pending_visibility"
	}
	mu.Lock()
	writesBefore, readsBefore, beforeBrowser, sentID := newCreates, detailReads, targetRequests, replacementID
	mu.Unlock()
	if writesBefore != 1 || readsBefore != 0 {
		t.Fatalf("new creates=%d, account detail reads=%d, stage=%+v, pending=%d", writesBefore, readsBefore, run.ReplenishStage, run.Pending)
	}
	if run.CleanupStage == nil || run.ReplenishStage == nil || run.ReplenishStage.Code != wantCode || run.ReplenishStage.Accepted != 1 ||
		run.ReplenishStage.Dispatched != 1 || run.Pending != wantPending || len(run.ReceiptChecks) != 0 ||
		len(run.Results) != 1 || run.Results[0].ID != sentID || run.Results[0].RemoteID != "3" || run.Results[0].Outcome != "saved" ||
		run.InitialObservation == nil || run.InitialObservation.EligibleRecords == nil || *run.InitialObservation.EligibleRecords != 1 ||
		run.Observation == nil || run.Observation.EligibleRecords == nil || *run.Observation.EligibleRecords != wantEligible {
		t.Fatalf("wrong automatic receipt, stage=%+v, pending=%d, historical checks=%d, items=%d", run.ReplenishStage, run.Pending, len(run.ReceiptChecks), len(run.Results))
	}
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" {
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"operationId": run.OperationID, "pending": wantPending, "replacement": sentID,
				"original": original, "oldItem": old.ID, "oldAttempt": prior.Results[0].OperationID, "email": old.Email,
				"legacy": legacy, "priorCount": priorCount, "priorCreates": priorCreates, "creates": newCreates,
				"scopeReads": detailReads, "requests": targetRequests, "browserWrites": browserWrites})
			return
		}
		if r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/inventory/") {
			mu.Lock()
			browserWrites++
			mu.Unlock()
		}
		handler.ServeHTTP(w, r)
	}))
	mu.Lock()
	defer mu.Unlock()
	if priorCreates != priorCount || newCreates != 1 || detailReads != 0 || targetRequests != beforeBrowser || browserWrites != 0 {
		t.Fatal("original replay or history reload repeated remote operations", priorCreates, newCreates, detailReads, targetRequests, beforeBrowser, browserWrites)
	}
	for _, local := range stock {
		got, err := s.inventory.Get(t.Context(), local.ID)
		if err != nil || local.ID == sentID && (got.State != "accepted" || got.RemoteID != "3") ||
			local.ID != sentID && got.State != "available" {
			t.Fatal("incorrect replacement or spare state", got.State, got.RemoteID, err)
		}
	}
	removed, err := s.inventory.Get(t.Context(), old.ID)
	if err != nil || removed.RemovedAt.IsZero() || removed.State != "accepted" || removed.RemoteID != "101" ||
		removed.OperationID != prior.Results[0].OperationID || removed.Revision != changes[0].Revision {
		t.Fatal("historical delivery or local removal was rewritten", err)
	}
	for _, area := range []string{"materials", "refreshes"} {
		files, err := os.ReadDir(filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", area, old.ID))
		if !errors.Is(err, os.ErrNotExist) && (err != nil || len(files) != 0) {
			t.Fatal("removed local material revived in", area, err, len(files))
		}
	}
}

// Refreshing the observation reads the complete current list. A historical
// account's unavailable detail endpoint cannot change that list's counts.
func testInventoryHistoricalObservationBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-receipt-check.jsx")
	s := newManualInventoryTestServer(t)
	old := importManualSub2Credential(t, s, "observed-removed")
	healthy := scopedErrorAccount(2, "available")
	healthy["status"], healthy["schedulable"], healthy["error_message"] = "active", true, ""
	inactive := scopedErrorAccount(4, "inactive")
	inactive["status"], inactive["schedulable"], inactive["error_message"] = "inactive", false, ""
	var lists, oldDetails, writes, receiptLookups atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("incorrect management authentication")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		switch r.Method + " " + r.URL.Path {
		case "POST " + scopedImportEndpoint:
			writeScopedReceipt(w, "created", 11)
		case "GET /api/v1/admin/accounts":
			lists.Add(1)
			writeScopedList(w, healthy, inactive)
		case "GET /api/v1/admin/accounts/11":
			oldDetails.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Error("unexpected target request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
		t.Fatal(err)
	}
	const original = "removed-before-observation"
	const endpoint = "/api/inventory/targets/sub2api/"
	reply := frontendRequest(s, http.MethodPost, endpoint+"manual-upload", map[string]any{
		"operationId": original, "policyRevision": 0, "configRevision": s.inventoryConnection("sub2api").Revision,
		"ids": []inventory.Selection{{ID: old.ID, Revision: old.Revision}}}, "test")
	var uploaded replenish.Run
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &uploaded) != nil || uploaded.Accepted != 1 ||
		len(uploaded.Results) != 1 || uploaded.Results[0].RemoteID != "11" || writes.Load() != 1 {
		t.Fatal("historical manual upload fixture failed", reply.Code, uploaded.Code)
	}
	old, err := s.inventory.Get(t.Context(), old.ID)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := s.inventory.Remove(t.Context(), []inventory.Selection{{ID: old.ID, Revision: old.Revision}})
	if err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal("historical local removal failed", changes, err)
	}
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.initializeInventory()
	p := replenish.DefaultPolicy()
	p.TargetCount, p.QuotaEnabled, p.ConfigRevision = 2, false, s.inventoryConnection("sub2api").Revision
	if response := frontendRequest(s, http.MethodPut, endpoint+"policy", p, "test"); response.Code != http.StatusOK {
		t.Fatal("observation policy setup", response.Code)
	}
	s.initializePoolMonitor()
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" {
			_ = json.NewEncoder(w).Encode(map[string]any{"scenario": "observe", "original": original, "id": old.ID,
				"lists": lists.Load(), "details": oldDetails.Load(), "writes": writes.Load()})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/pool-monitor/runs" && r.URL.Query().Get("operationId") == original {
			receiptLookups.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	if lists.Load() != 1 || oldDetails.Load() != 0 || writes.Load() != 1 || receiptLookups.Load() != 2 {
		t.Fatalf("list reads=%d old detail reads=%d writes including initial fixture=%d historical receipts=%d",
			lists.Load(), oldDetails.Load(), writes.Load(), receiptLookups.Load())
	}
	status, err := s.replenish.Status("sub2api")
	if err != nil {
		t.Fatal(err)
	}
	run := status.LastRun
	if run == nil || run.Action != "observe" || run.Code != "count_low" || run.HTTPStatus != 0 || run.Pending != 0 ||
		len(run.ReceiptChecks) != 0 || run.Observation == nil || !run.Observation.Complete || run.Observation.EligibleRecords == nil ||
		*run.Observation.EligibleRecords != 1 || run.Observation.ObservedRecords == nil || *run.Observation.ObservedRecords != 2 {
		t.Fatalf("observation did not match the current scoped list: %+v", run)
	}
	archived, err := s.inventory.Get(t.Context(), old.ID)
	if err != nil || archived.RemovedAt.IsZero() || archived.Revision != changes[0].Revision || archived.OperationID != uploaded.Results[0].OperationID {
		t.Fatal("observation changed the removed item", err)
	}
	for _, version := range []string{"source", "current"} {
		reply := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+old.ID+"/download?version="+version, nil, "test")
		if reply.Code != http.StatusNotFound {
			t.Fatal("removed material became downloadable", version, reply.Code)
		}
	}
}
