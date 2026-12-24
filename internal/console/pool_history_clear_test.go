package console

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

const clearHistoryPath = "/api/pool-monitor/runs/clear"

func assertClearHistory(t *testing.T, s *Server, target string, cleared, retained int) {
	t.Helper()
	w := frontendRequest(s, http.MethodPost, clearHistoryPath, map[string]string{"target": target}, s.token)
	var out struct {
		Target            string
		Cleared, Retained int
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Target != target || out.Cleared != cleared || out.Retained != retained {
		t.Fatalf("clear %s: %d %s", target, w.Code, w.Body.String())
	}
}

func TestPoolHistoryClearScopeAndRecovery(t *testing.T) {
	s := localReadConsole(t, 17, 0)
	at := time.Unix(1700000000, 0).UTC()
	dir := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1")
	other := replenish.Run{Schema: 1, Target: "cpa", OperationID: "local-00000000", At: at, FinishedAt: at.Add(time.Second), Action: "preview", Code: "plan_ready"}
	writeSafetyDocument(t, filepath.Join(dir, "cpa", "runs", other.OperationID+".json"), other)
	cycle := historyPoolCycle("completed-cycle", "sub2api", at)
	run := replenish.Run{Schema: 1, Target: "sub2api", OperationID: cycle.Maintenance.OperationID, At: at, FinishedAt: cycle.FinishedAt, Action: "observe", Code: "observed", PolicyRevision: cycle.Configuration.Policy.Revision, ConfigRevision: cycle.Configuration.ConfigRevision}
	cycle.Maintenance = poolMaintenanceProjection(run)
	writeSafetyDocument(t, filepath.Join(dir, "sub2api", "runs", run.OperationID+".json"), run)
	writePoolHistoryCycle(t, s, cycle)
	unresolved := historyPoolCycle("unresolved-cycle", "sub2api", at)
	unresolved.Phase, unresolved.Resolution, unresolved.ResolvedAt = "resolved", "finish-waiting", unresolved.FinishedAt
	writePoolHistoryCycle(t, s, unresolved)
	if err := s.poolPipeline.saveDocument(t.Context(), &poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Last: &unresolved}); err != nil {
		t.Fatal(err)
	}
	waiting := replenish.Run{Schema: 1, Target: "sub2api", Action: "execute", OperationID: "waiting-receipt", At: at.Add(-time.Second), Code: "waiting_account"}
	writeSafetyDocument(t, filepath.Join(dir, "sub2api", "runs", waiting.OperationID+".json"), waiting)
	assertClearHistory(t, s, "sub2api", 18, 2)
	assertClearHistory(t, s, "sub2api", 0, 2)
	assertArchivePage(t, s, "/api/pool-monitor/runs?target=sub2api", 2, unresolved.ID, waiting.OperationID)
	assertArchivePage(t, s, "/api/pool-monitor/runs?target=cpa", 1, other.OperationID)
	assertArchivePage(t, s, "/api/inventory/runs?target=sub2api", 1, waiting.OperationID)
	assertClearHistory(t, s, "all", 1, 2)
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(restored.Close)
	assertArchivePage(t, restored, "/api/pool-monitor/runs", 2, unresolved.ID, waiting.OperationID)
	assertArchivePage(t, restored, "/api/pool-monitor/runs?operationId="+run.OperationID, 1, cycle.ID)
	assertArchivePage(t, restored, "/api/inventory/runs?operationId="+run.OperationID, 1, run.OperationID)
	waiting.Code, waiting.FinishedAt = "stock_empty", at
	writeSafetyDocument(t, filepath.Join(dir, "sub2api", "runs", waiting.OperationID+".json"), waiting)
	assertArchivePage(t, restored, "/api/pool-monitor/runs", 2, unresolved.ID, waiting.OperationID)
	assertClearHistory(t, restored, "all", 1, 1)
}

