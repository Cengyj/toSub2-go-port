package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

type poolHistoryTestRow struct {
	OperationID string                   `json:"operationId"`
	Target      string                   `json:"target"`
	Action      string                   `json:"action"`
	At          time.Time                `json:"at"`
	LegacyWait  bool                     `json:"legacyWait"`
	Maintenance *replenish.Run           `json:"maintenanceRun"`
	Pipeline    *poolHistoryTestPipeline `json:"pipeline"`
}

type poolHistoryTestPipeline struct {
	CycleID       string                    `json:"cycleId"`
	State         string                    `json:"state"`
	ClosedWaiting bool                      `json:"closedWaiting"`
	Children      []poolPipelineChildStatus `json:"children"`
}

func historyPoolCycle(id, target string, at time.Time) poolPipelineCycle {
	cfg := poolPipelineConfiguration{Version: 3, Revision: 3, Target: target, Enabled: true, ConfigRevision: "synthetic-connection-revision",
		Policy: replenish.Policy{Revision: 2, IntervalMinutes: 5}, AutoReloginEnabled: true, ReloginFirst: true}
	return poolPipelineCycle{ID: id, StartedAt: at, FinishedAt: at.Add(time.Second), Phase: "settled", RepairsDone: true, MaintenanceDone: true,
		Configuration: cfg, Maintenance: poolPipelineMaintenance{OperationID: id + "-maintenance", Found: true, Settled: true, FinishedAt: at.Add(time.Second),
			PolicyRevision: cfg.Policy.Revision, ConfigRevision: cfg.ConfigRevision}}
}

func historyPoolChild(cycle poolPipelineCycle, id, admission string) poolPipelineChild {
	ref := jobs.AutomationRef{CycleID: cycle.ID, ChildID: id, Purpose: jobs.AutomaticPurposeRepair401,
		Target: cycle.Configuration.Target, PolicyRevision: cycle.Configuration.Revision, ConfigRevision: cycle.Configuration.ConfigRevision}
	return poolPipelineChild{Candidate: poolRepairCandidate{JobID: "synthetic-history-account", CandidateRevision: "private-candidate-canary", Identity: "private-identity-canary", RemoteID: "private-remote-canary"},
		Ref: ref, Admission: admission}
}

func writePoolHistoryCycle(t *testing.T, s *Server, cycle poolPipelineCycle) {
	t.Helper()
	if !cycle.valid() {
		t.Fatal("invalid history fixture")
	}
	if err := s.poolPipeline.saveJSON(t.Context(), filepath.Join(s.poolPipeline.root, "cycles", cycle.ID+".json"), cycle); err != nil {
		t.Fatal(err)
	}
}

func readPoolHistoryPage(t *testing.T, s *Server, query string) ([]poolHistoryTestRow, int, string) {
	t.Helper()
	response := frontendRequest(s, http.MethodGet, "/api/pool-monitor/runs?"+query, nil, s.token)
	var page struct {
		Items []poolHistoryTestRow `json:"items"`
		Total int                  `json:"total"`
	}
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(response.Body.Bytes(), &page) != nil || page.Items == nil {
		t.Fatalf("history API: HTTP %d %s", response.Code, response.Body)
	}
	return page.Items, page.Total, response.Body.String()
}

func poolHistoryFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = string(data)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func TestPoolPipelineHistoryMergesParentsAcrossPagesAndTargets(t *testing.T) {
	const legacyCount = 123
	s := localReadConsole(t, legacyCount, 0)
	base := time.Unix(1700000000, 0).UTC()
	first := historyPoolCycle("history-parent-first", "sub2api", base.Add(122*time.Second))
	first.Maintenance.OperationID = "local-00000122"
	first.Children = []poolPipelineChild{historyPoolChild(first, "history-first-child", "admitted")}
	first.Children[0].State = jobs.AutomaticChildState{Ref: first.Children[0].Ref, JobID: first.Children[0].Candidate.JobID,
		Admitted: true, ExecutionDone: true, Settled: true, PersistenceConfirmed: true, Status: "succeeded", FinishedAt: first.FinishedAt, OAuthResultID: "private-oauth-result-canary"}
	second := historyPoolCycle("history-parent-second", "sub2api", base.Add(115*time.Second))
	second.Configuration.Policy.Enabled = true
	second.Maintenance.OperationID = "local-00000110"
	// Replace two independent previews with the original automatic operations.
	// The second parent is also discoverable by its inventory upload ID.
	for _, cycle := range []*poolPipelineCycle{&first, &second} {
		path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", cycle.Configuration.Target, "runs", cycle.Maintenance.OperationID+".json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var owned replenish.Run
		if json.Unmarshal(data, &owned) != nil {
			t.Fatal("invalid run fixture")
		}
		owned.At, owned.FinishedAt = cycle.StartedAt, cycle.FinishedAt
		owned.PolicyRevision, owned.ConfigRevision = cycle.Maintenance.PolicyRevision, cycle.Maintenance.ConfigRevision
		owned.PolicySnapshot = &replenish.RunPolicy{IntervalMinutes: cycle.Configuration.Policy.IntervalMinutes}
		owned.Action, owned.Code = "observe", "satisfied"
		if cycle == &second {
			owned.Action, owned.Code = "auto-maintain", "automatic_complete"
			owned.CleanupStage = &replenish.RunStage{Code: "automatic_disabled"}
			owned.ReplenishStage = &replenish.RunStage{Code: "gap_rechecked"}
			claim := replenish.ClaimRef{ID: strings.Repeat("a", 64), OperationID: "history-upload-child", Generation: 1}
			owned.Claims = []replenish.ClaimRef{claim}
			owned.Results = []replenish.UploadResult{{ID: claim.ID, OperationID: claim.OperationID, State: "available", Outcome: "not_sent", Code: "gap_rechecked"}}
		}
		cycle.Maintenance = poolMaintenanceProjection(owned)
		if err := s.poolPipeline.saveJSON(t.Context(), path, owned); err != nil {
			t.Fatal(err)
		}
	}
	current := historyPoolCycle("history-parent-current", "cpa", base.Add(124*time.Second))
	current.Phase, current.FinishedAt, current.RepairsDone, current.MaintenanceDone = "repair_wait", time.Time{}, false, false
	current.Maintenance = poolPipelineMaintenance{}
	current.Children = []poolPipelineChild{historyPoolChild(current, "history-current-child", "admitted")}
	current.Children[0].State = jobs.AutomaticChildState{Ref: current.Children[0].Ref, JobID: current.Children[0].Candidate.JobID,
		Admitted: true, Status: "waiting_input", PersistenceConfirmed: true}
	writePoolHistoryCycle(t, s, first)
	writePoolHistoryCycle(t, s, second)
	document := poolPipelineDocument{SchemaVersion: 1, Revision: 2, Next: map[string]time.Time{}, Last: &first, Current: &current}
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	before := poolHistoryFiles(t, s.cfg.OutputRoot)
	for _, target := range []string{"", "sub2api", "cpa"} {
		want := []poolHistoryTestRow{}
		if target != "cpa" {
			for n := range legacyCount {
				if n == 122 || n == 110 {
					continue
				}
				want = append(want, poolHistoryTestRow{OperationID: fmt.Sprintf("local-%08d", n), Target: "sub2api", At: base.Add(time.Duration(n) * time.Second)})
			}
			want = append(want, poolHistoryTestRow{OperationID: first.ID, Target: "sub2api", At: first.StartedAt}, poolHistoryTestRow{OperationID: second.ID, Target: "sub2api", At: second.StartedAt})
		}
		if target != "sub2api" {
			want = append(want, poolHistoryTestRow{OperationID: current.ID, Target: "cpa", At: current.StartedAt})
		}
		sort.Slice(want, func(i, j int) bool {
			if want[i].At.Equal(want[j].At) {
				return want[i].Target+"/"+want[i].OperationID < want[j].Target+"/"+want[j].OperationID
			}
			return want[i].At.After(want[j].At)
		})
		var actual []poolHistoryTestRow
		for page := 1; page <= (len(want)+16)/17+1; page++ {
			rows, total, _ := readPoolHistoryPage(t, s, fmt.Sprintf("target=%s&page=%d&pageSize=17", target, page))
			if total != len(want) {
				t.Fatalf("target %q total=%d want=%d", target, total, len(want))
			}
			actual = append(actual, rows...)
		}
		if len(actual) != len(want) {
			t.Fatal("pagination lost or duplicated parent/child rows", target, len(actual), len(want))
		}
		for i := range want {
			if actual[i].OperationID != want[i].OperationID || actual[i].Target != want[i].Target {
				t.Fatalf("target %q row %d=%s/%s want=%s/%s", target, i, actual[i].Target, actual[i].OperationID, want[i].Target, want[i].OperationID)
			}
		}
	}
	for _, lookup := range []struct{ id, parent string }{{first.ID, first.ID}, {first.Maintenance.OperationID, first.ID}, {first.Children[0].Ref.ChildID, first.ID}, {"history-upload-child", second.ID}} {
		rows, total, body := readPoolHistoryPage(t, s, "target=sub2api&operationId="+lookup.id+"&page=1&pageSize=25")
		if total != 1 || len(rows) != 1 || rows[0].OperationID != lookup.parent || rows[0].Action != "pool-inspection" || rows[0].Maintenance == nil {
			t.Fatal("child lookup did not return its one complete parent", lookup.id, total, rows)
		}
		for _, private := range []string{"private-oauth-result-canary", "private-candidate-canary", "private-identity-canary", "private-remote-canary", "oauthResultId", "candidateRevision"} {
			if strings.Contains(body, private) {
				t.Fatal("history exposed private child implementation fields", private)
			}
		}
	}
	if after := poolHistoryFiles(t, s.cfg.OutputRoot); !reflect.DeepEqual(before, after) {
		t.Fatal("history lookup changed durable state")
	}
}

