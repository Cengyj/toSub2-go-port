package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

func poolWaitingRun(t *testing.T, s *Server, action string, scheduled bool) replenish.Run {
	t.Helper()
	const target = "sub2api"
	p, err := s.replenish.ExportPolicy(target)
	if err != nil {
		t.Fatal(err)
	}
	c := s.inventoryConnection(target)
	r := replenish.Run{Schema: 1, Target: target, OperationID: "original-wait", Action: action, At: time.Now().UTC(),
		PolicyRevision: p.Revision, ConfigRevision: c.Revision, Code: "waiting_account", Scheduled: scheduled}
	if action == "auto-maintain" {
		r.CleanupStage = &replenish.RunStage{Code: "automatic_disabled"}
		r.ReplenishStage = &replenish.RunStage{Code: r.Code}
	}
	candidate := replenish.AccountCandidate{AccountID: "original-job", SourceID: "account:original-job", JobID: "original-job", Email: "original@example.invalid"}
	r.AccountAttempts = []replenish.AccountAttempt{{
		AccountPreparation: replenish.AccountPreparation{Candidate: candidate, ChildID: "original-child", JobID: candidate.JobID, NeedsReview: true, Code: "account_prepare_unconfirmed"},
		Delivery: replenish.AccountDelivery{Target: target, Instance: c.BaseURL, ParentOperationID: r.OperationID, OperationID: "original-child",
			SourceID: candidate.SourceID, AccountID: candidate.AccountID, JobID: candidate.JobID, PolicyRevision: p.Revision, ConfigRevision: c.Revision, Marker: "tosub2-upload-v1-" + strings.Repeat("a", 64)},
	}}
	if r.WaitingChildID() == "" {
		t.Fatal("inconsistent fixture")
	}
	base := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", target)
	writeSafetyDocument(t, filepath.Join(base, "runs", r.OperationID+".json"), r)
	writeSafetyDocument(t, filepath.Join(base, "waiting-accounts", r.OperationID+".json"), map[string]any{"schema": 1, "operationId": r.OperationID})
	if scheduled {
		writeSafetyDocument(t, filepath.Join(base, "scheduled-operation.json"), map[string]any{"operationId": r.OperationID, "intervalMinutes": p.IntervalMinutes})
	}
	return r
}

func poolLegacyWaitVisible(t *testing.T, s *Server, run replenish.Run) bool {
	t.Helper()
	for _, filter := range []string{"", "&operationId=" + run.OperationID} {
		w := frontendRequest(s, http.MethodGet, "/api/pool-monitor/runs?target="+run.Target+filter, nil, s.token)
		var page struct {
			Items []struct {
				LegacyWait  bool
				OperationID string
			}
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 1 || page.Items[0].OperationID != run.OperationID {
			t.Fatal("missing history row", w.Code)
		}
		if !page.Items[0].LegacyWait {
			return false
		}
	}
	return true
}

func TestPoolLegacyWaitRequiresBoundExplicitResolution(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		version      int
		scheduled    bool
	}{{"v1-scheduled", "auto-maintain", 1, true}, {"v2-independent", "automatic", 2, false}, {"v2-scheduled", "auto-maintain", 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, tc.version, "inventory", "sub2api")
			s := f.server
			run := poolWaitingRun(t, s, tc.action, tc.scheduled)
			if !poolLegacyWaitVisible(t, s, run) {
				t.Fatal("independent legacy wait was inaccessible")
			}
			path := "/api/inventory/targets/" + run.Target + "/finish-waiting"
			body := map[string]any{"operationId": run.OperationID, "policyRevision": run.PolicyRevision, "configRevision": run.ConfigRevision}
			for _, action := range []string{"", "execute", "cleanup"} {
				if action != "" {
					body["expectedAction"] = action
				}
				if got := frontendRequest(s, http.MethodPost, path, body, s.token); got.Code < 400 {
					t.Fatal("wrong original action released a wait", action)
				}
			}
			body["expectedAction"] = run.Action
			body["policyRevision"] = run.PolicyRevision + 1
			if got := frontendRequest(s, http.MethodPost, path, body, s.token); got.Code != http.StatusConflict {
				t.Fatal("stale policy was accepted", got.Code)
			}
			body["policyRevision"] = run.PolicyRevision
			if got := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, run.Target, false), s.token); got.Code != http.StatusConflict {
				t.Fatal("wait did not fence migration", got.Code)
			}
			// A missing aggregate cannot prove the original worker has exited.
			if w := frontendRequest(s, http.MethodPost, path, body, s.token); w.Code < 400 {
				t.Fatal("absence of Jobs evidence released a legacy wait")
			}
			job, err := s.jobs.Submit(jobs.Spec{ID: "original-job", Email: "original@example.invalid"})
			if err != nil || !s.jobs.Cancel(job.ID) {
				t.Fatal("could not create isolated aggregate proof", err)
			}
			for range 2 {
				w := frontendRequest(s, http.MethodPost, path, body, s.token)
				var result replenish.Run
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Code != "account_wait_ended_review" || result.Action != run.Action || result.FinishedAt.IsZero() || len(result.AccountAttempts) != 1 || !result.AccountAttempts[0].NeedsReview || result.Dispatched != 0 || result.Accepted != 0 {
					t.Fatal("local end lost missing receipt evidence", w.Code, result.Code)
				}
			}
			if poolLegacyWaitVisible(t, s, run) || f.remoteRequests.Load() != 0 {
				t.Fatal("local acknowledgement repeated work")
			}
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, run.Target, false))
		})
	}
}

