package replenish

import (
	"context"
	"slices"
	"testing"

	remote "tosub2-go-port/internal/inventoryremote"
)

// Lose a successful create reply after the loopback service recorded the
// request. Change only the subsequent read, never the durable local intent.
type lostCreateReply struct {
	remote.Adapter
	remote.AccountPreparer
	sent  bool
	after func(*remote.Observation)
}

func (a *lostCreateReply) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	if _, err := a.Adapter.Create(ctx, d); err != nil {
		return "", err
	}
	a.sent = true
	return "", remote.ErrOutcomeUnknown
}

func (a *lostCreateReply) Observe(ctx context.Context) (remote.Observation, error) {
	o, err := a.Adapter.Observe(ctx)
	if err == nil && a.sent {
		a.after(&o)
	}
	return o, err
}

func (a *lostCreateReply) ConfirmUpload(ctx context.Context, id, marker, digest string) (bool, error) {
	ok, err := a.Adapter.(interface {
		ConfirmUpload(context.Context, string, string, string) (bool, error)
	}).ConfirmUpload(ctx, id, marker, digest)
	if err == nil && ok && a.sent {
		a.after(nil)
	}
	return ok, err
}

func TestMixedSourceUnknownReplyRequiresCurrentScopedEvidence(t *testing.T) {
	for _, pref := range []string{AccountsFirst, CredentialsFirst} {
		for _, target := range []string{"sub2api", "cpa"} {
			scenarios := []string{"unique in scope", "connection changed", "canceled"}
			if target == "sub2api" {
				scenarios = append(scenarios, "only another group", "copy in another group", "duplicate id", "unrecognized note", "mixed markers", "missing")
			}
			for _, scenario := range scenarios {
				for _, scope := range []string{SourceAll, SourceProject} {
					t.Run(target+"/"+pref+"/"+scope+"/"+scenario, func(t *testing.T) {
						f := newMixedSourceFixture(t, target, pref, 1, 1, 1, 2, 3)
						if scope != f.policy.SourceScope {
							f.policy.SourceScope = scope
							var err error
							f.policy, err = f.x.svc.Save(t.Context(), target, f.policy)
							if err != nil {
								t.Fatal(err)
							}
						}
						f.checkLostReply(t, scenario)
					})
				}
			}
		}
	}
}

func (f *mixedSourceFixture) checkLostReply(t *testing.T, scenario string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	initial := f.x.c
	readbacks := 0
	f.x.c.Adapter = &lostCreateReply{Adapter: initial.Adapter, AccountPreparer: initial.Adapter.(remote.AccountPreparer), after: func(o *remote.Observation) {
		readbacks++
		if f.target == "sub2api" && (o == nil || len(o.Records) != 1 || !o.Records[0].InScope) {
			t.Fatal("fixture did not record the original create")
		}
		switch scenario {
		case "only another group":
			o.Records[0].InScope = false
		case "copy in another group":
			copy := o.Records[0]
			copy.InScope, copy.RemoteID = false, "2"
			o.Records = append(o.Records, copy)
		case "duplicate id":
			o.Records = append(o.Records, remote.Record{RemoteID: o.Records[0].RemoteID})
		case "unrecognized note":
			o.Records[0].UnrecognizedNote = true
		case "mixed markers":
			if o.Records[0].Binding == "" {
				o.Records[0].Binding = "unrelated"
			} else {
				o.Records[0].ProjectMarker = "unrelated"
			}
		case "missing":
			o.Records = nil
		case "connection changed":
			f.x.c.Revision = "replacement"
		case "canceled":
			cancel()
		}
	}}
	id := newID()
	run, err := f.x.svc.Act(ctx, f.target, "execute", id, f.policy.Revision, initial.Revision)
	f.x.c = initial
	saved, pending := 0, 1
	if scenario == "unique in scope" {
		saved, pending = 1, 0
	}
	if err != nil || run.Dispatched != 1 || run.Accepted != saved || run.Pending != pending || readbacks != 1 || run.Settled() != (saved == 1) {
		t.Fatalf("err=%v code=%s dispatched=%d accepted=%d pending=%d readbacks=%d settled=%v", err, run.Code, run.Dispatched, run.Accepted, run.Pending, readbacks, run.Settled())
	}
	before, reads := f.upstream.snapshot()
	if len(before) != 1 || run.FinishedAt.IsZero() {
		t.Fatal("missing original write or terminal receipt")
	}
	if f.policy.SourcePreference == AccountsFirst {
		if len(run.AccountAttempts) != 1 || run.AccountAttempts[0].Delivery.Outcome != "unknown" ||
			run.AccountAttempts[0].ReadbackAt.IsZero() || run.AccountAttempts[0].Delivery.ConfirmedAt.IsZero() != (saved == 0) {
			t.Fatal("original account delivery and confirmation were conflated")
		}
	} else if len(run.Results) != 1 || run.Results[0].Outcome != "unknown" || run.UploadReadback == nil ||
		run.UploadReadback.CheckedAt.IsZero() || (run.UploadReadback.RemoteID != "") != (saved == 1) {
		t.Fatal("original inventory delivery and confirmation were conflated")
	}
	old := f.x.svc
	if err := old.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.x.svc, err = New(old.dataRoot, f.x.repo, old.deps)
	if err != nil {
		t.Fatal(err)
	}
	again := f.execute(t, id)
	after, later := f.upstream.snapshot()
	if !slices.Equal(before, after) || reads != later || again.Accepted != saved || again.Pending != pending || !again.FinishedAt.Equal(run.FinishedAt) || again.Settled() != (saved == 1) {
		t.Fatal("same-operation lookup repeated the request or changed confirmation")
	}
}

func TestCanceledBeforeReadbackPreservesOriginalIntent(t *testing.T) {
	x, item, run := responseIntent(t, "cpa")
	run.UploadReadback = &UploadReadback{ClaimRef: run.Claims[0]}
	reader := &interruptedReadCounter{fixtureRemote: x.f}
	x.c.Adapter = reader
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if id, err := x.svc.readUnknownUpload(ctx, x.c, &run); err != context.Canceled || id != "" || reader.reads != 0 {
		t.Fatalf("unexpected check after cancellation: id present=%t, err=%v, reads=%d", id != "", err, reader.reads)
	}
	checkPendingIntent(t, x, item)
}
