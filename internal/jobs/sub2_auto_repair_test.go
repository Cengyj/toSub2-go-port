package jobs

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func sub2RepairChildFixture(t *testing.T) (*Manager, *Job, AutomaticChildRequest) {
	t.Helper()
	m, _, job, req := automaticChildFixture(t)
	req.Ref.Target, req.Ref.Purpose = UploadTargetSub2API, AutomaticPurposeRepair401
	req.DeferUpload, req.Backend = false, "synthetic-backend"
	req.RemoteAccountIDs, req.RemotePlanTypes = []int{41}, []string{"plus"}
	req.Values = map[string]any{
		"uploadAfterRelogin": true, "uploadTarget": UploadTargetSub2API,
		"sub2apiConfig": map[string]any{"baseUrl": "https://synthetic.invalid", "adminApiKey": "synthetic-repair-private", "groupIds": []int{7}},
		"sub2RepairID":  41, "sub2RepairIdentity": strings.Repeat("a", 64), "sub2RepairRevision": strings.Repeat("b", 64),
	}
	m.SetAutoRepairPolicy(AutoRepairPolicy{Enabled: true, Backend: req.Backend})
	return m, job, req
}

func TestSub2RepairChildFreezesPrivateTarget(t *testing.T) {
	m, job, req := sub2RepairChildFixture(t)
	if _, err := m.QueueOperation(job.ID, "relogin", req.Values); err == nil {
		t.Fatal("manual operation supplied automatic repair fields")
	}
	for _, change := range []func(*AutomaticChildRequest){
		func(r *AutomaticChildRequest) { r.RemoteAccountIDs = []int{41, 42} },
		func(r *AutomaticChildRequest) { r.Values["sub2RepairID"] = 42 },
		func(r *AutomaticChildRequest) { r.Values["sub2RepairRevision"] = "invalid" },
		func(r *AutomaticChildRequest) { delete(r.Values, "sub2RepairIdentity") },
		func(r *AutomaticChildRequest) { r.Values["uploadAfterRelogin"] = false },
		func(r *AutomaticChildRequest) { r.Values["uploadTarget"] = UploadTargetCPA },
	} {
		bad := req
		bad.Values = cloneMap(req.Values)
		change(&bad)
		if _, err := m.QueueAutomaticChild(t.Context(), bad); !errors.Is(err, ErrAutomaticChildNotAdmitted) {
			t.Fatal("invalid repair created a child intent", err)
		}
	}
	if _, err := m.QueueAutomaticChild(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if err := m.FinishReloginUpload(job.ID, errors.New("synthetic premature finish"), false); !errors.Is(err, ErrAutoRepairSuperseded) {
		t.Fatal("an unstarted worker acknowledged a repair", err)
	}
	req.Values["sub2apiConfig"].(map[string]any)["groupIds"].([]int)[0] = 99
	req.Values["sub2RepairID"] = 99
	req.RemoteAccountIDs[0] = 99
	for _, key := range []string{"sub2RepairID", "SUB2_REPAIR_IDENTITY", "sub2-repair-revision"} {
		if applyJobTestInput(m, job.ID, map[string]any{key: "replaced"}) {
			t.Fatal("authentication input rewrote the repair binding", key)
		}
		if _, err := m.Update(job.ID, map[string]any{key: "replaced"}); err == nil {
			t.Fatal("account edit rewrote the repair binding", key)
		}
	}
	j, _ := m.Get(job.ID)
	if !slices.Equal(j.AutoRepairPendingAccountIDs, []int{41}) || j.Input["sub2RepairID"] != 41 ||
		j.Input["sub2apiConfig"].(map[string]any)["groupIds"].([]int)[0] != 7 {
		t.Fatal("mutable caller data redirected the repair")
	}
	for _, path := range []string{m.store.Path("job-meta.json"), m.automaticChildPath(req.Ref.ChildID)} {
		data, err := os.ReadFile(path)
		if err != nil || strings.Contains(string(data), "synthetic-repair-private") || strings.Contains(string(data), "sub2Repair") {
			t.Fatal("private repair binding leaked to durable metadata", err)
		}
	}
}

func TestSub2RepairChildCancellationBeforeLogin(t *testing.T) {
	m, job, req := sub2RepairChildFixture(t)
	if _, err := m.QueueAutomaticChild(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	guard := make(chan struct{})
	m.SetAutomaticChildGuard(func(ctx context.Context, _ AutomationRef) (func(), error) {
		close(guard)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	m.SetRunner(func(context.Context, *Job, func(JobEvent)) error {
		t.Error("canceled admission reached the login runner")
		return nil
	})
	m.Start()
	receiveAutomaticSignal(t, guard)
	if !m.Cancel(job.ID) {
		t.Fatal("admission cancellation was lost")
	}
	state := waitAutomaticChild(t, m, req.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
	current, _ := m.Get(job.ID)
	if !state.ConfirmedTerminal() || state.Status != "canceled" || state.UploadStatus != "skipped" ||
		len(current.AutoRepairPendingAccountIDs) != 0 || current.Input["sub2apiConfig"] != nil {
		t.Fatal("unstarted upload remained pending", state.Status, state.Code, state.UploadStatus)
	}
}

func TestSub2RepairChildCompletion(t *testing.T) {
	for _, outcome := range []string{"success", "login-failed", "rejected", "unknown", "recovery", "canceled", "metadata"} {
		t.Run(outcome, func(t *testing.T) {
			m, job, req := sub2RepairChildFixture(t)
			m.SetRunner(func(ctx context.Context, j *Job, _ func(JobEvent)) error {
				failure := errors.New("synthetic failure")
				if outcome == "login-failed" {
					return errors.Join(failure, m.FinishReloginUpload(j.ID, failure, false))
				}
				m.UpdateResult(j.ID, true, "synthetic authorization")
				if err := m.StartReloginUpload(ctx, j.ID); err != nil {
					return err
				}
				switch outcome {
				case "unknown", "rejected":
					return m.FinishReloginUpload(j.ID, failure, outcome == "unknown")
				case "canceled":
					m.Cancel(j.ID)
					return m.FinishReloginUpload(j.ID, ctx.Err(), true)
				case "recovery":
					return m.FinishReloginUpload(j.ID, unconfirmedRecoveryFixture{}, true)
				case "metadata":
					m.mu.Lock()
					m.metadataWriter = func(context.Context, string, any) error { return store.ErrDurabilityUncertain }
					m.mu.Unlock()
					err := m.FinishReloginUpload(j.ID, nil, false)
					m.mu.Lock()
					m.metadataWriter = nil
					m.mu.Unlock()
					return err
				}
				return m.FinishReloginUpload(j.ID, nil, false)
			})
			if _, err := m.QueueAutomaticChild(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			m.Start()
			state := waitAutomaticChild(t, m, req.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
			j, _ := m.Get(job.ID)
			done := outcome == "success" || outcome == "login-failed"
			if state.ConfirmedTerminal() != done || state.NeedsReview == done || j.AutoRepairSyncPaused == done ||
				state.AuthorizationSaved != (outcome != "login-failed") || (j.AutoRepairLastSuccessAt != nil) != (outcome == "success") {
				t.Fatal("wrong repair disposition", state.Status, state.Code, state.UploadStatus, state.Settled)
			}
			if done && (len(j.AutoRepairPendingAccountIDs) != 0 || j.AutoRepairBackend != "") ||
				!done && (!slices.Equal(j.AutoRepairPendingAccountIDs, []int{41}) || j.AutoRepairBackend != req.Backend) {
				t.Fatal("wrong pending target after child exit")
			}
			if j.Input["sub2apiConfig"] != nil || j.Input["sub2RepairID"] != nil || j.Input["sub2RepairIdentity"] != nil || j.Input["sub2RepairRevision"] != nil {
				t.Fatal("private repair inputs outlived the child")
			}
			if got, err := m.QueueAutomaticChild(t.Context(), req); err != nil || got != state {
				t.Fatal("same-ID receipt lookup repeated or changed a repair", err)
			}
			if outcome == "canceled" {
				checkCanceledSub2ManualReceipt(t, m, j, state)
			}
		})
	}
}

func checkCanceledSub2ManualReceipt(t *testing.T, m *Manager, j *Job, receipt AutomaticChildState) {
	t.Helper()
	if _, err := m.BeginAutoRepairTransfer(j); !errors.Is(err, ErrAutoRepairSuperseded) ||
		!errors.Is(m.CheckAutoRepair(j), ErrAutoRepairSuperseded) {
		t.Fatal("cancellation authorized a new transfer")
	}
	if _, err := m.CommitAutoRepair(j, []int{41}, "partial", false); !errors.Is(err, ErrAutoRepairSuperseded) {
		t.Fatal("partial result changed canceled repair", err)
	}
	for _, change := range []func(*Job){
		func(old *Job) { old.Automation = AutomationRef{} },
		func(old *Job) { old.Automation.ChildID = "previous" },
		func(old *Job) { old.Automation.Target = UploadTargetCPA },
		func(old *Job) { old.OAuthResultID = "older" },
		func(old *Job) { old.ReloginAuthorizationSaved = false },
		func(old *Job) { old.AutomationResultSaved = false },
		func(old *Job) { old.ResultSaved = false },
		func(old *Job) { old.AutoRepairPendingAccountIDs[0]++ },
		func(old *Job) { old.AutoRepairBackend = "other" },
	} {
		old := cloneJob(j)
		change(old)
		if _, err := m.CommitAutoRepair(old, nil, "", true); !errors.Is(err, ErrAutoRepairSuperseded) {
			t.Fatal("unrelated receipt settled a canceled repair", err)
		}
	}
	done, err := m.CommitAutoRepair(j, nil, "", true)
	if err != nil || done.Status != StatusCanceled || done.AutoRepairSyncPaused || len(done.AutoRepairPendingAccountIDs) != 0 ||
		done.AutoRepairBackend != "" || done.AutoRepairLastSuccessAt == nil {
		t.Fatal("confirmed manual receipt could not clear the canceled repair", err)
	}
	if state, err := m.AutomaticChild(t.Context(), j.Automation); err != nil || state != receipt {
		t.Fatal("manual confirmation rewrote the original child outcome", err)
	}
}

func TestSub2RepairChildRechecksWorkerAuthority(t *testing.T) {
	for _, change := range []string{"none", "disabled", "backend", "queued-plan", "grant-plan", "remote-plan", "identity", "canceled", "checkpoint", "explicit-pause"} {
		t.Run(change, func(t *testing.T) {
			m, job, req := sub2RepairChildFixture(t)
			m.SetCPAAutoRepairPolicy(AutoRepairPolicy{})
			observed := make(chan error, 1)
			m.SetRunner(func(ctx context.Context, j *Job, _ func(JobEvent)) error {
				m.UpdateResult(j.ID, true, "synthetic authorization")
				if change == "checkpoint" {
					m.mu.Lock()
					m.metadataWriter = func(context.Context, string, any) error { return store.ErrDurabilityUncertain }
					m.mu.Unlock()
				}
				start := m.StartReloginUpload(ctx, j.ID)
				if change == "checkpoint" {
					m.mu.Lock()
					m.metadataWriter = nil
					m.mu.Unlock()
				}
				if (start != nil) != (change == "checkpoint") {
					t.Error("unexpected upload-start receipt", start)
				}
				if change != "checkpoint" {
					if err := m.CheckSub2AutoRepairUpload(j, "free", ""); err != nil {
						t.Error("missing remote plan blocked otherwise valid preparation", err)
					}
				}
				if change == "none" {
					for _, alter := range []func(*Job){
						func(old *Job) { old.Automation.ChildID = "old-child" },
						func(old *Job) { old.LastOperationAt = old.LastOperationAt.Add(-1) },
						func(old *Job) { old.Email = "other@example.invalid" },
						func(old *Job) { old.OAuthResultID = "old-grant" },
						func(old *Job) { old.AutoRepairBackend = "old-backend" },
						func(old *Job) { old.Input["sub2RepairRevision"] = strings.Repeat("d", 64) },
					} {
						old := cloneJob(j)
						alter(old)
						if !errors.Is(m.CheckSub2AutoRepairUpload(old, "", ""), ErrAutoRepairSuperseded) ||
							!errors.Is(m.PauseSub2AutoRepairUpload(old, "过期回执"), ErrAutoRepairSuperseded) {
							t.Error("stale worker could use or interrupt a newer operation")
						}
					}
				}
				policy := AutoRepairPolicy{Enabled: true, Backend: req.Backend}
				switch change {
				case "disabled":
					policy.Enabled = false
				case "backend":
					policy.Backend = "replacement"
				case "queued-plan":
					policy.ExcludedPlanTypes = []string{"plus"}
				case "grant-plan":
					policy.ExcludedPlanTypes = []string{"free"}
				case "remote-plan":
					policy.ExcludedPlanTypes = []string{"pro"}
				case "identity":
					m.mu.Lock()
					m.jobs[j.ID].Input["sub2RepairID"] = 99
					m.mu.Unlock()
					if !errors.Is(m.PauseSub2AutoRepairUpload(j, "过期回执"), ErrAutoRepairSuperseded) {
						t.Error("stale target paused the changed operation")
					}
				case "canceled":
					m.Cancel(j.ID)
				case "explicit-pause":
					if err := m.PauseSub2AutoRepairUpload(j, "原账号状态已变化"); !errors.Is(err, ErrAutoRepairUploadPaused) {
						t.Error("failed to pause repair", err)
					}
				}
				m.SetAutoRepairPolicy(policy)
				err := m.CheckSub2AutoRepairUpload(j, "free", "pro")
				observed <- err
				return m.FinishReloginUpload(j.ID, err, false)
			})
			if _, err := m.QueueAutomaticChild(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			queued, _ := m.Get(job.ID)
			if err := m.CheckSub2AutoRepairUpload(queued, "free", "pro"); err == nil {
				t.Fatal("queued worker authorized a mutation")
			}
			m.Start()
			state := waitAutomaticChild(t, m, req.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
			select {
			case err := <-observed:
				if (err == nil) != (change == "none") || state.ConfirmedTerminal() != (change == "none") {
					t.Fatal("worker did not enforce its current authority", state.Code, err)
				}
			default:
				t.Fatal("worker did not run")
			}
			if err := m.CheckSub2AutoRepairUpload(queued, "", ""); err == nil {
				t.Fatal("completed worker authorized another mutation")
			}
		})
	}
}

func TestSub2RepairChildRestartPreservesReceipt(t *testing.T) {
	for _, step := range []string{"authorized", "uploading", "completed"} {
		t.Run(step, func(t *testing.T) {
			m, job, req := sub2RepairChildFixture(t)
			if step == "completed" {
				setAutoRepairFixturePlan(t, m, job, "plus")
			}
			entered, done := make(chan struct{}), make(chan struct{})
			m.SetRunner(func(ctx context.Context, j *Job, _ func(JobEvent)) error {
				m.UpdateResult(j.ID, true, "synthetic authorization")
				if step != "authorized" {
					if err := m.StartReloginUpload(ctx, j.ID); err != nil {
						return err
					}
				}
				if step == "completed" {
					if err := m.FinishReloginUpload(j.ID, nil, false); err != nil {
						return err
					}
				}
				close(entered)
				select {
				case <-ctx.Done():
				case <-done:
				}
				if step == "completed" {
					return nil
				}
				return m.FinishReloginUpload(j.ID, context.Canceled, true)
			})
			if _, err := m.QueueAutomaticChild(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			defer close(done)
			m.Start()
			receiveAutomaticSignal(t, entered)
			restored := NewManager(t.Context(), 1, m.store, nil)
			restored.SetCredentialStore(m.vault)
			defer restored.Shutdown(context.Background())
			if err := restored.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			state, err := restored.AutomaticChild(t.Context(), req.Ref)
			j, ok := restored.Get(job.ID)
			if step == "completed" {
				if err != nil || !ok || j.AutoRepairSyncPaused || len(j.AutoRepairPendingAccountIDs) != 0 || j.AutoRepairLastSuccessAt == nil ||
					!state.ConfirmedTerminal() || state.Status != "succeeded" || state.UploadStatus != "succeeded" || restored.ActivitySnapshot().Queued != 0 {
					t.Fatal("restart replaced a committed upload receipt", state.Status, state.Code, err)
				}
				return
			}
			if err != nil || !ok || !j.AutoRepairSyncPaused || !slices.Equal(j.AutoRepairPendingAccountIDs, []int{41}) ||
				j.AutoRepairBackend != req.Backend || !state.NeedsReview || state.Settled || restored.ActivitySnapshot().Queued != 0 {
				t.Fatal("restart lost the saved target or authorized replay", state.Status, state.Code, err)
			}
		})
	}
}

func TestSub2RepairRejectionWithUnconfirmedCommitBlocksCleanup(t *testing.T) {
	m, job, req := sub2RepairChildFixture(t)
	m.SetRunner(func(ctx context.Context, j *Job, _ func(JobEvent)) error {
		rejection := &protocol.HTTPError{StatusCode: 403, Code: "account_disabled", LoginRejected: true}
		m.UpdateAutoRepair(j.ID, j.AutoRepairPendingAccountIDs, j.AutoRepairBackend, rejection.Code, true)
		m.mu.Lock()
		m.metadataWriter = func(context.Context, string, any) error { return store.ErrDurabilityUncertain }
		m.mu.Unlock()
		err := m.FinishReloginUpload(j.ID, rejection, false)
		m.mu.Lock()
		m.metadataWriter = nil
		m.mu.Unlock()
		return errors.Join(rejection, err)
	})
	if _, err := m.QueueAutomaticChild(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	m.Start()
	state := waitAutomaticChild(t, m, req.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
	current, _ := m.Get(job.ID)
	if state.ConfirmedTerminal() || !state.NeedsReview || state.RejectedRepairRevision != "" || !current.AutoRepairSyncPaused {
		t.Fatal("lost persistence uncertainty after pending IDs were cleared", state.Status, state.Code)
	}
}
