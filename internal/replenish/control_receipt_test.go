package replenish

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestResumeRunNeverCreatesOrRebindsAnOperation(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 2)
	suspendMixedAccounts(t, f)
	original := f.execute(t, "existing-wait")
	svc := f.x.svc
	path := svc.runPath(original.Target, original.OperationID)
	svc.deps.AccountSource.Inspect = func(context.Context, AccountSourceRequest, AccountPreparation) (AccountPreparation, error) {
		t.Fatal("resumption entered another operation's preparation")
		return AccountPreparation{}, ErrStorage
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ResumeRun(t.Context(), original); !errors.Is(err, ErrStorage) {
		t.Fatal("missing journal was not rejected", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recovery created another journal", err)
	}
	for _, replace := range []func(*Run){
		func(r *Run) { r.PolicyRevision++ },
		func(r *Run) { r.ConfigRevision += "-other" },
		func(r *Run) { r.Scheduled = !r.Scheduled },
		func(r *Run) { r.At = r.At.Add(time.Minute) },
		func(r *Run) { r.AutomaticTargetRevision++ },
		func(r *Run) { r.Action = "automatic" },
		func(r *Run) {
			a := &r.AccountAttempts[0]
			a.ChildID, a.Delivery.OperationID = "another-child", "another-child"
		},
	} {
		changed := original
		changed.AccountAttempts = []AccountAttempt{original.AccountAttempts[0]}
		replace(&changed)
		if err := commit(t.Context(), path, changed); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.ResumeRun(t.Context(), original); !errors.Is(err, ErrRevision) {
			t.Fatal("replaced operation accepted", err)
		}
	}
}

func TestRunReceiptNeverClaimsAChildsParent(t *testing.T) {
	f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 1, 0, 1, 1, 2)
	suspendMixedAccounts(t, f)
	original := f.execute(t, "existing-parent")
	svc := f.x.svc
	child := original.WaitingChildID()
	owner, err := svc.RunReceipt(t.Context(), original.Target, original.OperationID)
	if err != nil || child == "" || owner.WaitingChildID() != child {
		t.Fatal("missing original parent", err)
	}
	search, count, err := svc.RunsContext(t.Context(), original.Target, child, 1, 1)
	if err != nil || count != 1 || search[0].OperationID != original.OperationID {
		t.Fatal("lost historical child lookup", err)
	}
	if r, err := svc.RunReceipt(t.Context(), original.Target, child); err != nil || r.OperationID != "" {
		t.Fatal("child lookup substituted its owner for a missing operation", err)
	}
}
