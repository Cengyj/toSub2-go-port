package replenish

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
)

func selections(items ...inventory.Item) []inventory.Selection {
	result := make([]inventory.Selection, len(items))
	for i, item := range items {
		result[i] = inventory.Selection{ID: item.ID, Revision: item.Revision}
	}
	return result
}

func (x *fixture) manual(t *testing.T, target string, id string, selected []inventory.Selection) Run {
	t.Helper()
	p, err := x.svc.policy(target)
	if err != nil {
		t.Fatal(err)
	}
	run, err := x.svc.ManualUpload(t.Context(), target, id, p.Revision, x.c.Revision, selected)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestManualUploadsOnlyNamedRevisionsAndReplaysReceipt(t *testing.T) {
	x := setup(t)
	items := x.add(t, 3, false)
	paused, err := x.repo.Activate(t.Context(), selections(items[2]), false)
	if err != nil || paused[0].State != "paused" {
		t.Fatal(paused, err)
	}
	items[2].Revision = paused[0].Revision
	x.p.Enabled, x.p.TargetCount, x.p.RoundLimit = false, 1, 1
	saveSource(t, x, SourceProject)
	x.f.rows = []remote.Record{record("external", 10000)}
	id := newID()
	sel := selections(items[2], items[0])
	r := x.manual(t, "cpa", id, sel)
	if r.Planned != 2 || r.Code != "manual_upload_complete" || r.Accepted != 2 || r.Pending != 0 ||
		r.Observation.Normal != 2 || r.Observation.Percent != 200 || x.calls != 2 || x.f.creates != 2 {
		t.Fatal(r)
	}
	for n, pick := range sel {
		row := r.Results[n]
		if row.ID != pick.ID || row.State != "verified" || row.OperationID != r.Claims[n].OperationID {
			t.Fatal(row)
		}
		found, total, err := x.svc.Runs("cpa", row.OperationID, 1, 1)
		if err != nil || total != 1 || found[0].OperationID != id || !slices.Equal(found[0].Results, r.Results) {
			t.Fatal("original per-account operation did not resolve to its run", total, err)
		}
	}
	if untouched, err := x.repo.Get(t.Context(), items[1].ID); err != nil || untouched.State != "pending" || untouched.Revision != items[1].Revision {
		t.Fatal("unselected item changed", untouched.State, err)
	}
	x.f.err = remote.ErrManagementForbidden
	if again := x.manual(t, "cpa", id, sel); again.Code != r.Code || !slices.Equal(r.Results, again.Results) || x.f.creates != 2 {
		t.Fatal("replay did not return the original local receipt", again)
	}
	changed := slices.Clone(sel)
	changed[0].UseTargetSettings = true
	if _, err := x.svc.ManualUpload(t.Context(), "cpa", id, x.p.Revision, x.c.Revision, changed); !errors.Is(err, ErrRevision) {
		t.Fatal("changed selection replay was accepted", err)
	}
	x.f.err = nil
	current, err := x.repo.Get(t.Context(), sel[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	repeated := x.manual(t, "sub2api", newID(), selections(current))
	if repeated.Dispatched != 1 || repeated.Accepted != 1 || repeated.Results[0].OperationID == r.Results[0].OperationID || x.f.creates != 3 {
		t.Fatal("explicit new operation could not select a second target", repeated)
	}
}

func TestManualUploadItemRejectionsAndNoRefresh(t *testing.T) {
	x := setup(t)
	x.p.RefreshEnabled = true
	saveSource(t, x, SourceAll)
	items := x.add(t, 4, false)
	oldSelection := selections(items...)
	if _, err := x.repo.Activate(t.Context(), selections(items[0]), true); err != nil {
		t.Fatal(err)
	}
	existing := record("other-group", 7000)
	existing.InScope, existing.UserID, existing.AccountID, existing.Email = false, items[1].UserID, items[1].Workspace, items[1].Email
	x.f.rows = []remote.Record{existing}
	quality := x.svc.deps.Quality
	x.svc.deps.Quality = func(ctx context.Context, i inventory.Item, a map[string]any, validate func() error, event func(string) error) (func() error, error) {
		if i.ID == items[2].ID {
			return nil, errors.New("quality blocked")
		}
		return quality(ctx, i, a, validate, event)
	}
	r := x.manual(t, "cpa", newID(), oldSelection)
	if r.Code != "manual_upload_partial" || r.Accepted != 2 || r.Remaining != 2 || r.Results[0].Code != "revision_conflict" ||
		r.Results[1].State != "verified" || r.Results[2].Code != "quality_gate_blocked" || r.Results[2].State != "pending" || r.Results[3].State != "verified" || x.f.creates != 2 {
		t.Fatal(r)
	}
	expired := setup(t)
	expired.p.RefreshEnabled = true
	saveSource(t, expired, SourceAll)
	pick := selections(expired.addWithExpiry(t, 1, false, "2000-01-01T00:00:00Z")...)
	expired.svc.deps.Refresh = func(context.Context, inventory.Item, map[string]any) (protocol.TokenSet, error) {
		t.Fatal("manual upload refreshed an expired local authorization")
		return protocol.TokenSet{}, nil
	}
	r = expired.manual(t, "cpa", newID(), pick)
	if r.Dispatched != 0 || r.Results[0].Code != "authorization_expired" || expired.f.creates != 0 {
		t.Fatal(r)
	}
}

func TestManualUploadProbe402PersistsUnsentReceipt(t *testing.T) {
	x := setup(t)
	items := x.add(t, 2, true)
	x.svc.deps.Quality = func(_ context.Context, item inventory.Item, _ map[string]any, check func() error, _ func(string) error) (func() error, error) {
		if item.ID == items[0].ID {
			return nil, accountquality.ErrInventoryProbePaymentRequired
		}
		return check, nil
	}
	r := x.manual(t, "cpa", newID(), selections(items...))
	if r.Code != "manual_upload_partial" || len(r.Results) != 2 || r.Dispatched != 1 || r.Accepted != 1 || x.f.creates != 1 {
		t.Fatalf("unexpected delivery counts: %+v", r)
	}
	denied := r.Results[0]
	if denied.ID != items[0].ID || denied.Code != qualityProbePaymentRequired || denied.State != "paused" || denied.Outcome != "not_sent" || denied.HTTPStatus != 0 {
		t.Fatalf("missing pre-upload failure: %+v", denied)
	}
	item, err := x.repo.Get(t.Context(), denied.ID)
	if err != nil || item.Code != denied.Code || item.CanPlan("cpa", true, time.Now()) || !item.ActionsForLocalMaterial().Upload {
		t.Fatalf("expected automatic use to pause with a manual retry available: state=%q code=%q err=%v", item.State, item.Code, err)
	}
	runs, count, err := x.svc.Runs("cpa", denied.OperationID, 1, 1)
	if err != nil || count != 1 || len(runs) != 1 || !slices.Equal(runs[0].Results, r.Results) {
		t.Fatalf("original receipt unavailable: count=%d err=%v", count, err)
	}
}

func TestManualUploadStopsOnUncertainSendAndRecoversBoundRun(t *testing.T) {
	x := setup(t)
	items := x.add(t, 3, false)
	selected := selections(items...)
	x.f.uncertain = true
	id := newID()
	var prepared Run
	x.f.beforeCreate = func() {
		if err := read(x.svc.runPath("cpa", id), &prepared); err != nil {
			t.Fatal(err)
		}
	}
	r := x.manual(t, "cpa", id, selected)
	if r.Code != "upload_result_unknown" || r.Dispatched != 1 || r.Accepted != 0 || r.Pending != 1 ||
		r.Results[0].State != "upload_unknown" || r.Results[1].State != "not_attempted" || x.f.creates != 1 {
		t.Fatal(r)
	}
	if prepared.Code != "started" || prepared.Results[0].OperationID == "" || prepared.Results[0].OperationID != r.Results[0].OperationID {
		t.Fatal("run did not bind the row before send")
	}
	if err := commit(t.Context(), x.svc.runPath("cpa", id), prepared); err != nil {
		t.Fatal(err)
	}
	checked := x.manual(t, "cpa", id, selected)
	if checked.Code != "interrupted_check_receipts" || checked.Pending != 1 || checked.Accepted != 0 || checked.Remaining != 2 ||
		checked.Dispatched != 1 || checked.Results[0].State != "upload_unknown" || x.f.creates != 1 {
		t.Fatal(checked)
	}
	x.f.uncertain = false
	if observed := x.act(t, "observe"); observed.Pending != 0 || x.f.creates != 1 {
		t.Fatal(observed)
	}
	rows, _, err := x.svc.Runs("cpa", id, 1, 1)
	if err != nil || rows[0].Results[0].State != "verified" || rows[0].Accepted != 1 || rows[0].Pending != 0 || x.f.creates != 1 {
		t.Fatal("read-only reconciliation lost the recovered receipt", rows, err)
	}
}

func TestManualUploadValidationAndControl(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, false)[0]
	pick := selections(item)
	for _, invalid := range [][]inventory.Selection{nil, {pick[0], pick[0]}, {{ID: strings.Repeat("g", 64), Revision: 1}},
		{{ID: item.ID}}, {{ID: item.ID, Revision: 1, ExpectedState: "free-form text"}}, make([]inventory.Selection, MaxManualUpload+1)} {
		if _, err := x.svc.ManualUpload(t.Context(), "cpa", newID(), x.p.Revision, x.c.Revision, invalid); !errors.Is(err, ErrPolicy) {
			t.Fatal("accepted invalid selection", err)
		}
	}
	if _, err := x.svc.ManualUpload(t.Context(), "cpa", newID(), x.p.Revision, "old-target", pick); !errors.Is(err, ErrRevision) {
		t.Fatal("accepted old target", err)
	}
	x.svc.Pause(true)
	if _, err := x.svc.ManualUpload(t.Context(), "cpa", newID(), x.p.Revision, x.c.Revision, pick); !errors.Is(err, ErrPaused) {
		t.Fatal("admitted during maintenance", err)
	}
	x.svc.Pause(false)
	started, release := make(chan struct{}), make(chan struct{})
	x.f.started, x.f.release = started, release
	done := make(chan error, 1)
	go func() {
		_, err := x.svc.Act(t.Context(), "cpa", "automatic", newID(), x.p.Revision, x.c.Revision)
		done <- err
	}()
	<-started
	_, err := x.svc.ManualUpload(t.Context(), "cpa", newID(), x.p.Revision, x.c.Revision, pick)
	close(release)
	if autoErr := <-done; !errors.Is(err, ErrBusy) || autoErr != nil || x.f.creates != 0 {
		t.Fatal("did not coordinate with active job", err, autoErr)
	}
}

func TestManualUploadIndependentOfAutomaticLimitsAndHealth(t *testing.T) {
	for _, test := range []struct {
		name         string
		limit        int
		wantAccepted int
		wantCode     string
	}{
		{"pending health with unique binding", 5, 2, "manual_upload_complete"},
		{"one automatic slot remains", 2, 2, "manual_upload_complete"},
		{"automatic limit reached", 1, 2, "manual_upload_complete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			x := setup(t)
			x.p.TotalLimit = test.limit
			saveSource(t, x, SourceProject)
			items := x.add(t, 2, false)
			x.f.rows = []remote.Record{record("external", 10000)}
			x.f.unhealthy = true
			r := x.manual(t, "cpa", newID(), selections(items...))
			if r.Code != test.wantCode || r.Accepted != test.wantAccepted || r.Pending != test.wantAccepted ||
				r.Dispatched != test.wantAccepted || x.f.creates != test.wantAccepted || r.Remaining != 2-test.wantAccepted {
				t.Fatal(r)
			}
			for index, result := range r.Results {
				if index < test.wantAccepted && result.State != "accepted" || index >= test.wantAccepted && result.State != "not_attempted" {
					t.Fatal("incorrect selected item receipt", result)
				}
			}
		})
	}
}

func TestManualReceiptsUseFinalBatchObservation(t *testing.T) {
	x := setup(t)
	selected := selections(x.add(t, 2, false)...)
	x.f.unhealthy = true
	x.f.beforeCreate = func() {
		if len(x.f.rows) == 1 {
			x.f.rows[0].State = remote.Normal
			x.f.unhealthy = false
		}
	}
	r := x.manual(t, "cpa", newID(), selected)
	if r.Pending != 0 || r.Code != "manual_upload_complete" || r.Results[0].State != "verified" || r.Observation.Normal != 2 || x.f.creates != 2 {
		t.Fatal("later evidence was missing from the batch receipt", r)
	}
}

func TestManualSubmitSurvivesUnrelatedPolicyEdit(t *testing.T) {
	x := setup(t)
	items := selections(x.add(t, 2, false)...)
	revisionShownInDialog := x.p.Revision
	saveSource(t, x, SourceProject)
	x.f.beforeCreate = func() {
		// A second tab changes the automatic rules between batch members.
		saveSource(t, x, SourceAll)
		x.f.beforeCreate = nil
	}
	op := newID()
	first, err := x.svc.ManualUpload(t.Context(), "cpa", op, revisionShownInDialog, x.c.Revision, items)
	if err != nil || first.Accepted != 2 || x.f.creates != 2 {
		t.Fatal("automatic policy edit blocked user-selected items", first, err)
	}
	replay, err := x.svc.ManualUpload(t.Context(), "cpa", op, x.p.Revision, x.c.Revision, items)
	if err != nil || replay.OperationID != first.OperationID || !slices.Equal(first.Results, replay.Results) || x.f.creates != 2 {
		t.Fatal("reloading the latest policy prevented replay of the original operation", replay, err)
	}
}

func TestInterruptedPolicyRunReadsSavedUploadAfterObservationFailure(t *testing.T) {
	x := setup(t)
	x.add(t, 2, true)
	op := newID()
	var started Run
	x.f.beforeCreate = func() {
		if err := read(x.svc.runPath("cpa", op), &started); err != nil {
			t.Fatal(err)
		}
		x.f.err = remote.ErrManagementForbidden
	}
	got, err := x.svc.Act(t.Context(), "cpa", "execute", op, x.p.Revision, x.c.Revision)
	if err != nil || got.Accepted != 1 || got.Code != "management_forbidden" || x.f.creates != 1 {
		t.Fatal("fixture did not accept the write before observation failed", got, err)
	}
	if err := commit(t.Context(), x.svc.runPath("cpa", op), started); err != nil {
		t.Fatal(err)
	}
	old := x.svc
	if err := old.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.svc, err = New(old.dataRoot, inventory.NewMetadata(old.dataRoot), old.deps)
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := x.svc.Runs("cpa", op, 1, 1)
	if err != nil || len(rows) != 1 || rows[0].Accepted != 1 || rows[0].Dispatched != 1 || rows[0].Pending != 1 || x.f.creates != 1 {
		t.Fatal("interrupted policy run lost the original accepted upload", rows, err)
	}
}

func TestCPASavedUploadKeepsItsReceiptWhenQuotaUnavailable(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, true)[0]
	x.f.beforeCreate = func() { x.f.err = remote.ErrManagementForbidden }
	op := newID()
	run := x.manual(t, "cpa", op, selections(item))
	if run.Accepted != 1 || run.Pending != 1 || run.InspectionCode != "management_forbidden" ||
		run.Observation == nil || run.Observation.QuotaComplete || run.Results[0].Outcome != "saved" ||
		run.Results[0].RemoteID == "" || x.f.creates != 1 {
		t.Fatal("post-save observation failure changed the delivery result", run)
	}
	rows, _, err := x.svc.Runs("cpa", op, 1, 1)
	if err != nil || len(rows) != 1 || !slices.Equal(run.Results, rows[0].Results) || x.f.creates != 1 {
		t.Fatal(rows, err)
	}
}

