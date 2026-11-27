package replenish

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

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
		{{ID: item.ID}}, make([]inventory.Selection, MaxManualUpload+1)} {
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
