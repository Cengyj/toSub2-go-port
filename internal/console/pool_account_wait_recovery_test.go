package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

func TestPoolAccountSourceRequiresConfirmedMigration(t *testing.T) {
	s := newPoolV3LegacyFixture(t, 2, "inventory", "cpa").server
	s.poolMonitorWrite = func(ctx context.Context, path string, content []byte) error {
		if err := privatefile.Write(ctx, path, content); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", pipelinePoolPolicyBody(t, s, "cpa", false), s.token)
	if reply.Code != http.StatusServiceUnavailable || !s.poolMonitorUncertain || s.poolAccountSourceAvailable() {
		t.Fatal("unconfirmed migration exposed the new source", reply.Code)
	}
	s.poolMonitorWrite = nil
	applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, "cpa", false))
	if s.poolMonitorUncertain || s.poolMonitor.Enabled || !s.poolAccountSourceAvailable() {
		t.Fatal("explicit confirmation did not restore manual account-source eligibility")
	}
}

func TestPoolAccountSourceLegacyInventoryOnlyUntilExplicitMigration(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(target+"/"+version, func(t *testing.T) {
				s, _, logins := newPoolAccountSourceFixture(t, target)
				remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.Method + " " + r.URL.Path {
					case "GET /api/v1/admin/accounts":
						writeScopedList(w)
					case "GET /v8/management/credentials":
						_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "total": 0, "page": 1, "page_size": 100,
							"has_more": false, "observed_at": time.Now().UTC()})
					default:
						t.Error("unexpected management request", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				t.Cleanup(remote.Close)
				connectSharedMonitors(t, s, remote.URL, remote.URL)
				legacyPath, legacy := safetyInventoryPolicy(t, s, target, true, false)
				s.poolMonitorGate.Store(&poolMonitorGate{})
				s.initializePoolMonitor()
				if version == "v2" {
					applyUnifiedPool(t, s, unifiedPoolPolicyBody(t, s, "inventory", target))
				}
				authority := poolV3FileBytes(t, s.poolMonitorFile())
				importPoolSourceAccount(t, s, "legacy-source", nil)
				policy, err := s.replenish.ExportPolicy(target)
				if err != nil || !policy.Enabled || !readPoolV3Editor(t, s).MigrationRequired {
					t.Fatal("missing active legacy inventory policy", err)
				}
				revision := s.inventoryConnection(target).Revision
				for _, action := range []string{"preview", "execute", "scheduled"} {
					var run replenish.Run
					if action == "scheduled" {
						run, err = s.replenish.ScheduledStep(t.Context(), target)
					} else {
						run, err = s.replenish.Act(t.Context(), target, action, "legacy-"+action, policy.Revision, revision)
					}
					if err != nil || run.FinishedAt.IsZero() || len(run.AccountPlan) != 0 || len(run.AccountAttempts) != 0 || run.Dispatched != 0 || logins.Load() != 0 {
						t.Fatalf("legacy %s changed sources: code=%s plan=%d attempts=%d err=%v", action, run.Code, len(run.AccountPlan), len(run.AccountAttempts), err)
					}
				}
				if !bytes.Equal(legacy, poolV3FileBytes(t, legacyPath)) || !bytes.Equal(authority, poolV3FileBytes(t, s.poolMonitorFile())) {
					t.Fatal("legacy execution changed policy files")
				}
				applyPoolV3(t, s, pipelinePoolPolicyBody(t, s, target, false))
				updated, err := s.replenish.ExportPolicy(target)
				if err != nil {
					t.Fatal(err)
				}
				preview, err := s.replenish.Act(t.Context(), target, "preview", "migrated-preview", updated.Revision, revision)
				if err != nil || len(preview.AccountPlan) != 1 || len(preview.AccountAttempts) != 0 || logins.Load() != 0 {
					t.Fatal("explicit migration did not expose a read-only account plan", preview.Code, err)
				}
			})
		}
	}
}
