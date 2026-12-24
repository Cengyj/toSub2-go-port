package jobs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func supersedeAutomaticAccount(t *testing.T, m *Manager, old *Job) error {
	t.Helper()
	_, err := m.Submit(Spec{ID: "new-owner", Email: " " + strings.ToUpper(old.Email) + " ",
		ImportOnly: true, Input: map[string]any{"authorizationMethod": AuthorizationMethodChatGPT}})
	if err != nil {
		t.Error("concurrent import failed", err)
	}
	return err
}

func TestAutomaticChildEmailTieUsesSameOwnerAsDirectory(t *testing.T) {
	for _, other := range []string{"a-before", "z-after"} {
		t.Run(other, func(t *testing.T) {
			m, _, job, request := automaticChildFixture(t)
			accountQueryJob(t, m, other, strings.ToUpper(job.Email))
			m.mu.Lock()
			m.jobs[other].CreatedAt = job.CreatedAt
			m.mu.Unlock()
			want := job.ID
			if other == "z-after" {
				want = other
			}
			if list := m.PublicAccounts(); len(list) != 1 || list[0].Job.ID != want {
				t.Fatal("unexpected directory selection")
			}
			state, err := m.QueueAutomaticChild(t.Context(), request)
			if want == job.ID {
				if err != nil || !state.Admitted {
					t.Fatal("older history vetoed the live owner", err)
				}
			} else if !errors.Is(err, ErrAutomaticChildChanged) || state.Admitted {
				t.Fatal("stale tie winner entered the queue", err)
			}
		})
	}
}

func TestAutoRepairLegacyRechecksCurrentEmail(t *testing.T) {
	for _, target := range []string{UploadTargetCPA, UploadTargetSub2API} {
		for _, step := range []string{"admission", "dispatch"} {
			t.Run(target+"/"+step, func(t *testing.T) {
				m, old, values := cpaAutoRepairFixture(t)
				m.SetAutoRepairPolicy(AutoRepairPolicy{Enabled: true, Backend: "sub2-backend"})
				queue := func() (*Job, error) {
					if target == UploadTargetCPA {
						return m.QueueCPAAutoRepair(old.ID, "cpa-backend", values)
					}
					return m.QueueAutoRepair(old.ID, []int{11}, "sub2-backend")
				}
				if step == "admission" {
					supersedeAutomaticAccount(t, m, old)
					if _, err := queue(); !errors.Is(err, ErrAutoRepairSuperseded) || m.ActivitySnapshot().Queued != 0 {
						t.Fatal("legacy caller queued a superseded account", err)
					}
					// A historical read by explicit ID remains permitted.
					lease := accountQueryLease(t, m, t.Context(), old.ID)
					if !lease.Valid() || !lease.Job().ResultSaved {
						t.Fatal("automatic refusal invalidated historical account data")
					}
					return
				}
				if _, err := queue(); err != nil {
					t.Fatal(err)
				}
				m.SetAutoRepairGuard(func(context.Context, string) (func(), error) {
					return func() {}, supersedeAutomaticAccount(t, m, old)
				})
				var calls atomic.Int32
				m.SetRunner(func(context.Context, *Job, func(JobEvent)) error { calls.Add(1); return nil })
				m.Start()
				current := waitAutoRepairOutcome(t, m, old.ID, "skipped")
				if calls.Load() != 0 || !current.ResultSaved || current.AutoRepairSkippedReason == "" {
					t.Fatal("superseded queued repair ran or erased the original result", calls.Load())
				}
			})
		}
	}
}

func TestAutoRepairUploadRechecksCurrentEmailAndRetainsReceipt(t *testing.T) {
	for _, target := range []string{UploadTargetCPA, UploadTargetSub2API} {
		for _, step := range []string{"before-start", "before-send", "after-send"} {
			t.Run(target+"/"+step, func(t *testing.T) {
				var m *Manager
				var job *Job
				var request AutomaticChildRequest
				if target == UploadTargetCPA {
					m, _, job, request = automaticChildFixture(t)
					useCPARepairRequest(m, &request)
				} else {
					m, job, request = sub2RepairChildFixture(t)
				}
				var sent atomic.Int32
				m.SetRunner(func(ctx context.Context, worker *Job, _ func(JobEvent)) error {
					m.UpdateResult(worker.ID, true, "saved synthetic result")
					if step == "before-start" {
						supersedeAutomaticAccount(t, m, worker)
					}
					err := m.StartReloginUpload(ctx, worker.ID)
					if step == "before-start" && !errors.Is(err, ErrAutoRepairUploadPaused) {
						t.Error("stale owner passed upload admission", err)
					}
					if step == "before-send" {
						supersedeAutomaticAccount(t, m, worker)
					}
					if err == nil {
						if target == UploadTargetCPA {
							err = m.CheckCPAAutoRepairUpload(worker.ID, "plus", "workspace")
						} else {
							err = m.CheckSub2AutoRepairUpload(worker, "plus", "plus")
						}
					}
					if err == nil {
						sent.Add(1) // synthetic delivery only
					}
					if step == "after-send" {
						supersedeAutomaticAccount(t, m, worker)
					}
					return m.FinishReloginUpload(worker.ID, err, false)
				})
				if _, err := m.QueueAutomaticChild(t.Context(), request); err != nil {
					t.Fatal(err)
				}
				m.Start()
				state := waitAutomaticChild(t, m, request.Ref, func(s AutomaticChildState) bool { return s.ExecutionDone && s.PersistenceConfirmed })
				old, _ := m.Get(job.ID)
				current, _ := m.Get("new-owner")
				if !state.AuthorizationSaved || current == nil || current.Status != StatusImported || current.ResultSaved {
					t.Fatal("original result was lost or assigned to the replacement")
				}
				if step == "after-send" {
					if sent.Load() != 1 || state.UploadStatus != "succeeded" || old.AutoRepairSyncPaused {
						t.Fatal("later import discarded a completed delivery receipt")
					}
				} else if sent.Load() != 0 || state.UploadStatus != "skipped" || !old.AutoRepairSyncPaused {
					t.Fatal("stale owner passed the final delivery check", sent.Load(), state.UploadStatus)
				}
			})
		}
	}
}
