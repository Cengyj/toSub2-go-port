package replenish

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

// An older account reappears after a different creation was accepted but
// has not yet been listed. The current count and the saved item fill both
// available slots. Neither source may then consume another advance slot.
func TestAdvanceHeadroomIncludesPendingVisibility(t *testing.T) {
	for _, pref := range []string{AccountsFirst, CredentialsFirst} {
		t.Run(pref, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", pref, 1, 1, 1, 3, 6)
			p := f.policy
			p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = true, 120, 20, 100
			var err error
			f.policy, err = f.x.svc.Save(t.Context(), f.target, p)
			if err != nil {
				t.Fatal(err)
			}
			stamp := time.Now().UTC().Add(-time.Minute)
			u := f.upstream
			first, _ := mixedSourceOrder(pref)
			u.hidden[mixedSourceEmail(first, 0)] = true
			u.hidden["old@example.invalid"] = true
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					u.mu.Lock()
					if len(u.writes) > 0 {
						u.hidden["old@example.invalid"] = false
					}
					u.mu.Unlock()
				}
				u.serve(t, w, r)
			}))
			t.Cleanup(server.Close)
			f.x.c.BaseURL = server.URL
			f.x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			d, _ := accountReceiptFixture(f.target, f.x.c, "1", stamp.Add(-110*time.Minute))
			if err := f.x.svc.saveAccountDelivery(t.Context(), d); err != nil {
				t.Fatal(err)
			}
			u.rows["old@example.invalid"] = map[string]any{"id": 1, "notes": d.Marker, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
			r := f.execute(t, "waiting-slot-advance")
			if r.InitialObservation == nil || !r.InitialObservation.CountLow || r.InitialObservation.AdvanceLow {
				t.Fatal("fixture", r.Code, r.InitialObservation)
			}
			writes, _ := u.snapshot()
			if r.Code != "count_satisfied_pending_visibility" || r.Dispatched != 1 || r.Accepted != 1 || len(writes) != 1 || len(r.AdvanceUploads) != 0 {
				t.Errorf("target=1 advance=1 pending=1 previous owner visible=1 code=%s dispatched=%d accepted=%d writes=%d advance=%d", r.Code, r.Dispatched, r.Accepted, len(writes), len(r.AdvanceUploads))
			}
		})
	}
}

// A saved credential may be represented in memory and in a checkpoint. It
// consumes one physical slot before and after restoring the round. The cohort
// allowance is independently reduced by its own persisted advance claims.
func TestAdvanceHeadroomCountsEachUnlistedSaveOnce(t *testing.T) {
	p := advanceTestPolicy()
	p.TargetCount = 4
	o := Summary{Normal: 4, AdvanceLow: true, Advance: &AdvanceSummary{Limit: 2, Remaining: 2},
		Records: []remote.Record{record("3", 10000), record("4", 10000), record("5", 10000), record("6", 10000)}}
	free := p.TotalLimit - len(o.Records)
	r := Run{savedThisRound: []inventory.Item{{OperationID: "first", RemoteID: "1", Binding: "first"}}}
	r.checkpointRound()
	if got := r.capacity(p, o); got.planLimit(o, 4) != 1 || got.totalFree != free-1 {
		t.Fatal("one pending save", got)
	}
	o.Advance.Remaining = 1
	if got := r.capacity(p, o); got.planLimit(o, 4) != 1 {
		t.Fatal("same advance save charged to the cohort twice", got)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var restored Run
	if err := json.Unmarshal(b, &restored); err != nil {
		t.Fatal(err)
	}
	restored.restoreRound()
	if got := restored.capacity(p, o); got.planLimit(o, 4) != 1 || got.totalFree != free-1 {
		t.Fatal("checkpoint lost a reserved slot", got)
	}
	restored.RoundSaves = append(restored.RoundSaves, RoundSave{Source: "account", OperationID: "second", RemoteID: "2", Marker: "second"})
	if got := restored.capacity(p, o); got.planLimit(o, 4) != 0 || got.totalFree != free-2 {
		t.Fatal("another source exceeded the shared ceiling", got)
	}
	o.QuotaLow = true
	if got := restored.capacity(p, o); got.planLimit(o, 4) != 1 {
		t.Fatal("advance reservations blocked an independent quota deficit", got)
	}
	o.QuotaLow = false
	o.IdentitiesRedacted = true
	o.Records = append(o.Records, remote.Record{RemoteID: "2", ProjectMarker: "second", State: remote.Disabled})
	if got := restored.capacity(p, o); got.planLimit(o, 4) != 1 || got.totalFree != free-2 {
		t.Fatal("visible ineligible row still counted as pending", got)
	}
}

func TestAdvanceHeadroomAtReviewAndFinalObservation(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.TargetCount, p.AdvancePercent, p.ConfigRevision = 1, 100, x.c.Revision
	p.PreUploadReview = PreUploadReview{Enabled: true, Count: 1, IntervalSeconds: 1}
	p, err := x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	d, row := accountReceiptFixture("sub2api", x.c, "100", time.Now().UTC().Add(-110*time.Minute))
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	x.f.rows = []remote.Record{row}
	x.c.Adapter = sub2QuotaFixture{x.f}
	c := x.svc.deps.Connection("sub2api")
	target, err := x.svc.AutomaticTarget()
	if err != nil {
		t.Fatal(err)
	}
	r := Run{Schema: 1, OperationID: newID(), Action: "execute", Code: "started", At: time.Now().UTC(), Target: "sub2api", PolicyRevision: p.Revision, ConfigRevision: c.Revision, AutomaticTargetRevision: target.Revision,
		Dispatched: 1, Accepted: 1, RoundSaves: []RoundSave{{Source: "account", OperationID: "prior", RemoteID: "2", Marker: "earlier"}}}
	var view roundObservation
	reason := x.svc.confirmBeforeDelivery(t.Context(), &r, p, c, &view)
	latest := view.summary
	if reason != "gap_rechecked" || !latest.AdvanceLow || latest.Advance == nil || latest.Advance.Remaining != 1 {
		t.Errorf("review failed to stop an over-capacity save, reason=%s advance=%v", reason, latest.AdvanceLow)
	}
	live, err := c.Adapter.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	condition := x.svc.newDeliveryCondition(t.Context(), r.Target, p, c, &r, latest)
	if err := condition.check(live); !errors.Is(err, ErrGapClosed) {
		t.Fatal("final observation did not reserve unlisted save", err)
	}
	if x.f.creates != 0 || x.f.deletes != 0 {
		t.Fatal("review sent an operation")
	}
}
