package console

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func TestPoolAccountSourceConfirmCannotAdmitMissingOrQueuedChild(t *testing.T) {
	s, request, logins := newPoolAccountSourceFixture(t, "cpa")
	job := importPoolSourceAccount(t, s, "confirmation-source", nil)
	p := replenish.AccountPreparation{Candidate: accountSourceCandidate(job), ChildID: "confirmation-child", JobID: job.ID, ExecutionDone: true}
	if _, err := s.confirmPoolAccount(t.Context(), request, p); !errors.Is(err, jobs.ErrAutomaticChildNotFound) {
		t.Fatal("confirmation invented a missing preparation", err)
	}
	if _, err := s.inspectPoolAccount(t.Context(), request, p); !errors.Is(err, jobs.ErrAutomaticChildNotFound) {
		t.Fatal("missing receipt was silently recreated", err)
	}
	queued, err := s.preparePoolAccount(t.Context(), request, p.Candidate, p.ChildID)
	if err != nil || queued.ExecutionDone || queued.Status != jobs.StatusQueued {
		t.Fatal("expected a queued child", err)
	}
	if _, err := s.confirmPoolAccount(t.Context(), request, queued); !errors.Is(err, jobs.ErrAutomaticChildInvalid) {
		t.Fatal("active child was eligible for confirmation", err)
	}
	if got, err := s.inspectPoolAccount(t.Context(), request, p); err != nil || got != queued || logins.Load() != 0 {
		t.Fatal("confirmation changed the queued child", err)
	}
}

func TestPoolAccountSourceRequiresConfirmedPolicy(t *testing.T) {
	s := newPoolV3Fixture(t, "cpa").server
	s.poolMonitorWrite = func(ctx context.Context, path string, content []byte) error {
		if err := privatefile.Write(ctx, path, content); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "cpa", false), s.token)
	if reply.Code != http.StatusServiceUnavailable || !s.poolMonitorUncertain || s.poolAccountSourceAvailable() {
		t.Fatal("unconfirmed policy exposed the new source", reply.Code)
	}
	s.poolMonitorWrite = nil
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	if s.poolMonitorUncertain || s.poolMonitor.Enabled || !s.poolAccountSourceAvailable() {
		t.Fatal("explicit confirmation did not restore manual account-source eligibility")
	}
}
