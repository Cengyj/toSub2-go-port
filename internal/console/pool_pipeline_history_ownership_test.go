package console

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/replenish"
)

func TestPoolPipelineHistoryRejectsUnownedMaintenance(t *testing.T) {
	for _, conflict := range []string{
		"preview", "execute", "wrong-action", "scheduled-observe", "target", "operation", "not-started",
		"policy", "connection", "scheduled-policy", "scheduled-connection", "rebound-policy", "rebound-connection",
	} {
		t.Run(conflict, func(t *testing.T) {
			s := localReadConsole(t, 0, 0)
			cycle := historyPoolCycle("history-owner", "sub2api", time.Unix(1700001100, 0).UTC())
			m := &cycle.Maintenance
			run := replenish.Run{Schema: 1, OperationID: m.OperationID, Target: cycle.Configuration.Target,
				At: cycle.StartedAt, FinishedAt: cycle.FinishedAt, Action: "observe", Code: "satisfied",
				PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: cycle.Configuration.Policy.IntervalMinutes},
				PolicyRevision: m.PolicyRevision, ConfigRevision: m.ConfigRevision}
			switch conflict {
			case "preview", "execute":
				run.Action = conflict
			case "wrong-action":
				run.Action = "auto-maintain"
			case "scheduled-observe":
				run.Scheduled = true
			case "target":
				run.Target = "cpa"
			case "operation":
				run.OperationID = "another-operation"
			case "policy":
				run.PolicyRevision++
			case "connection":
				run.ConfigRevision = "other-connection"
			case "scheduled-policy":
				run.Scheduled, run.Action = true, "auto-maintain"
				run.PolicyRevision++
			case "scheduled-connection":
				run.Scheduled, run.Action = true, "auto-maintain"
				run.ConfigRevision = "other-connection"
			case "rebound-policy":
				run.PolicyRevision++
				m.PolicyRevision = run.PolicyRevision
			case "rebound-connection":
				run.ConfigRevision = "other-connection"
				m.ConfigRevision = run.ConfigRevision
			case "not-started":
				m.Code, m.FinishedAt = "not_started", time.Time{}
			}
			if ownsMaintenanceRun(cycle.Configuration, *m, &run) {
				t.Fatal("ownership check accepted a conflicting receipt")
			}
			writePoolHistoryCycle(t, s, cycle)
			writeSafetyDocument(t, filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", cycle.Configuration.Target, "runs", m.OperationID+".json"), run)
			for _, id := range []string{"", cycle.ID, m.OperationID} {
				w := frontendRequest(s, http.MethodGet, "/api/pool-monitor/runs?target=sub2api&operationId="+id, nil, s.token)
				if w.Code < 500 || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "maintenanceRun") {
					t.Fatalf("unowned operation silently merged for lookup %q, HTTP %d", id, w.Code)
				}
			}
		})
	}
}

