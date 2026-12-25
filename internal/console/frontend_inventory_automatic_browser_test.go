package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
)

// The v3 history feed lists the owning inspection once. A lookup by the
// maintenance operation must return that same parent and the original child.
func inventoryInspectionID(t *testing.T, s *Server, run replenish.Run) string {
	t.Helper()
	rows, total, _ := readPoolHistoryPage(t, s, "target="+run.Target+"&operationId="+run.OperationID+"&page=1&pageSize=1")
	if total != 1 || len(rows) != 1 {
		t.Fatalf("maintenance lookup returned %d records, want one owning inspection", total)
	}
	row := rows[0]
	if row.Action != "pool-inspection" || row.Target != run.Target || row.OperationID == "" || row.OperationID == run.OperationID ||
		row.Pipeline == nil || row.Pipeline.CycleID != row.OperationID || row.Pipeline.State != "settled" ||
		row.Maintenance == nil || row.Maintenance.Action != "auto-maintain" || row.Maintenance.OperationID != run.OperationID ||
		row.Maintenance.Accepted != run.Accepted || row.Maintenance.Cleaned != run.Cleaned {
		t.Fatal("inspection did not retain its original settled maintenance receipt")
	}
	return row.OperationID
}

// The real scheduler owns one operation across cleanup and replenishment. The
// browser only reads its durable receipt, including across a document reload.
func testInventoryAutomaticCycleBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-automatic.jsx")
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "automatic-replacement")
	account := func(id int, name, status string) map[string]any {
		row := scopedErrorAccount(id, name)
		row["status"], row["schedulable"] = status, true
		row["current_concurrency"], row["created_at"] = 0, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
		row["error_message"] = ""
		return row
	}
	failed := account(1, "cleanup-display-name", "error")
	failed["error_message"] = "Authentication failed (401): synthetic-private-detail"
	failed["credentials"] = map[string]any{"email": "removed@example.invalid"}
	rows := []map[string]any{failed, account(2, "healthy-existing", "active")}
	var mu sync.Mutex
	var writes []string
	var browserWrites int
	listStarted := make(chan struct{})
	signalList := sync.OnceFunc(func() { close(listStarted) })
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("wrong automatic management key")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			signalList()
			writeScopedList(w, rows...)
		case "DELETE /api/v1/admin/accounts/1":
			writes = append(writes, "delete")
			rows = slices.DeleteFunc(rows, func(row map[string]any) bool { return row["id"] == 1 })
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message": "Account deleted successfully"}})
		case "POST " + scopedImportEndpoint:
			writes = append(writes, "create")
			var body struct {
				Notes          string
				Content        string
				GroupIDs       []int `json:"group_ids"`
				UpdateExisting *bool `json:"update_existing"`
			}
			var material map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Notes == "" || body.UpdateExisting == nil || *body.UpdateExisting ||
				!slices.Equal(body.GroupIDs, []int{7}) || json.Unmarshal([]byte(body.Content), &material) != nil || material["email"] != item.Email {
				t.Error("automatic replacement did not use the saved local credential and target")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			row := account(3, "new-replacement", "active")
			row["notes"] = body.Notes
			rows = append(rows, row)
			writeScopedReceipt(w, "created", 3)
		default:
			t.Error("unexpected automatic target request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	configureInventorySub2(t, s, target.URL, fixtureScopedKey, 7)
	p := replenish.DefaultPolicy()
	p.Enabled, p.CleanupEnabled, p.TargetCount = true, true, 2
	p.QuotaEnabled, p.CooldownMinutes, p.IntervalMinutes = false, 0, 60
	p.ConfigRevision = s.inventoryConnection("sub2api").Revision
	saveInventoryPolicyV3(t, s, "sub2api", true, p)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.StartInventory(ctx)
	select {
	case <-listStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("automatic cycle did not read the target")
	}
	deadline := time.Now().Add(15 * time.Second)
	for s.poolPipeline.Activity() > 0 || s.replenish.Activity() > 0 {
		if time.Now().After(deadline) {
			t.Fatal("automatic cycle did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	readReceipt := func() replenish.Run {
		t.Helper()
		response := frontendRequest(s, http.MethodGet, "/api/inventory/runs?target=sub2api&page=1&pageSize=100", nil, "test")
		var saved struct {
			Items []replenish.Run `json:"items"`
			Total int             `json:"total"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &saved) != nil || saved.Total != 1 || len(saved.Items) != 1 {
			t.Fatal("scheduler split cleanup and replenishment into separate records", response.Code, saved.Total)
		}
		if strings.Contains(response.Body.String(), "synthetic-private-detail") {
			t.Fatal("automatic journal exposed private error content")
		}
		return saved.Items[0]
	}
	run := readReceipt()
	if run.Action != "auto-maintain" || run.CleanupStage == nil || run.ReplenishStage == nil ||
		run.CleanupStage.Cleaned != 1 || run.ReplenishStage.Accepted != 1 || len(run.CleanupResults) != 1 ||
		run.CleanupResults[0].Email != "removed@example.invalid" || run.CleanupResults[0].UpstreamStatus != 401 ||
		run.CleanupResults[0].Outcome != "deleted" || run.InitialObservation == nil || run.Observation == nil ||
		run.Observation.EligibleRecords == nil || *run.Observation.EligibleRecords != 2 {
		t.Fatalf("combined cycle lost cleanup or replenishment: %+v", run)
	}
	cycleID := inventoryInspectionID(t, s, run)
	handler := s.Handler()
	inventoryBrowserScenario(t, assets, 390, "dark", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" {
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"operationId": run.OperationID, "cycleId": cycleID, "writes": writes, "browserWrites": browserWrites})
			return
		}
		if r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/inventory/") {
			mu.Lock()
			browserWrites++
			mu.Unlock()
		}
		handler.ServeHTTP(w, r)
	}))
	after := readReceipt()
	if inventoryInspectionID(t, s, after) != cycleID {
		t.Fatal("history reload changed the maintenance owner")
	}
	mu.Lock()
	defer mu.Unlock()
	if after.OperationID != run.OperationID || !slices.Equal(writes, []string{"delete", "create"}) || browserWrites != 0 {
		t.Fatal("history reload repeated automatic writes", writes, browserWrites)
	}
	current, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil || current.State != "accepted" || current.RemoteID != "3" {
		t.Fatal("replacement receipt did not retain local delivery", current.State, current.RemoteID, err)
	}
}