func TestPoolLegacyWaitRequiresIndexAndLegacyOwnership(t *testing.T) {
	for _, tc := range []string{"missing-index", "another-schedule", "modern"} {
		t.Run(tc, func(t *testing.T) {
			f := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api")
			s := f.server
			if tc == "modern" {
				applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", false))
			}
			run := poolWaitingRun(t, s, "auto-maintain", tc == "another-schedule")
			base := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", run.Target)
			if tc == "missing-index" {
				if err := os.Remove(filepath.Join(base, "waiting-accounts", run.OperationID+".json")); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "another-schedule" {
				writeSafetyDocument(t, filepath.Join(base, "scheduled-operation.json"), map[string]any{"operationId": "elsewhere", "intervalMinutes": 10})
			}
			if poolLegacyWaitVisible(t, s, run) {
				t.Fatal("exposed a standalone ending for a non-owned run")
			}
			w := frontendRequest(s, http.MethodPost, "/api/inventory/targets/"+run.Target+"/finish-waiting", map[string]any{"operationId": run.OperationID, "expectedAction": run.Action, "policyRevision": run.PolicyRevision, "configRevision": run.ConfigRevision}, s.token)
			after, err := s.replenish.RunReceipt(t.Context(), run.Target, run.OperationID)
			if w.Code < 400 || err != nil || after.Code != "waiting_account" || !after.FinishedAt.IsZero() || f.remoteRequests.Load() != 0 {
				t.Fatal("non-owned run changed", w.Code, err)
			}
		})
	}
}

func TestPoolAccountWorkerRequiresPendingV3Parent(t *testing.T) {
	for _, tc := range []string{"legacy", "finished", "not-waiting", "already-sent", "another-child", "waiting"} {
		t.Run(tc, func(t *testing.T) {
			s := newPoolV3LegacyFixture(t, 2, "inventory", "sub2api").server
			if tc != "legacy" {
				applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", false))
			}
			run := poolWaitingRun(t, s, "execute", false)
			ref := jobs.AutomationRef{CycleID: run.OperationID, ChildID: run.AccountAttempts[0].ChildID, Target: run.Target, PolicyRevision: run.PolicyRevision, ConfigRevision: run.ConfigRevision, Purpose: jobs.AutomaticPurposeReplenishAccount}
			switch tc {
			case "finished":
				run.FinishedAt = time.Now().UTC()
			case "not-waiting":
				run.Code = "started"
			case "already-sent":
				run.AccountAttempts[0].Delivery.Outcome = "unknown"
			case "another-child":
				ref.ChildID = "another-child"
			}
			writeSafetyDocument(t, filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", run.Target, "runs", run.OperationID+".json"), run)
			release, err := s.guardPoolPipelineChild(t.Context(), ref)
			if release != nil {
				defer release()
			}
			if tc == "waiting" {
				if err != nil || release == nil {
					t.Fatal("confirmed disabled v3 lost its manual worker", err)
				}
			} else if !errors.Is(err, jobs.ErrAutomaticChildChanged) || release != nil {
				t.Fatal("worker admitted without a matching waiting parent", err)
			}
		})
	}
}