func TestPoolPipelineHistoryUsesCanonicalChildOutcome(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	cycle := historyPoolCycle("history-not-admitted", "cpa", time.Unix(1700001000, 0).UTC())
	child := historyPoolChild(cycle, "history-not-admitted-child", "not_admitted")
	child.Code = "not_admitted"
	cycle.Children = []poolPipelineChild{child}
	writePoolHistoryCycle(t, s, cycle)
	rows, total, _ := readPoolHistoryPage(t, s, "target=cpa&page=1&pageSize=25")
	if total != 1 || len(rows) != 1 || rows[0].Pipeline == nil || len(rows[0].Pipeline.Children) != 1 {
		t.Fatal("missing parent outcome")
	}
	got := rows[0].Pipeline.Children[0]
	if got.State != "settled" || !got.Settled || !got.PersistenceConfirmed || got.NeedsReview || got.Code != "not_admitted" {
		t.Fatal("confirmed non-admission became an unfinished historical child", got)
	}
}

func TestPoolPipelineHistoryCurrentStateOverridesArchiveAndRejectsCorruption(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	archived := historyPoolCycle("history-publication-window", "cpa", time.Unix(1700002000, 0).UTC())
	writePoolHistoryCycle(t, s, archived)
	current := archived
	current.Phase, current.FinishedAt = "finalizing", time.Time{}
	document := poolPipelineDocument{SchemaVersion: 1, Revision: 1, Next: map[string]time.Time{}, Current: &current}
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	rows, total, _ := readPoolHistoryPage(t, s, "target=cpa&page=1&pageSize=25")
	if total != 1 || len(rows) != 1 || rows[0].Pipeline == nil || rows[0].Pipeline.State != "finalizing" {
		t.Fatal("an archive published before state commit asserted completion")
	}
	badPath := filepath.Join(s.poolPipeline.root, "cycles", "history-malformed.json")
	if err := s.poolPipeline.persist(t.Context(), badPath, []byte("{")); err != nil {
		t.Fatal(err)
	}
	response := frontendRequest(s, http.MethodGet, "/api/pool-monitor/runs?target=cpa&page=1&pageSize=25", nil, s.token)
	if response.Code < 500 || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("damaged archived history was silently omitted", response.Code)
	}
	if response := frontendRequest(s, http.MethodGet, "/api/pool-monitor/runs?target=cpa", nil, ""); response.Code != http.StatusForbidden {
		t.Fatal("private history accepted without console authorization")
	}
}