func TestPoolHistoryClearRefusesInvalidOrUnsafeWrite(t *testing.T) {
	s := localReadConsole(t, 1, 0)
	body := map[string]string{"target": "all"}
	for _, bad := range []any{nil, map[string]any{}, map[string]any{"target": nil}, map[string]string{"target": ""}, map[string]string{"target": "other"}, map[string]string{"target": "all", "operationId": "one"}} {
		if w := frontendRequest(s, http.MethodPost, clearHistoryPath, bad, s.token); w.Code != 400 {
			t.Fatal("invalid scope", w.Code)
		}
	}
	if w := frontendRequest(s, http.MethodPost, clearHistoryPath, body, ""); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := frontendRequest(s, http.MethodGet, clearHistoryPath, nil, s.token); w.Code != 405 {
		t.Fatal(w.Code)
	}
	path := filepath.Join(s.poolPipeline.root, "history-archive.json")
	if err := privatefile.Write(t.Context(), path, []byte("broken")); err != nil {
		t.Fatal(err)
	}
	if w := frontendRequest(s, http.MethodPost, clearHistoryPath, body, s.token); w.Code < 500 {
		t.Fatal("invalid archive replaced", w.Code)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "broken" {
		t.Fatal("damaged archive overwritten")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.poolPipeline.persist = func(context.Context, string, []byte) error { return os.ErrPermission }
	if w := frontendRequest(s, http.MethodPost, clearHistoryPath, body, s.token); w.Code < 500 {
		t.Fatal("claimed failed commit", w.Code)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 1, "local-00000000")
	s.poolPipeline.persist = privatefile.Write
	if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, s.token); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := frontendRequest(s, http.MethodPost, clearHistoryPath, body, s.token); w.Code != 503 {
		t.Fatal("maintenance", w.Code)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 1, "local-00000000")
}

// A second console must not overwrite the first writer's manifest. Reads and
// the coordinator's own lease remain available while publication is blocked.
func TestPoolHistoryClearConcurrentWriters(t *testing.T) {
	s := localReadConsole(t, 1, 0)
	other := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(other.Close)
	entered, release := make(chan struct{}), make(chan struct{})
	s.poolPipeline.persist = func(ctx context.Context, path string, data []byte) error {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return privatefile.Write(ctx, path, data)
	}
	done := make(chan int, 1)
	body := map[string]string{"target": "all"}
	go func() { done <- frontendRequest(s, http.MethodPost, clearHistoryPath, body, s.token).Code }()
	select {
	case <-entered:
	case code := <-done:
		t.Fatal("writer returned before commit", code)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("writer blocked")
	}
	blocked := frontendRequest(other, http.MethodPost, clearHistoryPath, body, other.token)
	read := frontendRequest(other, http.MethodGet, "/api/pool-monitor/runs", nil, other.token)
	unlock, err := other.poolPipeline.leader()
	if err == nil {
		unlock()
	}
	close(release)
	if first := <-done; first != 200 || blocked.Code != 409 || read.Code != 200 || err != nil {
		t.Fatal(first, blocked.Code, read.Code, err)
	}
	assertClearHistory(t, other, "all", 0, 0)
	assertArchivePage(t, other, "/api/pool-monitor/runs", 0)
}

func TestPoolHistoryClearUnconfirmedPublication(t *testing.T) {
	s := localReadConsole(t, 1, 0)
	writes := 0
	s.poolPipeline.persist = func(ctx context.Context, path string, data []byte) error {
		writes++
		if err := privatefile.Write(ctx, path, data); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	w := frontendRequest(s, http.MethodPost, clearHistoryPath, map[string]string{"target": "sub2api"}, s.token)
	if w.Code < 500 || writes != 1 {
		t.Fatal("unconfirmed write reported success or replayed", w.Code, writes)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
	assertArchivePage(t, s, "/api/pool-monitor/runs?operationId=local-00000000", 1, "local-00000000")
}