func TestManualUploadStoppedAfterQualityCheckReportsAdmissionReason(t *testing.T) {
	for _, reason := range []string{"maintenance", "cancelled request", "configuration changed", "cancelled during quality check", "account recovery required"} {
		t.Run(reason, func(t *testing.T) {
			x := setup(t)
			item := x.add(t, 1, true)[0]
			changes, err := x.repo.Activate(t.Context(), selections(item), false)
			if err != nil || len(changes) != 1 || changes[0].State != "paused" {
				t.Fatal(changes, err)
			}
			item.Revision = changes[0].Revision
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := "paused"
			x.svc.deps.Quality = func(context.Context, inventory.Item, map[string]any, func() error, func(string) error) (func() error, error) {
				switch reason {
				case "maintenance":
					x.svc.Pause(true)
				case "cancelled request":
					cancel()
				case "cancelled during quality check":
					cancel()
					return nil, ctx.Err()
				case "configuration changed":
					x.c.Revision = "abc002"
				case "account recovery required":
					x.svc.deps.Guard = func(context.Context, inventory.Item) error { return errors.New("account recovery required") }
				}
				return func() error { return nil }, nil
			}
			if reason == "configuration changed" {
				want = "revision_changed"
			} else if reason == "account recovery required" {
				want = "account_guard_blocked"
			}
			run, err := x.svc.ManualUpload(ctx, "cpa", newID(), x.p.Revision, x.c.Revision, selections(item))
			wantRun := want
			if reason == "account recovery required" {
				wantRun = "manual_upload_partial"
			}
			if err != nil || run.Code != wantRun || run.Dispatched != 0 || run.Accepted != 0 || x.f.creates != 0 ||
				len(run.Results) != 1 || run.Results[0].Code != want || run.Results[0].Outcome != "not_sent" {
				t.Fatalf("incorrect before-send outcome: run=%+v creates=%d err=%v", run, x.f.creates, err)
			}
			current, err := x.repo.Get(t.Context(), item.ID)
			if err != nil || current.State != "paused" || current.Code != want {
				t.Fatal("original queue choice was not restored", current.State, current.Code, err)
			}
		})
	}
}

func TestManualUploadRequiresReviewedStateEvenAtSameRevision(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, true)[0]
	pick := selections(item)
	pick[0].ExpectedState = "accepted"
	id := newID()
	run := x.manual(t, "cpa", id, pick)
	if run.Code != "manual_upload_partial" || run.Results[0].Code != "state_conflict" || run.Accepted != 0 || run.Dispatched != 0 || x.f.creates != 0 {
		t.Fatal("stale selection sent", run.Code, run.Accepted)
	}
	pick[0].ExpectedState = item.State
	if _, err := x.svc.ManualUpload(t.Context(), "cpa", id, x.p.Revision, x.c.Revision, pick); !errors.Is(err, ErrRevision) {
		t.Fatal("review changed on replay", err)
	}
	if run := x.manual(t, "cpa", newID(), pick); run.Accepted != 1 || x.f.creates != 1 {
		t.Fatal("fresh confirmation failed", run.Code)
	}
}
