package jobs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAutomaticRepairCooldownSurvivesSlowRunner(t *testing.T) {
	for _, target := range []string{UploadTargetSub2API, UploadTargetCPA} {
		for _, success := range []bool{false, true} {
			name := "failed"
			if success {
				name = "success"
			}
			t.Run(target+"/"+name, func(t *testing.T) {
				var m *Manager
				var job *Job
				var req AutomaticChildRequest
				if target == UploadTargetSub2API {
					m, job, req = sub2RepairChildFixture(t)
				} else {
					m, _, job, req = automaticChildFixture(t)
					useCPARepairRequest(m, &req)
				}
				m.SetRunner(func(ctx context.Context, j *Job, _ func(JobEvent)) error {
					if !success {
						failure := errors.New("synthetic login failure")
						return errors.Join(failure, m.FinishReloginUpload(j.ID, failure, false))
					}
					m.UpdateResult(j.ID, true, "synthetic")
					if err := m.StartReloginUpload(ctx, j.ID); err != nil {
						return err
					}
					return m.FinishReloginUpload(j.ID, nil, false)
				})
				admitted, err := m.QueueAutomaticChild(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				// Simulate an admission older than the configured cooldown.
				old := admitted.OperationAt.Add(-20 * time.Minute)
				m.mu.Lock()
				m.jobs[job.ID].AutoRepairLastAttemptAt = &old
				m.mu.Unlock()
				m.Start()
				result := waitAutomaticChild(t, m, req.Ref, func(s AutomaticChildState) bool { return s.ConfirmedTerminal() })
				if !result.OperationAt.Equal(admitted.OperationAt) || result.AuthorizationSaved != success {
					t.Fatal("admission changed or wrong outcome")
				}
				got, _ := m.Get(job.ID)
				if got.AutoRepairLastAttemptAt == nil || !got.AutoRepairLastAttemptAt.Equal(result.FinishedAt) {
					t.Fatal("queue time consumed the cooldown")
				}
				restored := NewManager(t.Context(), 1, m.store, nil)
				if err := restored.Restore(t.Context()); err != nil {
					t.Fatal(err)
				}
				current, ok := restored.Get(job.ID)
				if !ok || current.AutoRepairLastAttemptAt == nil || !current.AutoRepairLastAttemptAt.Equal(result.FinishedAt) {
					t.Fatal("restart lost the cooldown")
				}
			})
		}
	}
}
