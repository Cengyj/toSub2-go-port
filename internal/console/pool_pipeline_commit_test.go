package console

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

func TestPoolPipelineCancellationKeepsLastConfirmedCheckpoint(t *testing.T) {
	for _, stage := range []string{"before-read", "during-read", "before-rename", "after-rename", "during-reconciliation"} {
		t.Run(stage, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			before := f.p.Status()
			state := f.child(t)
			state.Status = "running"
			f.states[state.Ref.ChildID] = state
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch stage {
			case "before-read":
				cancel()
			case "during-read":
				f.p.deps.Configuration = func(context.Context) (poolPipelineConfiguration, error) { cancel(); return f.cfg, ctx.Err() }
			case "before-rename", "after-rename":
				persist := f.p.persist
				f.p.persist = func(ctx context.Context, path string, data []byte) error {
					if stage == "before-rename" {
						cancel()
						return ctx.Err()
					}
					err := persist(ctx, path, data)
					cancel()
					return err
				}
			case "during-reconciliation":
				f.p.deps.ConfirmChild = func(context.Context, jobs.AutomationRef) (jobs.AutomaticChildState, error) {
					cancel()
					return state, ctx.Err()
				}
			}
			if err := f.p.Tick(ctx); !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation became a corrupt journal", err)
			}
			got := f.p.Status()
			doc, err := f.p.readDocument(t.Context())
			if err != nil || !got.Available || got.Revision != doc.Revision || got.CycleID != before.CycleID || got.NeedsReview || !got.SaveBlocked || got.Reason != "" {
				t.Fatal("cancellation published an uncommitted candidate or lost the live parent", got.State, got.Reason, err)
			}
			if (got.Revision > before.Revision) != (stage == "after-rename") {
				t.Fatal("wrong durable version", got.Revision, before.Revision)
			}
		})
	}
}

func TestPoolPipelineScheduleHandoffRequiresCommittedParent(t *testing.T) {
	for _, step := range []string{"before-write", "canceled", "first-canceled", "after-rename", "resolve-after-rename"} {
		t.Run(step, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			p := f.p
			if step != "first-canceled" {
				schedule := p.deps.Schedule
				p.deps.Schedule = func(context.Context, string) (poolPipelineMaintenance, error) {
					return poolPipelineMaintenance{}, errors.New("schedule read failed")
				}
				if err := p.Tick(t.Context()); !errors.Is(err, errPoolRecovery) {
					t.Fatal(err)
				}
				p.deps.Schedule = schedule
			}
			f.legacy = poolPipelineMaintenance{OperationID: "legacy-unknown", Found: true, NeedsReview: true, FinishedAt: f.clock,
				PolicyRevision: 1, ConfigRevision: f.cfg.ConfigRevision}
			f.runs[f.legacy.OperationID] = f.legacy
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			write := p.persist
			p.persist = func(ctx context.Context, path string, body []byte) error {
				switch step {
				case "canceled", "first-canceled":
					cancel()
					return ctx.Err()
				case "after-rename", "resolve-after-rename":
					if err := write(ctx, path, body); err != nil {
						return err
					}
					return privatefile.ErrDurabilityUncertain
				}
				return errors.New("before adoption")
			}
			if err := p.Tick(ctx); err == nil || !errors.Is(p.SaveBarrier(t.Context()), errPoolPipelineBusy) || !p.Status().SaveBlocked || len(f.order) != 0 {
				t.Fatal("schedule lost its barrier before adoption was confirmed", err, p.Status().Reason)
			}
			p.persist = write
			if step == "resolve-after-rename" {
				d, err := p.readDocument(t.Context())
				if err != nil || d.Current == nil {
					t.Fatal("expected an identifiable original parent", err)
				}
				receipt, err := p.resolve(t.Context(), d.Current.ID, d.Revision)
				if err != nil || receipt.SaveBlocked || receipt.Reason != "waiting_explicitly_ended" || p.SaveBarrier(t.Context()) != nil || len(f.order) != 0 {
					t.Fatal("confirmed original parent did not release its own wait", err, receipt.Reason, f.order)
				}
				return
			}
			if err := p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			st := p.Status()
			if st.MaintenanceOperationID != f.legacy.OperationID || st.Reason != "outcome_unconfirmed" || !st.SaveBlocked || !st.NeedsReview ||
				len(f.order) != 1 || f.order[0] != "recover" {
				t.Fatal("verified adoption did not transfer to the original parent", st.MaintenanceOperationID == f.legacy.OperationID, st.Reason, st.SaveBlocked, st.NeedsReview, f.order)
			}
			if err := p.Resolve(t.Context(), st.CycleID, st.Revision); err != nil || p.SaveBarrier(t.Context()) != nil {
				t.Fatal("adopted wait could not be released", err)
			}
		})
	}
}

