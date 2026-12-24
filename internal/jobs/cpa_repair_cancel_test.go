package jobs

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestCPARepairChildCancellationBoundary(t *testing.T) {
	for _, tc := range []struct {
		phase, upload    string
		started, unknown bool
	}{
		{"guard", "skipped", false, false},
		{"grant-saved", "skipped", true, false},
		{"upload-started", "unknown", true, true},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			m, _, job, req := automaticChildFixture(t)
			useCPARepairRequest(m, &req)
			if _, err := m.QueueAutomaticChild(t.Context(), req); err != nil {
				t.Fatal(err)
			}
			entered := make(chan struct{})
			if !tc.started {
				m.SetAutomaticChildGuard(func(ctx context.Context, _ AutomationRef) (func(), error) {
					close(entered)
					<-ctx.Done()
					return nil, ctx.Err()
				})
			}
			var calls atomic.Int32
			m.SetRunner(func(ctx context.Context, current *Job, _ func(JobEvent)) error {
				if calls.Add(1) != 1 || !tc.started {
					t.Error("unexpected login")
					return context.Canceled
				}
				m.UpdateResult(current.ID, true, "synthetic authorization")
				if tc.unknown {
					if err := m.StartReloginUpload(ctx, current.ID); err != nil {
						t.Error(err)
						return err
					}
				}
				close(entered)
				<-ctx.Done()
				if err := m.FinishReloginUpload(current.ID, ctx.Err(), tc.unknown); err != nil {
					t.Error(err)
				}
				return ctx.Err()
			})
			m.Start()
			receiveAutomaticSignal(t, entered)
			if !m.Cancel(job.ID) {
				t.Fatal("active CPA repair did not accept cancellation")
			}
			state := waitAutomaticChild(t, m, req.Ref, func(s AutomaticChildState) bool {
				return s.ExecutionDone && s.PersistenceConfirmed
			})
			current, _ := m.Get(job.ID)
			if state.Status != StatusCanceled || state.UploadStatus != tc.upload || state.ConfirmedTerminal() == tc.unknown ||
				state.NeedsReview != tc.unknown || state.AuthorizationSaved != tc.started ||
				current.AutoRepairSyncPaused != tc.started || current.Input["cpaConfig"] != nil || current.Input["cpaRepairAccountId"] != nil {
				t.Fatal("wrong CPA cancellation receipt", state.Status, state.UploadStatus, state.Code, state.Settled)
			}
			if got, err := m.QueueAutomaticChild(t.Context(), req); err != nil || got != state ||
				(calls.Load() == 1) != tc.started || !m.ActivitySnapshot().Drained {
				t.Fatal("original child was replayed or still owns execution", calls.Load(), err)
			}
		})
	}
}