func TestPoolPipelineHistoryWarmPagesLoadOnlySelectedCycleBodies(t *testing.T) {
	for _, count := range []int{100, 1000} {
		t.Run(fmt.Sprintf("cycles-%d", count), func(t *testing.T) {
			s := localReadConsole(t, 0, 0)
			base := time.Unix(1700010000, 0).UTC()
			for n := range count {
				cycle := historyPoolCycle(fmt.Sprintf("history-cached-%08d", n), "cpa", base.Add(time.Duration(n)*time.Second))
				data, err := json.Marshal(cycle)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(s.poolPipeline.root, "cycles", cycle.ID+".json")
				if runtime.GOOS == "windows" {
					err = privatefile.Write(t.Context(), path, data)
				} else {
					err = os.WriteFile(path, data, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			// Linux's shared version helper intentionally refuses recent ctime
			// observations. Wait only to exercise its supported cache boundary.
			if runtime.GOOS == "linux" {
				time.Sleep(1100 * time.Millisecond)
			}
			rows, total, _ := readPoolHistoryPage(t, s, "target=cpa&page=1&pageSize=15")
			if total != count || len(rows) != 15 {
				t.Fatal("incorrect cold history page")
			}
			cache := &s.poolPipeline.history
			cache.mu.Lock()
			before, cached := cache.cycleLoads, len(cache.cycles)
			cache.mu.Unlock()
			rows, total, _ = readPoolHistoryPage(t, s, "target=cpa&page=2&pageSize=15")
			cache.mu.Lock()
			after := cache.cycleLoads
			cache.mu.Unlock()
			if total != count || len(rows) != 15 || rows[0].OperationID != fmt.Sprintf("history-cached-%08d", count-16) {
				t.Fatal("incorrect warm history page")
			}
			if cached == count && after-before != 15 {
				t.Fatalf("warm page decoded %d cycle bodies, want the selected 15", after-before)
			}
			t.Logf("cycles=%d reusable_headers=%d warm_page_cycle_reads=%d", count, cached, after-before)
			// Preserve size and mtime while corrupting an off-page archive.
			// Only inode/ctime evidence can invalidate this formerly valid head.
			path := filepath.Join(s.poolPipeline.root, "cycles", "history-cached-00000000.json")
			original, err := os.ReadFile(path)
			info, statErr := os.Stat(path)
			if err != nil || statErr != nil {
				t.Fatal(err, statErr)
			}
			corrupt := bytes.Replace(original, []byte(`"phase":"settled"`), []byte(`"phase":"notreal"`), 1)
			if len(corrupt) != len(original) || bytes.Equal(corrupt, original) {
				t.Fatal("corruption fixture changed its size")
			}
			if err := os.WriteFile(path, corrupt, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			response := frontendRequest(s, http.MethodGet, "/api/pool-monitor/runs?target=cpa&page=1&pageSize=15", nil, s.token)
			if response.Code < 500 {
				t.Fatal("same-size/mtime archive corruption reused a trusted header", response.Code)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			_, total, _ = readPoolHistoryPage(t, s, "target=cpa&page=1&pageSize=15")
			if total != count-1 {
				t.Fatal("deleted archive survived in the header index", total)
			}
		})
	}
}

func TestPoolPipelineLegacyWhitespaceMigrationRoundTrips(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	data, err := s.readPoolMonitor()
	if err != nil || len(data) >= 60<<10 {
		t.Fatal("invalid legacy authority fixture", err)
	}
	legacy := append(bytes.Clone(data), bytes.Repeat([]byte(" "), (60<<10)-len(data))...)
	if err := privatefile.Write(t.Context(), s.poolMonitorFile(), legacy); err != nil {
		t.Fatal(err)
	}
	s.initializePoolMonitor()
	if !s.poolMonitorSchemaKnown || s.poolMonitorError != "" {
		t.Fatal("valid whitespace-heavy legacy authority was unreadable")
	}
	body := pipelinePoolPolicyBody(t, s, "sub2api", false)
	applyUnifiedPool(t, s, body)
	upgraded, err := s.readPoolMonitor()
	if err != nil || len(upgraded) <= 64<<10 || !bytes.Equal(s.poolMonitor.LegacyConfiguration, legacy) {
		t.Fatal("migration did not round-trip the byte-exact legacy archive", len(upgraded), err)
	}
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(restored.Close)
	if !restored.poolMonitorSchemaKnown || restored.poolMonitorError != "" || restored.poolMonitor.Version != 3 || restored.poolMonitor.Enabled ||
		!bytes.Equal(restored.poolMonitor.LegacyConfiguration, legacy) {
		t.Fatal("self-written migration exceeded restart bounds or activated automation")
	}
}
