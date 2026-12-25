package console

import (
	"errors"
	"net/http"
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

func TestPoolIndependentWaitRejectsAutomaticWork(t *testing.T) {
	for _, action := range []string{"automatic", "auto-maintain"} {
		t.Run(action, func(t *testing.T) {
			f := newPoolV3Fixture(t, "sub2api")
			s := f.server
			run := poolWaitingRun(t, s, action, true)
			path := "/api/inventory/targets/sub2api/finish-waiting"
			for _, expected := range []string{"", "execute", action} {
				body := map[string]any{"operationId": run.OperationID, "policyRevision": run.PolicyRevision, "configRevision": run.ConfigRevision, "expectedAction": expected}
				w := frontendRequest(s, http.MethodPost, path, body, s.token)
				if w.Code != http.StatusConflict {
					t.Fatal("independent resolution claimed automatic work", w.Code)
				}
			}
			indexed, err := s.replenish.HasAccountWait(run.Target, run.OperationID)
			if err != nil || !indexed || f.remoteRequests.Load() != 0 {
				t.Fatal("rejection altered the pending reservation", err)
			}
		})
	}
}

func TestPoolAccountWorkerRequiresPendingV3Parent(t *testing.T) {
	for _, tc := range []string{"finished", "not-waiting", "already-sent", "another-child", "waiting"} {
		t.Run(tc, func(t *testing.T) {
			s := newPoolV3Fixture(t, "sub2api").server
			applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "sub2api", false))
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