func TestPoolPipelineUnconfirmedRenameRequiresDirectoryProof(t *testing.T) {
	f := newPipelineFixture(t, true)
	write := f.p.persist
	f.p.persist = func(ctx context.Context, path string, data []byte) error {
		if err := write(ctx, path, data); err != nil {
			return err
		}
		return privatefile.ErrDurabilityUncertain
	}
	if err := f.p.Tick(t.Context()); !errors.Is(err, privatefile.ErrDurabilityUncertain) || f.p.Status().Available || len(f.order) != 0 {
		t.Fatal("visible candidate authorized work", err)
	}
	f.p.persist = write
	calls := 0
	f.p.syncJournal = func(path string) error {
		if path != f.p.root {
			t.Fatal("wrong journal directory")
		}
		calls++
		if calls == 1 {
			return os.ErrPermission
		}
		return privatefile.SyncDirectory(path)
	}
	if err := f.p.Tick(t.Context()); !errors.Is(err, errPoolPipelineStorage) || len(f.order) != 0 || calls != 1 {
		t.Fatal("visible rename used before durability proof", calls, err)
	}
	for range 3 {
		if err := f.p.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 || len(f.order) != 2 || !f.p.Status().Available {
		t.Fatal("proof was not reused, or work repeated", calls, f.order)
	}
	data, err := os.ReadFile(filepath.Join(f.p.root, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), filepath.Join(f.p.root, "state.json"), data); err != nil {
		t.Fatal(err)
	}
	if err := f.p.SaveBarrier(t.Context()); !errors.Is(err, errPoolPipelineBusy) || calls != 3 {
		t.Fatal("replaced journal reused the old proof", calls, err)
	}
	path := filepath.Join(f.p.root, "state.json")
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	old, current := privatefile.VersionOf(before), privatefile.VersionOf(after)
	if old.Inode != 0 && current.Inode != 0 && !old.Matches(current) {
		if err := f.p.SaveBarrier(t.Context()); !errors.Is(err, errPoolPipelineBusy) || calls != 4 {
			t.Fatal("an in-place change with restored mtime reused a stale proof", calls, err)
		}
	}
}

func TestPoolPipelineRejectsContradictoryIntentAndTerminal(t *testing.T) {
	for _, tc := range []string{"lost-id", "waiting-with-finish", "started-with-finish", "waiting-as-settled", "pending-upload", "no-child-clock", "planned-after-unknown"} {
		t.Run(tc, func(t *testing.T) {
			f := newPipelineFixture(t, false)
			c := f.p.newCycle(f.cfg)
			m := poolPipelineMaintenance{PolicyRevision: f.cfg.Policy.Revision, ConfigRevision: f.cfg.ConfigRevision}
			switch tc {
			case "lost-id":
				c.Maintenance = m
			case "waiting-with-finish", "started-with-finish":
				m.Code = "waiting_account"
				if tc == "started-with-finish" {
					m.Code = "started"
				}
				m.OperationID, m.Found, m.Settled, m.FinishedAt = "original-maintenance", true, true, f.clock
				c.Maintenance, c.Phase = m, "maintenance_wait"
			default:
				c.Configuration.ReloginFirst, c.Phase = true, "repair_wait"
				child := historyPoolChild(*c, "original-child", "admitted")
				child.State = jobs.AutomaticChildState{Ref: child.Ref, JobID: child.Candidate.JobID, Admitted: true, Settled: true, ExecutionDone: true, PersistenceConfirmed: true, Status: "failed", FinishedAt: f.clock}
				switch tc {
				case "waiting-as-settled":
					child.State.Status = "waiting_input"
				case "pending-upload":
					child.State.UploadStatus = "unknown"
				case "no-child-clock":
					child.State.FinishedAt = time.Time{}
				case "planned-after-unknown":
					child.State = jobs.AutomaticChildState{}
					child.Admission, child.Code = "planned", "child_unconfirmed"
				}
				c.Children = []poolPipelineChild{child}
			}
			d := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: c}
			data, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if err := privatefile.Write(t.Context(), filepath.Join(f.p.root, "state.json"), data); err != nil {
				t.Fatal(err)
			}
			if err := f.p.Tick(t.Context()); !errors.Is(err, errPoolPipelineStorage) || len(f.order) != 0 || f.p.Status().Available {
				t.Fatal("inconsistent receipt was used", err, f.order)
			}
		})
	}
}

func TestPoolPipelineReleasedLegacyWaitKeepsDueWithoutClaimingSuccess(t *testing.T) {
	f := newPipelineFixture(t, true)
	r := replenish.Run{OperationID: "legacy-release", Code: "account_wait_ended_review", Action: "auto-maintain", FinishedAt: f.clock, NextInspectionAt: f.clock.Add(time.Hour), AccountAttempts: []replenish.AccountAttempt{{TransferPending: true}}}
	f.legacy = poolMaintenanceProjection(r)
	if f.legacy.Settled {
		t.Fatal("local release became a successful upload")
	}
	if err := f.p.Tick(t.Context()); err != nil || len(f.order) != 0 || f.p.Status().SaveBlocked || !f.p.Status().NextInspectionAt.Equal(r.NextInspectionAt) {
		t.Fatal("old released wait was adopted again", err, f.order)
	}
	f.clock = r.NextInspectionAt
	if err := f.p.Tick(t.Context()); err != nil || len(f.order) != 2 || f.order[0] != "plan" {
		t.Fatal("original interval lost", err, f.order)
	}
}

func TestPoolPipelineBusyReconciliationPublishesOnlyCommittedChildren(t *testing.T) {
	f := newPipelineFixture(t, false)
	ctx := t.Context()
	if err := f.p.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	state := f.child(t)
	state.ExecutionDone, state.Settled, state.Status, state.FinishedAt = true, true, "failed", f.clock
	f.states[state.Ref.ChildID] = state
	f.p.deps.ResumeMaintenance = func(context.Context, poolPipelineConfiguration, poolPipelineMaintenance) (poolPipelineMaintenance, error) {
		return poolPipelineMaintenance{}, replenish.ErrBusy
	}
	if err := f.p.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	actual := f.p.Status()
	doc, err := f.p.readDocument(ctx)
	if err != nil {
		t.Fatal(err)
	}
	durable := pipelineStatus(doc, f.cfg.Target, nil)
	if actual.Children[0] != durable.Children[0] || actual.Revision != durable.Revision {
		t.Fatalf("busy maintenance published uncommitted child: card=%q journal=%q", actual.Children[0].State, durable.Children[0].State)
	}
}