func TestPoolPipelineHistoryKeepsAdoptedScheduleAfterPointerMoves(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	cycle := historyPoolCycle("adopting-parent", "cpa", time.Unix(1700001100, 0).UTC())
	run := replenish.Run{Schema: 1, OperationID: "previous-schedule", Target: cycle.Configuration.Target,
		At: cycle.StartedAt.Add(-time.Hour), FinishedAt: cycle.FinishedAt, Scheduled: true, Action: "auto-maintain", Code: "automatic_complete",
		CleanupStage: &replenish.RunStage{Code: "disabled"}, ReplenishStage: &replenish.RunStage{Code: "disabled"},
		PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: 5}, NextInspectionAt: cycle.FinishedAt.Add(5 * time.Minute),
		PolicyRevision: 1, ConfigRevision: "historical-connection"}
	cycle.Maintenance = poolMaintenanceProjection(run)
	root := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", run.Target)
	schedule := filepath.Join(root, "scheduled-operation.json")
	writePoolHistoryCycle(t, s, cycle)
	for _, format := range []string{"scheduled", "no-snapshot", "no-interval"} {
		t.Run(format, func(t *testing.T) {
			original := run
			switch format {
			case "no-snapshot":
				original.Scheduled, original.PolicySnapshot = false, nil
			case "no-interval":
				original.Scheduled, original.PolicySnapshot = false, &replenish.RunPolicy{}
			}
			writeSafetyDocument(t, filepath.Join(root, "runs", run.OperationID+".json"), original)
			writeSafetyDocument(t, schedule, map[string]any{"operationId": run.OperationID, "intervalMinutes": 5})
			if !original.Scheduled {
				if _, err := s.readOwnedMaintenance(t.Context(), cycle.Configuration, cycle.Maintenance); !errors.Is(err, errPoolPipelineStorage) {
					t.Fatal("an unmarked schedule was adopted", err)
				}
				return
			}
			if current, err := s.readOwnedMaintenance(t.Context(), cycle.Configuration, cycle.Maintenance); err != nil || current.OperationID != run.OperationID {
				t.Fatal("original schedule not recognized", err)
			}
			writeSafetyDocument(t, schedule, map[string]any{"operationId": "later-schedule", "intervalMinutes": 5})
			before := poolHistoryFiles(t, s.cfg.OutputRoot)
			if _, err := s.readOwnedMaintenance(t.Context(), cycle.Configuration, cycle.Maintenance); !errors.Is(err, errPoolPipelineStorage) {
				t.Fatal("historical binding authorized continuation after schedule replacement", err)
			}
			for _, id := range []string{"", cycle.ID, run.OperationID} {
				rows, total, _ := readPoolHistoryPage(t, s, "target=cpa&operationId="+id)
				if total != 1 || len(rows) != 1 || rows[0].OperationID != cycle.ID || rows[0].Maintenance == nil ||
					rows[0].Maintenance.OperationID != run.OperationID || rows[0].Maintenance.ConfigRevision != run.ConfigRevision ||
					rows[0].Maintenance.PolicyRevision != run.PolicyRevision || rows[0].Maintenance.Scheduled != original.Scheduled {
					t.Fatal("later schedule displaced original maintenance ownership", id)
				}
			}
			if !reflect.DeepEqual(before, poolHistoryFiles(t, s.cfg.OutputRoot)) {
				t.Fatal("reading historical ownership changed durable state")
			}
		})
	}
}

func TestPoolPipelineHistoryNeverOffersIndependentAutomaticResolution(t *testing.T) {
	s, _ := newMonitorTestServer(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("history contacted the target")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer remote.Close()
	config := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}
	if w := applyTestSub2Connection(t, s, config); w.Code != http.StatusOK {
		t.Fatal("cannot configure isolated legacy connection", w.Code)
	}
	run := poolWaitingRun(t, s, "automatic", false)
	check := func() {
		t.Helper()
		for _, id := range []string{"", run.OperationID} {
			rows, total, _ := readPoolHistoryPage(t, s, "target=sub2api&operationId="+id)
			if total != 1 || len(rows) != 1 || rows[0].OperationID != run.OperationID || rows[0].LegacyWait {
				t.Fatal("history offered an unavailable resolution or hid the independent row", id)
			}
		}
	}
	check()
	// Simulate a peer publishing the other target's parent without touching
	// this server's in-memory status. The write barrier spans both targets.
	last := historyPoolCycle("previous-parent", "cpa", run.At.Add(-time.Hour))
	doc := poolPipelineDocument{SchemaVersion: 1, Revision: 1, Next: map[string]time.Time{}, Last: &last, Current: s.poolPipeline.newCycle(last.Configuration)}
	writeSafetyDocument(t, filepath.Join(s.poolPipeline.root, "state.json"), doc)
	check()
	doc.Revision++
	doc.Current = nil
	writeSafetyDocument(t, filepath.Join(s.poolPipeline.root, "state.json"), doc)
	check()
}
