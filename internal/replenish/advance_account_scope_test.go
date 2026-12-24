package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func priorCPAAccount(t *testing.T, scope string) (*mixedSourceFixture, AccountDelivery) {
	t.Helper()
	f := newMixedSourceFixture(t, "cpa", CredentialsFirst, 0, 1, 1, 2, 4)
	p := f.policy
	p.SourceScope = scope
	p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = true, 120, 20, 100
	var err error
	f.policy, err = f.x.svc.Save(t.Context(), f.target, p)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := accountReceiptFixture(f.target, f.x.c, "previous", time.Now().UTC().Add(-110*time.Minute))
	d.RemoteID = d.Email + ".json"
	if err := f.x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	file := mixedSourceMaterial("previous")["credentials"].(map[string]any)
	file["type"], file["note"], file["account_id"], file["chatgpt_account_id"] = "codex", d.Marker, d.WorkspaceID, d.WorkspaceID
	f.upstream.files[d.RemoteID] = file
	return f, d
}

func TestProjectScopeAndAdvanceShareOnlyTheCurrentReceipts(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			ctx := t.Context()
			p := advanceTestPolicy()
			p.SourceScope, p.TargetCount, p.AdvancePercent = SourceProject, 1, 100
			now := time.Now().UTC()
			d, row := accountReceiptFixture(target, x.c, "1", now.Add(-110*time.Minute))
			if err := x.svc.saveAccountDelivery(ctx, d); err != nil {
				t.Fatal(err)
			}
			for _, first := range []bool{true, false} {
				var evidence sourceEvidence
				scoped, err := x.svc.scopeProjectRows(ctx, target, x.c, observation([]remote.Record{row}), &evidence)
				if err != nil || !scoped.Records[0].InScope {
					t.Fatal("an unsent receipt cannot invalidate the saved project member", err)
				}
				if first {
					// A second operation sharing the marker becomes visible
					// between scoping and clock evaluation. Only a fresh
					// observation can see it, and only the clock is ambiguous.
					other := d
					other.OperationID, other.Outcome, other.Code, other.UploadedAt = newID(), "rejected", "remote_rejected", time.Time{}
					if err := x.svc.saveAccountDelivery(ctx, other); err != nil {
						t.Fatal(err)
					}
				}
				at := time.Now()
				summary := Evaluate(p, scoped, at)
				_, err = x.svc.evaluateAdvance(ctx, target, p, x.c, &summary, evidence, at)
				if err != nil || summary.AdvanceLow != first || summary.Normal != 1 || summary.Advance == nil || (summary.Advance.UnknownTime == 0) != first {
					t.Fatal("clock crossed an observation boundary", first, summary.Advance, err)
				}
			}
		})
	}
}

