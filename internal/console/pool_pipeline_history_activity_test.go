package console

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func assertHistoryActivity(t *testing.T, s *Server, path string, total int, expected ...string) {
	t.Helper()
	w := frontendRequest(s, http.MethodGet, path, nil, s.token)
	var page struct {
		Items    []poolHistoryTestRow
		Activity *string
		Total    int
	}
	u, err := url.Parse(path)
	if err != nil || w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Items == nil {
		t.Fatalf("%s HTTP %d", path, w.Code)
	}
	ids := make([]string, len(page.Items))
	for i := range ids {
		ids[i] = page.Items[i].OperationID
	}
	if page.Total != total || !slices.Equal(ids, expected) {
		t.Errorf("%s got total %d rows %v, want %d %v", path, page.Total, ids, total, expected)
	}
	if value := u.Query().Get("activity"); value == "" && page.Activity != nil || value != "" && (page.Activity == nil || *page.Activity != value) {
		t.Errorf("%s missing or unexpected activity echo", path)
	}
}

func TestHistoryActivityBeforePaginationAndAcrossTargets(t *testing.T) {
	s := localReadConsole(t, 5, 0)
	base := time.Unix(1700000000, 0).UTC()
	write := func(target, id, action string, offset int, row replenish.Run) {
		row.Schema, row.OperationID, row.Target, row.Action = 1, id, target, action
		row.At = base.Add(time.Duration(offset) * time.Second)
		row.FinishedAt, row.Code = row.At.Add(time.Second), "done"
		writeSafetyDocument(t, filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", target, "runs", id+".json"), row)
	}
	write("sub2api", "clean-rejected", "cleanup", 8, replenish.Run{CleanupResults: []replenish.CleanupResult{{Outcome: "rejected", OperationID: "clean-rejected"}}})
	write("sub2api", "unsent-clean", "cleanup", 7, replenish.Run{Planned: 2, Pending: 2, CleanupResults: []replenish.CleanupResult{{Outcome: "retained"}, {Outcome: "not_sent", OperationID: "prior-delete"}}})
	write("sub2api", "manual-uploaded", "manual-upload", 5, replenish.Run{Dispatched: 1, Accepted: 1})
	write("sub2api", "manual-canceled", "manual-upload", 6, replenish.Run{Planned: 1, Results: []replenish.UploadResult{{State: "available", Outcome: "not_sent", Code: "management_unauthorized"}}})
	write("sub2api", "replenished", "automatic", -1, replenish.Run{ReplenishStage: &replenish.RunStage{Dispatched: 1}})
	write("sub2api", "account-login", "execute", -2, replenish.Run{AccountAttempts: []replenish.AccountAttempt{{AccountPreparation: replenish.AccountPreparation{ChildID: "prepared-login", Status: "failed"}, Delivery: replenish.AccountDelivery{Outcome: "not_sent"}}}})
	write("cpa", "account-upload", "execute", 9, replenish.Run{AccountAttempts: []replenish.AccountAttempt{{AccountPreparation: replenish.AccountPreparation{ChildID: "prepared-upload", Status: "succeeded", AuthorizationSaved: true}, Delivery: replenish.AccountDelivery{Outcome: "unknown"}}}})
	before := poolHistoryFiles(t, s.cfg.OutputRoot)
	for _, path := range []string{"/api/inventory/runs?", "/api/pool-monitor/runs?"} {
		assertHistoryActivity(t, s, path+"activity=any&page=1&pageSize=2", 5, "account-upload", "clean-rejected")
		assertHistoryActivity(t, s, path+"activity=any&page=2&pageSize=2", 5, "manual-uploaded", "replenished")
		assertHistoryActivity(t, s, path+"activity=any&page=3&pageSize=2", 5, "account-login")
		assertHistoryActivity(t, s, path+"activity=any&page=4&pageSize=2", 5)
		assertHistoryActivity(t, s, path+"activity=other", 1, "manual-uploaded")
		assertHistoryActivity(t, s, path+"activity=cleanup", 1, "clean-rejected")
		assertHistoryActivity(t, s, path+"activity=replenish", 2, "account-upload", "replenished")
		assertHistoryActivity(t, s, path+"activity=relogin", 2, "account-upload", "account-login")
		assertHistoryActivity(t, s, path+"activity=relogin&target=sub2api", 1, "account-login")
		assertHistoryActivity(t, s, path+"activity=replenish&operationId=prepared-login", 0)
		assertHistoryActivity(t, s, path+"activity=replenish&operationId=prepared-upload", 1, "account-upload")
		assertHistoryActivity(t, s, path+"activity=&pageSize=1", 12, "account-upload")
	}
	assertHistoryActivity(t, s, "/api/inventory/run-summary?target=sub2api&page=2&pageSize=2&activity=any", 4, "", "")
	if !reflect.DeepEqual(before, poolHistoryFiles(t, s.cfg.OutputRoot)) {
		t.Fatal("filter modified journals")
	}
}

func TestHistoryActivityParentUnionArchiveAndExactChildLookup(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	base := time.Unix(1700000000, 0).UTC()
	cycle := historyPoolCycle("many-actions", "sub2api", base)
	cycle.Configuration.Policy.Enabled = true
	cycle.Configuration.Policy.CleanupEnabled = true
	child := historyPoolChild(cycle, "repair-attempt", "admitted")
	child.State = jobs.AutomaticChildState{Ref: child.Ref, JobID: child.Candidate.JobID, Admitted: true, ExecutionDone: true, PersistenceConfirmed: true, Settled: true, Status: "failed", FinishedAt: cycle.FinishedAt}
	cycle.Children = []poolPipelineChild{child}
	claim := replenish.ClaimRef{ID: strings.Repeat("a", 64), OperationID: "upload-attempt", Generation: 1}
	run := replenish.Run{Schema: 1, OperationID: "many-receipts", Target: "sub2api", Action: "auto-maintain", At: base, FinishedAt: cycle.FinishedAt, Code: "automatic_complete",
		PolicyRevision: cycle.Configuration.Policy.Revision, ConfigRevision: cycle.Configuration.ConfigRevision,
		PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: 5, CleanupEnabled: true}, Claims: []replenish.ClaimRef{claim},
		Planned: 1, Dispatched: 1, Accepted: 1, CleanupDispatched: 1, Cleaned: 1,
		CleanupStage:   &replenish.RunStage{Code: "cleanup_complete", Planned: 1, Dispatched: 1, Cleaned: 1},
		ReplenishStage: &replenish.RunStage{Code: "satisfied", Planned: 1, Dispatched: 1, Accepted: 1},
		Results:        []replenish.UploadResult{{ID: claim.ID, OperationID: claim.OperationID, Outcome: "saved", State: "accepted", Code: "remote_accepted", RemoteID: "1"}},
		CleanupResults: []replenish.CleanupResult{{OperationID: "many-receipts", RemoteID: "2", Outcome: "deleted", Code: "delete_confirmed"}}}
	cycle.Maintenance = poolMaintenanceProjection(run)
	if cycle.valid() {
		t.Fatal("settled history accepted an ambiguous repair and cleanup order")
	}
	cycle.RepairBeforeCleanup = true
	writeSafetyDocument(t, filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", run.OperationID+".json"), run)
	writePoolHistoryCycle(t, s, cycle)
	for _, status := range []string{"canceled", "skipped", "not_admitted"} {
		skipped := historyPoolCycle("no-action-"+status, "sub2api", base.Add(time.Second))
		row := historyPoolChild(skipped, skipped.ID+"-child", "admitted")
		row.State = jobs.AutomaticChildState{Ref: row.Ref, JobID: row.Candidate.JobID, Admitted: true, ExecutionDone: true, PersistenceConfirmed: true, Settled: true, Status: status, FinishedAt: skipped.FinishedAt}
		if status == "not_admitted" {
			row.Admission, row.State.Admitted = status, false
		}
		skipped.Children = []poolPipelineChild{row}
		writePoolHistoryCycle(t, s, skipped)
	}
	const path = "/api/pool-monitor/runs?activity="
	for _, filter := range []string{"any", "cleanup", "replenish", "relogin"} {
		assertHistoryActivity(t, s, path+filter, 1, cycle.ID)
	}
	assertHistoryActivity(t, s, path+"other", 0)
	assertHistoryActivity(t, s, "/api/inventory/runs?activity=relogin", 0)
	writeSafetyDocument(t, filepath.Join(s.poolPipeline.root, "history-archive.json"), poolArchiveFile{SchemaVersion: 1, Keys: []string{
		historyFixtureDigest("cycle\nsub2api\nmany-actions\n2023-11-14T22:13:20Z"),
		historyFixtureDigest("run\nsub2api\nmany-receipts\n2023-11-14T22:13:20Z"),
	}})
	assertHistoryActivity(t, s, path+"any", 0)
	assertHistoryActivity(t, s, "/api/inventory/runs?activity=any", 0)
	for _, id := range []string{cycle.ID, child.Ref.ChildID, claim.OperationID, run.OperationID} {
		for _, filter := range []string{"cleanup", "replenish", "relogin"} {
			assertHistoryActivity(t, s, path+filter+"&operationId="+id, 1, cycle.ID)
		}
		assertHistoryActivity(t, s, path+"other&operationId="+id, 0)
	}
	assertHistoryActivity(t, s, "/api/inventory/runs?activity=cleanup&operationId="+claim.OperationID, 1, run.OperationID)
}

func TestHistoryActivityRejectsInvalidAndPreservesWire(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	for _, path := range []string{"/api/pool-monitor/runs?", "/api/inventory/runs?", "/api/inventory/run-summary?target=cpa&page=1&pageSize=10&"} {
		for _, invalid := range []string{"activity=all", "activity=UNKNOWN", "activity=other&activity=any", "activity=&activity=", "activity=%FF", "activity=%GG"} {
			if got := frontendRequest(s, http.MethodGet, path+invalid, nil, s.token); got.Code != http.StatusBadRequest {
				t.Errorf("%s%s returned HTTP %d", path, invalid, got.Code)
			}
		}
		for _, empty := range []string{"", "activity="} {
			assertHistoryActivity(t, s, path+empty, 0)
		}
	}
}

func TestHistoryActivityTracksCurrentChildWithoutAdmissionGuesses(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	current := historyPoolCycle("active-repair-cycle", "cpa", time.Unix(1700000000, 0).UTC())
	current.Phase, current.FinishedAt, current.RepairsDone, current.MaintenanceDone = "repair_wait", time.Time{}, false, false
	current.Maintenance = poolPipelineMaintenance{}
	child := historyPoolChild(current, "active-repair-login", "admitted")
	child.State = jobs.AutomaticChildState{Ref: child.Ref, JobID: child.Candidate.JobID, Admitted: true, PersistenceConfirmed: true}
	current.Children = []poolPipelineChild{child}
	doc := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: &current}
	for _, tc := range []struct {
		status  string
		matches bool
	}{{"queued", false}, {"running", true}, {"waiting_input", true}, {"finalizing", true}} {
		current.Children[0].State.Status = tc.status
		doc.Revision++
		if err := s.poolPipeline.saveDocument(t.Context(), &doc); err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{"activity=any", "activity=relogin&operationId=active-repair-login"} {
			path := "/api/pool-monitor/runs?target=cpa&" + query
			if tc.matches {
				assertHistoryActivity(t, s, path, 1, current.ID)
			} else {
				assertHistoryActivity(t, s, path, 0)
			}
		}
		assertHistoryActivity(t, s, "/api/pool-monitor/runs?activity=replenish", 0)
	}
}
