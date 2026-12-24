package console

import (
	"embed"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func historyEndedWait() poolPipelineCycle {
	c := historyPoolCycle("ended-wait", "sub2api", time.Unix(1700000000, 0).UTC())
	c.Phase, c.Resolution, c.ResolvedAt = "resolved", "finish-waiting", c.FinishedAt
	c.RepairsDone, c.MaintenanceDone = false, false
	c.Maintenance = poolPipelineMaintenance{}
	child := historyPoolChild(c, "ended-repair", "admitted")
	child.State = jobs.AutomaticChildState{Ref: child.Ref, JobID: child.Candidate.JobID, Status: "failed", UploadStatus: "skipped",
		Admitted: true, ExecutionDone: true, PersistenceConfirmed: true, Settled: true, FinishedAt: c.FinishedAt}
	c.Children = []poolPipelineChild{child}
	return c
}

func assertHistoryWait(t *testing.T, s *Server, id string, closed bool) {
	t.Helper()
	rows, total, _ := readPoolHistoryPage(t, s, "target=sub2api&operationId="+id)
	if total != 1 || len(rows) != 1 || rows[0].Pipeline == nil || rows[0].Pipeline.ClosedWaiting != closed {
		t.Fatalf("history %q: want one parent with closedWaiting=%t, total=%d", id, closed, total)
	}
}

// Ending the wait can precede the next stage and leave intended work in
// the plan. A pending admission, unlike an untouched plan, is not proof.
func TestPoolHistoryArchiveClosedWaitingBeforeMaintenance(t *testing.T) {
	for _, name := range []string{"failed", "planned", "not-admitted", "intent", "unknown-upload", "unconfirmed-child",
		"old-timeout", "timeout-no-operation", "timeout-still-running", "timeout-unknown-upload"} {
		t.Run(name, func(t *testing.T) {
			s := localReadConsole(t, 0, 0)
			c := historyEndedWait()
			closed := true
			switch name {
			case "planned", "intent":
				next := historyPoolChild(c, "next-repair", name)
				next.Candidate.JobID = "another-job"
				c.Children = append(c.Children, next)
				closed = name == "planned"
			case "not-admitted":
				c.Maintenance = poolPipelineMaintenance{OperationID: "not-started", Code: "not_started", Found: true, Settled: true,
					PolicyRevision: c.Configuration.Policy.Revision, ConfigRevision: c.Configuration.ConfigRevision}
			case "unknown-upload":
				state := &c.Children[0].State
				state.Settled, state.NeedsReview, state.UploadStatus = false, true, "unknown"
				closed = false
			case "unconfirmed-child":
				c.Children[0].Code = "child_unconfirmed"
				closed = false
			case "old-timeout", "timeout-no-operation", "timeout-still-running", "timeout-unknown-upload":
				c.NeedsReview = true
				child := &c.Children[0]
				child.Code, child.State.Code = "recovery_pending", "recovery_pending"
				child.State.Settled, child.State.NeedsReview = false, true
				child.State.OperationAt, child.State.OAuthResultID = c.StartedAt, "synthetic-operation"
				closed = name == "old-timeout"
				switch name {
				case "timeout-no-operation":
					child.State.OAuthResultID = ""
				case "timeout-still-running":
					child.State.ExecutionDone = false
				case "timeout-unknown-upload":
					child.State.UploadStatus = "unknown"
				}
			}
			writePoolHistoryCycle(t, s, c)
			// A normal settlement under this same identity cannot stand in
			// for an explicit acknowledgement of the ended wait.
			manifest := filepath.Join(s.poolPipeline.root, "history-archive.json")
			ordinary := historyFixtureDigest("cycle\nsub2api\nended-wait\n2023-11-14T22:13:20Z")
			writeSafetyDocument(t, manifest, poolArchiveFile{SchemaVersion: 1, Keys: []string{ordinary}})
			assertArchivePage(t, s, "/api/pool-monitor/runs", 1, c.ID)
			if closed {
				assertClearHistory(t, s, "sub2api", 1, 0)
				assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
				assertClearHistory(t, s, "all", 0, 0)
				data, err := os.ReadFile(manifest)
				key := historyFixtureDigest("resolved-cycle\nsub2api\nended-wait\n2023-11-14T22:13:20Z")
				if err != nil || !strings.Contains(string(data), key) || !strings.Contains(string(data), ordinary) {
					t.Fatal("explicit wait must keep a separate manifest key", err)
				}
			} else {
				assertClearHistory(t, s, "sub2api", 0, 1)
				assertArchivePage(t, s, "/api/pool-monitor/runs", 1, c.ID)
			}
			assertHistoryWait(t, s, c.Children[0].Ref.ChildID, closed)
			if name == "old-timeout" {
				rows, _, body := readPoolHistoryPage(t, s, "operationId="+c.ID)
				child := rows[0].Pipeline.Children[0]
				if !child.Settled || !child.LoginFailed || child.NeedsReview || strings.Contains(body, "synthetic-operation") {
					t.Fatal("the exact timeout receipt lost the negative outcome or exposed a private grant identifier")
				}
			}
		})
	}
}

func TestPoolHistoryArchiveClosedWaitingRequiresPublishedParent(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	c := historyEndedWait()
	writePoolHistoryCycle(t, s, c)
	// archiveCycle writes the cycle first. Before the state commit the
	// previous current operation is still authoritative.
	active := c
	active.Phase, active.Resolution, active.FinishedAt, active.ResolvedAt = "repair_wait", "", time.Time{}, time.Time{}
	document := poolPipelineDocument{SchemaVersion: 1, Current: &active, Next: map[string]time.Time{}}
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	assertClearHistory(t, s, "all", 0, 1)
	assertHistoryWait(t, s, c.ID, false)

	document.Current, document.Last = nil, &c
	document.Next[c.Configuration.Target] = c.nextInspection()
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	before := poolHistoryFiles(t, s.cfg.OutputRoot)
	assertClearHistory(t, s, "all", 1, 0)
	assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
	assertHistoryWait(t, s, c.ID, true)
	after := poolHistoryFiles(t, s.cfg.OutputRoot)
	delete(after, filepath.Join(s.poolPipeline.root, "history-archive.json"))
	if !reflect.DeepEqual(before, after) {
		t.Fatal("clearing a published wait changed its original state or next inspection")
	}

	// When Last moves on, an unconfirmed child in the historical journal
	// must reappear despite the exact same manifest key.
	document.Last = nil
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
	c.Children[0].Code = "child_unconfirmed"
	writePoolHistoryCycle(t, s, c)
	assertClearHistory(t, s, "all", 0, 1)
	assertHistoryWait(t, s, "", false)
}

// A fully failed preparation can have an exact receipt proving that no
// upload was sent. Its original maintenance owner must be checked on every
// read, including after the archive and subsequent owner cache hits.
func TestPoolHistoryArchiveClosedWaitingMaintenance(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	c := historyEndedWait()
	c.Configuration.Policy.Enabled, c.RepairsDone = true, true
	candidate := replenish.AccountCandidate{AccountID: "ended-job", JobID: "ended-job", SourceID: "account:ended-job"}
	run := replenish.Run{Schema: 1, OperationID: "ended-maintenance", At: c.StartedAt, FinishedAt: c.FinishedAt, Target: c.Configuration.Target,
		Action: "auto-maintain", Code: "account_wait_ended", PolicyRevision: c.Configuration.Policy.Revision, ConfigRevision: c.Configuration.ConfigRevision,
		PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: c.Configuration.Policy.IntervalMinutes},
		CleanupStage:   &replenish.RunStage{Code: "automatic_disabled"}, ReplenishStage: &replenish.RunStage{Code: "account_wait_ended"}}
	run.AccountAttempts = []replenish.AccountAttempt{{
		AccountPreparation: replenish.AccountPreparation{Candidate: candidate, JobID: candidate.JobID, ChildID: "ended-preparation", Status: "failed",
			ExecutionDone: true, PersistenceConfirmed: true, Settled: true},
		Delivery: replenish.AccountDelivery{OperationID: "ended-preparation", ParentOperationID: run.OperationID, Target: run.Target, PolicyRevision: run.PolicyRevision,
			ConfigRevision: run.ConfigRevision, Instance: "https://fixture.invalid", SourceID: candidate.SourceID, JobID: candidate.JobID, AccountID: candidate.AccountID,
			Marker: "tosub2-upload-v1-" + strings.Repeat("a", 64), Outcome: "not_sent", Code: run.Code},
	}}
	if !run.Settled() {
		t.Fatal("fixture needs complete negative delivery evidence")
	}
	c.Maintenance = poolMaintenanceProjection(run)
	writePoolHistoryCycle(t, s, c)
	doc := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{c.Configuration.Target: c.nextInspection()}}
	if err := s.poolPipeline.saveDocument(t.Context(), &doc); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", run.Target, "runs", run.OperationID+".json")
	writeSafetyDocument(t, path, run)
	before := poolHistoryFiles(t, s.cfg.OutputRoot)
	assertClearHistory(t, s, "cpa", 0, 0)
	assertClearHistory(t, s, "sub2api", 1, 0)
	assertClearHistory(t, s, "sub2api", 0, 0)
	for _, path := range []string{"/api/pool-monitor/runs", "/api/inventory/runs", "/api/inventory/run-summary"} {
		assertArchivePage(t, s, path+"?target=sub2api&page=1&pageSize=10", 0)
	}
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(restored.Close)
	assertArchivePage(t, restored, "/api/pool-monitor/runs", 0)
	for _, id := range []string{c.ID, c.Children[0].Ref.ChildID, run.OperationID, run.AccountAttempts[0].ChildID} {
		assertHistoryWait(t, restored, id, true)
	}
	assertArchivePage(t, restored, "/api/inventory/runs?operationId="+run.OperationID, 1, run.OperationID)
	after := poolHistoryFiles(t, s.cfg.OutputRoot)
	delete(after, filepath.Join(s.poolPipeline.root, "history-archive.json"))
	if !reflect.DeepEqual(before, after) {
		t.Fatal("display archive modified recovery evidence")
	}
	for _, code := range []string{"account_wait_ended_review", "different_result"} {
		changed := run
		changed.Code = code
		writeSafetyDocument(t, path, changed)
		assertClearHistory(t, s, "all", 0, 1)
		assertArchivePage(t, s, "/api/pool-monitor/runs", 1, c.ID)
		assertHistoryWait(t, s, c.ID, false)
		writeSafetyDocument(t, path, run)
		assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	assertClearHistory(t, s, "all", 0, 1)
	assertHistoryWait(t, s, "", false)
}

// A recent write may not have a reusable filesystem version. A previously
// clearable parent cannot authorize hiding a now-unknown delivery.
func TestPoolHistoryArchiveUnversionedWaitChanged(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	c := historyEndedWait()
	writePoolHistoryCycle(t, s, c)
	p := s.poolPipeline
	snapshot, err := p.historyCycles(t.Context(), "sub2api")
	if err != nil || len(snapshot.rows) != 1 {
		t.Fatal("missing cycle", err)
	}
	row := snapshot.rows[0]
	row.Version = poolHistoryFileVersion{}
	if _, err := p.hydrateHistoryCycle(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	c.NeedsReview = true
	state := &c.Children[0].State
	state.UploadStatus, state.Settled, state.NeedsReview = "unknown", false, true
	writePoolHistoryCycle(t, s, c)
	if _, err := p.hydrateHistoryCycle(t.Context(), row); err != errPoolHistoryChanged {
		t.Fatal("stale wait would hide unknown delivery", err)
	}
}