func TestProjectReceiptLookupUsesExactFilenameAndInstance(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	for _, id := range []string{"original", "original-sibling", "original_2", "original0", "original-other"} {
		d, _ := accountReceiptFixture("cpa", x.c, id, time.Now().UTC())
		d.OperationID = id
		if id == "original-other" {
			d.Instance = "https://other.invalid"
		}
		if err := x.svc.saveAccountDelivery(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	receipts, err := x.svc.projectReceipts(ctx, "cpa", x.c.BaseURL, SourceAll, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"original", "original-sibling", "original_2", "original0"} {
		if outcome, ok := receipts.accountOutcome(id); !ok || outcome != "saved" {
			t.Fatal("lost existing reservation", id)
		}
	}
	for _, id := range []string{"original-other", "original1", "unknown-id"} {
		if _, ok := receipts.accountOutcome(id); ok {
			t.Fatal("accepted a different reservation", id)
		}
	}
}

func TestAdvancePriorCPAAccountAcrossObservationAndRestart(t *testing.T) {
	for _, scope := range []string{SourceProject, SourceAll} {
		t.Run(scope, func(t *testing.T) {
			f, d := priorCPAAccount(t, scope)
			ctx := t.Context()
			preview, err := f.x.svc.Act(ctx, f.target, "preview", "preview-advance-prior", f.policy.Revision, f.x.c.Revision)
			if err != nil || preview.Observation == nil || preview.Observation.Normal != 1 || !preview.Observation.AdvanceLow ||
				preview.Planned != 1 || preview.AdvanceBatch == nil || len(preview.AdvanceBatch.Members) != 1 || preview.AdvanceBatch.Members[0].RemoteID != d.RemoteID {
				t.Fatal("previous account not considered in preview", preview.Code, preview.Planned, err)
			}
			cache, err := os.ReadFile(f.x.svc.path(f.target, "observation"))
			plain, decodeErr := unpackMetadata(cache, packedObservationSchema)
			if err != nil || decodeErr != nil || bytes.Contains(plain, []byte(d.Marker)) {
				t.Fatal("observation cache leaked a project marker", err, decodeErr)
			}
			restarted, err := New(f.x.svc.dataRoot, f.x.repo, f.x.svc.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close(context.Background())
			status, err := restarted.Status(f.target)
			if err != nil || status.Observation == nil || !status.Observation.AdvanceLow || status.Observation.Advance.UnknownTime != 0 ||
				len(status.Observation.Records) != 1 || status.Observation.Records[0].ProjectMarker != "" {
				t.Fatal("reloaded observation lost verified clock or exposed the raw marker", err)
			}
			f.upstream.mu.Lock()
			lists, downloads, quota := f.upstream.lists, f.upstream.downloads, f.upstream.quotaReads
			f.upstream.mu.Unlock()
			wantDownloads := 0
			if scope == SourceProject {
				wantDownloads = 1
			}
			if lists != 1 || quota != 1 || downloads != wantDownloads {
				t.Fatal("clock evaluation opened extra requests", lists, downloads, quota)
			}
			r := f.execute(t, "execute-advance-prior")
			if r.Accepted != 1 || len(r.AdvanceUploads) != 1 || r.AdvanceUploads[0].SourceRemoteID != d.RemoteID {
				t.Fatal("previous account did not trigger an advance", r.Code, r.Accepted)
			}
			if len(r.Claims) != 1 || len(r.Results) != 1 || r.Pending != 0 {
				t.Fatal("missing credential receipt", len(r.Claims), len(r.Results), r.Pending)
			}
			claim := r.Claims[0]
			attempt, err := f.x.repo.ReadUploadAttempt(ctx, claim.ID, claim.OperationID)
			if err != nil || attempt.Result.State != "verified" || !r.matchesAttempt(claim, attempt.Result) {
				t.Fatal("fixture did not establish health within this round", err)
			}
			if r.AdvanceUploads[0].State != attempt.Result.State || r.Results[0].State != attempt.Result.State ||
				r.Results[0].Code != attempt.Result.Code || r.Results[0].RemoteID != attempt.Result.RemoteID || !r.Settled() {
				t.Fatal("advance and result lost the last confirmed health", r.AdvanceUploads[0].State, r.Results[0].State)
			}
		})
	}
}

func TestAdvanceSub2StatusDistinguishesOriginalMarkerAndUnknownNote(t *testing.T) {
	const target = "sub2api"
	f := newMixedSourceFixture(t, target, CredentialsFirst, 0, 1, 1, 2, 4)
	p := f.policy
	p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = true, 120, 20, 100
	ctx := t.Context()
	p, err := f.x.svc.Save(ctx, target, p)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := accountReceiptFixture(target, f.x.c, "1", time.Now().UTC().Add(-110*time.Minute))
	if err := f.x.svc.saveAccountDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, note string
		want       bool
	}{
		{"original", d.Marker, true},
		{"hidden", "", true},
		{"foreign", "tosub2-upload-v1-" + advanceKey("another"), false},
		{"unrecognized", "unrecognized", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f.upstream.mu.Lock()
			f.upstream.rows[d.Email] = map[string]any{"id": 1, "notes": test.note, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
			f.upstream.mu.Unlock()
			r, err := f.x.svc.Act(ctx, target, "preview", newID(), p.Revision, f.x.c.Revision)
			if err != nil || r.Observation == nil || r.Observation.AdvanceLow != test.want {
				t.Fatal("wrong clock at observation", r.Code, err)
			}
			_, before := f.upstream.snapshot()
			state, err := f.x.svc.Status(target)
			_, after := f.upstream.snapshot()
			if err != nil || state.Observation == nil || state.Observation.AdvanceLow != test.want || before != after {
				t.Fatal("status changed the clock or contacted the target", err)
			}
			data, err := json.Marshal(state.Observation)
			if err != nil || bytes.Contains(data, []byte(d.Marker)) || bytes.Contains(data, []byte(projectMarkerDigest(d.Marker))) {
				t.Fatal("status exposed account marker evidence", err)
			}
		})
	}
}

func TestAdvanceSub2CachedHiddenNoteDoesNotIgnoreAnotherGroup(t *testing.T) {
	const target = "sub2api"
	f := newMixedSourceFixture(t, target, CredentialsFirst, 0, 1, 1, 2, 4)
	ctx := t.Context()
	d, _ := accountReceiptFixture(target, f.x.c, "1", time.Now().UTC().Add(-110*time.Minute))
	if err := f.x.svc.saveAccountDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	p := f.policy
	checkStatus := func(t *testing.T, want bool) {
		t.Helper()
		_, before := f.upstream.snapshot()
		view, err := f.x.svc.Status(target)
		_, after := f.upstream.snapshot()
		v := view.Observation
		if err != nil || v == nil || v.Advance == nil || before != after || v.AdvanceLow != want || (v.Advance.UnknownTime == 1) == want {
			t.Fatal("cached advance used the wrong evidence or contacted the target", err)
		}
		if data, err := json.Marshal(view); err != nil || bytes.Contains(data, []byte(d.Marker)) ||
			bytes.Contains(data, []byte(projectMarkerDigest(d.Marker))) || bytes.Contains(data, []byte("outsideScopeMarkersChecked")) {
			t.Fatal("status exposed private selection evidence", err)
		}
	}
	for _, tc := range []struct {
		name, inside, outside string
		want                  bool
	}{
		{"moved", "", d.Marker, false},
		{"duplicate", d.Marker, d.Marker, false},
		{"hidden", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.upstream.mu.Lock()
			f.upstream.rows[d.Email] = map[string]any{"id": 1, "notes": tc.inside, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
			f.upstream.rows["outside@example.invalid"] = map[string]any{"id": 2, "notes": tc.outside, "created_at": "2025-01-01", "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{9}}
			f.upstream.rows["foreign@example.invalid"] = map[string]any{"id": 3, "notes": "foreign", "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{9}}
			f.upstream.mu.Unlock()
			p.SourceScope, p.AdvanceEnabled = SourceAll, false
			var err error
			p, err = f.x.svc.Save(ctx, target, p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.x.svc.Act(ctx, target, "observe", newID(), p.Revision, f.x.c.Revision); err != nil {
				t.Fatal(err)
			}
			p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = true, 120, 20, 100
			p, err = f.x.svc.Save(ctx, target, p)
			if err != nil {
				t.Fatal(err)
			}
			checkStatus(t, tc.want)
			path := f.x.svc.path(target, "observation")
			var old storedObservation
			if err := read(path, &old); err != nil || !old.OutsideScopeMarkersChecked {
				t.Fatal("no record of the group check", err)
			}
			if old.SelectionDigests["2"] != "" || !selectionHasUnknownNote(old.SelectionDigests["3"]) {
				t.Error("stored a non-selectable timestamp or omitted a foreign note")
			}
			if tc.outside != "" {
				old.ProjectMarkerDigests["2"] = ""
				if err := commit(ctx, path, old); err != nil {
					t.Fatal(err)
				}
				checkStatus(t, false)
			}
			old.OutsideScopeMarkersChecked = false
			delete(old.ProjectMarkerDigests, "2")
			if err := commit(ctx, path, old); err != nil {
				t.Fatal(err)
			}
			checkStatus(t, false)
			live, err := f.x.svc.Act(ctx, target, "preview", newID(), p.Revision, f.x.c.Revision)
			if err != nil || live.Observation == nil || live.Observation.AdvanceLow != tc.want {
				t.Fatal("wrong clock after a new observation", err)
			}
			checkStatus(t, tc.want)
		})
	}
}

func TestAdvanceCPAScopeChangeCannotRetireAnActiveAccount(t *testing.T) {
	f, d := priorCPAAccount(t, SourceProject)
	ctx := t.Context()
	r := f.execute(t, "execute-advance-project")
	if r.Accepted != 1 || len(r.AdvanceUploads) != 1 {
		t.Fatal("missing initial advance", r.Code, r.Accepted)
	}
	prior, err := f.x.svc.readAdvance(f.target, f.x.c)
	if err != nil || prior.Batch == nil || len(prior.Batch.Attempts) != 1 {
		t.Fatal("missing reserved batch", err)
	}
	f.policy.SourceScope = SourceAll
	f.policy, err = f.x.svc.Save(ctx, f.target, f.policy)
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range []string{d.Marker, "unconfirmed"} {
		f.upstream.mu.Lock()
		f.upstream.files[d.RemoteID]["note"] = note
		f.upstream.mu.Unlock()
		now, err := f.x.svc.Act(ctx, f.target, "observe", newID(), f.policy.Revision, f.x.c.Revision)
		if err != nil || now.Observation == nil || now.Observation.Normal != 2 {
			t.Fatal("observation", err, now.Code)
		}
		after, err := f.x.svc.readAdvance(f.target, f.x.c)
		if err != nil || after.Batch == nil || after.Batch.ID != prior.Batch.ID || len(after.Batch.Attempts) != 1 || after.Processed[advanceKey(d.RemoteID)] {
			t.Fatal("scope change retired a still-active account", err)
		}
	}
}

func TestAdvanceCPAClockRequiresCurrentEvidenceAtSend(t *testing.T) {
	for _, change := range []string{"note", "chatgpt_user_id", "account_id", "filename"} {
		t.Run(change, func(t *testing.T) {
			f, d := priorCPAAccount(t, SourceAll)
			calls := 0
			f.x.svc.deps.Quality = func(context.Context, inventory.Item, map[string]any, func() error, func(string) error) (func() error, error) {
				calls++
				f.upstream.mu.Lock()
				defer f.upstream.mu.Unlock()
				files := f.upstream.files
				if change == "filename" {
					files["other@example.invalid.json"] = files[d.RemoteID]
					delete(files, d.RemoteID)
				} else {
					files[d.RemoteID][change] = "changed"
				}
				return func() error { return nil }, nil
			}
			r := f.execute(t, "advance-final-proof")
			writes, _ := f.upstream.snapshot()
			if calls != 1 || len(writes) != 0 || r.Dispatched != 0 || len(r.AdvanceUploads) != 0 || r.Code != "advance_time_unknown" {
				t.Fatal("lost listing evidence was accepted or not rechecked", calls, len(writes), r.Code)
			}
		})
	}
}

func TestAdvanceSameCPAFileDoesNotTransferOriginalClockToAnotherIdentity(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	now := time.Now().UTC()
	a, ar := advanceTestOwner("cpa", x.c, "a", now.Add(-110*time.Minute), now)
	b, br := advanceTestOwner("cpa", x.c, "b", now.Add(-110*time.Minute), now)
	items, rows := []inventory.Item{a, b}, []remote.Record{ar, br}
	plan, _ := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	_, run := advanceTestReserve(t, x, "cpa", p, plan, x.add(t, 1, true)[0], "extra", "saved")
	items[1], rows[1] = advanceTestOwner("cpa", x.c, "b", now, now)
	rows[1].QuotaID = "unrelated-quota-identity"
	_, got := advanceTestEvaluate(t, x.svc, "cpa", p, x.c, items, rows, now, false)
	if got.Advance.BatchID != run.AdvanceBatch.ID || got.Advance.Used != 1 || got.Advance.Eligible != 0 {
		t.Fatal("replacement inherited the old account's clock", got.Advance)
	}
}

func TestAdvanceCPAPreservesPriorClockAfterManualObservation(t *testing.T) {
	for _, scope := range []string{SourceAll, SourceProject} {
		t.Run(scope, func(t *testing.T) {
			f, _ := priorCPAAccount(t, scope)
			ctx := t.Context()
			p := f.policy
			p.TargetCount = 2
			var err error
			f.policy, err = f.x.svc.Save(ctx, f.target, p)
			if err != nil {
				t.Fatal(err)
			}
			preview, err := f.x.svc.Act(ctx, f.target, "preview", newID(), f.policy.Revision, f.x.c.Revision)
			if err != nil || len(preview.CandidatePlan) != 1 || preview.Observation == nil || preview.Observation.Advance == nil || preview.Observation.Advance.Eligible != 1 {
				t.Fatal("missing initial candidate or old clock", preview.Code, err)
			}
			r := f.x.manual(t, f.target, newID(), preview.CandidatePlan)
			if r.Accepted != 1 || r.Observation == nil || r.Observation.Normal != 2 {
				t.Fatal("manual", r.Code, r.InspectionCode)
			}
			status, err := f.x.svc.Status(f.target)
			if err != nil || status.Observation == nil || status.Observation.Advance == nil || status.Observation.Normal != 2 {
				t.Fatal("status", err)
			}
			if !status.Observation.AdvanceLow || status.Observation.Advance.UnknownTime != 0 || status.Observation.Advance.Eligible != 1 {
				t.Fatal("manual observation lost previously verified account clock", status.Observation.Advance)
			}
		})
	}
}

func TestAdvanceCPAMovedQuotaOwnerKeepsOriginalBatch(t *testing.T) {
	f, d := priorCPAAccount(t, SourceAll)
	r := f.execute(t, "advance-cpa-alias")
	if r.Accepted != 1 || r.AdvanceBatch == nil || len(r.AdvanceBatch.Members) != 1 || r.AdvanceBatch.Members[0].Identity == "" {
		t.Fatal("missing initial reserve", r.Code)
	}
	now := time.Now().UTC()
	// The original file and reserve are no longer listed, but the original
	// quota identity is still active via another confirmed older upload.
	alias, row := advanceTestOwner("cpa", f.x.c, "legacy.json", now.Add(-110*time.Minute), now)
	alias.Email, alias.UserID, alias.Workspace = d.Email, d.UserID, d.WorkspaceID
	row.Email, row.UserID, row.AccountID = d.Email, d.UserID, d.WorkspaceID
	row.QuotaID = r.AdvanceBatch.Members[0].Identity
	plan, got := advanceTestEvaluate(t, f.x.svc, "cpa", f.policy, f.x.c, []inventory.Item{alias}, []remote.Record{row}, now, false)
	if got.Advance.Used != 1 || got.Advance.BatchID != r.AdvanceBatch.ID || got.AdvanceLow || plan.state.Processed[advanceKey(d.RemoteID)] {
		t.Fatal("retiring began before matching a current representative of the original quota identity", got.Advance)
	}
}
