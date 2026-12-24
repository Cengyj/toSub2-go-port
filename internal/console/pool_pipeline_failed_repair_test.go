package console

import (
	"context"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
)

// A local recovery hold protects that account. It cannot convert a skipped
// upload into a send or a login timeout into permission to delete a 401.
func TestPoolPipelineFailedRepairRecovery(t *testing.T) {
	for _, name := range []string{"login-timeout", "login-canceled", "sync-failed", "sync-skipped", "upload-unknown", "recovery-unconfirmed", "upload-started", "grant-canceled", "missing-upload", "missing-time", "unconfirmed-storage", "worker-active", "unrelated-review", "changed-ref", "changed-grant"} {
		t.Run(name, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			f.cfg.Target = "sub2api"
			f.cfg.Policy.CleanupEnabled = true
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			s := f.child(t)
			s.Status, s.UploadStatus, s.Code = jobs.StatusFailed, "skipped", "recovery_pending"
			s.ExecutionDone, s.NeedsReview, s.FinishedAt = true, true, f.clock
			s.OperationAt, s.OAuthResultID = f.clock, "synthetic-attempt"
			proceed := false
			switch name {
			case "login-timeout":
				proceed = true
			case "login-canceled":
				s.Status = jobs.StatusCanceled
				proceed = true
			case "sync-failed", "sync-skipped":
				s.AuthorizationSaved, s.Status = true, "succeeded"
				if name == "sync-failed" {
					s.UploadStatus = "failed"
				}
				proceed = true
			case "upload-unknown":
				s.AuthorizationSaved, s.UploadStatus = true, "unknown"
			case "recovery-unconfirmed":
				s.AuthorizationSaved, s.UploadStatus = true, "recovery_unconfirmed"
			case "upload-started":
				s.UploadStatus = "running"
			case "grant-canceled":
				s.AuthorizationSaved, s.Status = true, jobs.StatusCanceled
			case "missing-upload":
				s.UploadStatus = ""
			case "missing-time":
				s.FinishedAt = time.Time{}
			case "unconfirmed-storage":
				s.PersistenceConfirmed = false
			case "worker-active":
				s.ExecutionDone = false
			case "unrelated-review":
				s.Code = "completion_not_confirmed"
			case "changed-ref":
				s.JobID = "another-job"
			case "changed-grant":
				s.AuthorizationSaved = true
			}
			f.states[s.Ref.ChildID] = s
			// Model an already blocked pre-upgrade parent on disk.
			d, err := f.p.readDocument(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			d.Current.Children[0].applyReceipt(s, nil)
			d.Current.NeedsReview = true
			if err := f.p.saveDocument(t.Context(), &d); err != nil {
				t.Fatal(err)
			}
			p, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close(context.Background())
			p.now = f.p.now
			if err := p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			status := p.Status()
			want := []string{"plan", "dispatch"}
			if proceed {
				want = append(want, "maintain")
			}
			if !reflect.DeepEqual(f.order, want) || status.SaveBlocked == proceed || status.NeedsReview == proceed {
				t.Fatal("wrong maintenance handoff", f.order, status.State, status.SaveBlocked)
			}
			if err := p.Tick(t.Context()); err != nil || !reflect.DeepEqual(f.order, want) {
				t.Fatal("replayed work", err, f.order)
			}
			if proceed {
				child := status.Children[0]
				if child.LoginFailed != (name == "login-timeout") || child.SyncFailed != s.AuthorizationSaved {
					t.Fatal("failed login and failed delivery conflated", child)
				}
				doc, err := p.readDocument(t.Context())
				if err != nil || doc.Last == nil || doc.Last.Children[0].State != s || !status.Children[0].Settled {
					t.Fatal("changed private account receipt or failed to finish parent", err)
				}
			}
		})
	}
}

func TestPoolPipelineFailedRepairReceiptCannotBeReplaced(t *testing.T) {
	f := newPipelineFixture(t, true)
	f.cfg.Target = "sub2api"
	if err := f.p.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	d, err := f.p.readDocument(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s := f.child(t)
	s.Status, s.UploadStatus, s.Code = jobs.StatusFailed, "skipped", "recovery_pending"
	s.ExecutionDone, s.NeedsReview, s.FinishedAt = true, true, f.clock
	s.OperationAt, s.OAuthResultID = f.clock, "synthetic-attempt"
	d.Current.Children[0].applyReceipt(s, nil)
	d.Current.RepairsDone, d.Current.Phase = true, "maintenance_intent"
	if err := f.p.saveDocument(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
	delete(f.states, s.Ref.ChildID)
	for _, step := range []string{"missing", "conflicting", "restored"} {
		if step == "conflicting" {
			other := s
			other.OAuthResultID = "different-attempt"
			f.states[s.Ref.ChildID] = other
		} else if step == "restored" {
			f.states[s.Ref.ChildID] = s
		}
		if err := f.p.Tick(t.Context()); err != nil {
			t.Fatal(step, err)
		}
		if step != "restored" {
			if len(f.order) != 2 || !f.p.Status().NeedsReview {
				t.Fatal("lost receipt allowed maintenance", step, f.order)
			}
		} else if len(f.order) != 3 || f.p.Status().SaveBlocked {
			t.Fatal("exact receipt did not resume", f.order)
		}
	}
}

// The same job ID can outlive an operation. Only the receipt for the
// admitted attempt may release the wait, even before its first terminal read.
func TestPoolPipelineFailedRepairMatchesAdmission(t *testing.T) {
	for _, field := range []string{"oauth", "operation", "missing"} {
		t.Run(field, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			f.cfg.Target = "sub2api"
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			s := f.child(t)
			s.OperationAt, s.OAuthResultID = f.clock, "original"
			f.states[s.Ref.ChildID] = s
			if err := f.p.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			s.Status, s.UploadStatus, s.Code = jobs.StatusFailed, "skipped", "recovery_pending"
			s.ExecutionDone, s.NeedsReview, s.FinishedAt = true, true, f.clock.Add(time.Second)
			other := s
			switch field {
			case "oauth":
				other.OAuthResultID = "changed"
			case "operation":
				other.OperationAt = other.OperationAt.Add(time.Nanosecond)
			case "missing":
				other.OperationAt, other.OAuthResultID = time.Time{}, ""
			}
			f.states[s.Ref.ChildID] = other
			if err := f.p.Tick(t.Context()); err != nil || !f.p.Status().NeedsReview || len(f.order) != 2 {
				t.Fatal("mismatched receipt accepted", err, f.order)
			}
			f.states[s.Ref.ChildID] = s
			if err := f.p.Tick(t.Context()); err != nil || f.p.Status().SaveBlocked || !reflect.DeepEqual(f.order, []string{"plan", "dispatch", "maintain"}) {
				t.Fatal("original receipt could not resume", err, f.order)
			}
		})
	}
}
