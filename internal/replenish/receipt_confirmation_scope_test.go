package replenish

import (
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// An explicit observation may settle an unanswered write. Seeing a marker
// somewhere on the service is not by itself proof of delivery to this pool.
func TestSub2UnknownDeliveryNeedsCurrentScopedObservation(t *testing.T) {
	for _, stage := range []string{"dispatching", "upload_unknown"} {
		for _, tc := range []struct {
			name      string
			change    func(*Summary)
			confirmed bool
		}{
			{"unique", func(*Summary) {}, true},
			{"outside", func(o *Summary) { o.Records[0].InScope = false }, false},
			{"copied_marker", func(o *Summary) {
				o.Records = append(o.Records, remote.Record{RemoteID: "42", Binding: o.Records[0].Binding})
			}, false},
			{"copied_id", func(o *Summary) { o.Records = append(o.Records, remote.Record{RemoteID: "73"}) }, false},
			{"incomplete", func(o *Summary) { o.Complete = false }, false},
			{"expired", func(o *Summary) { o.At = o.At.Add(-remote.ObservationTTL) }, false},
			{"wrong_marker_type", func(o *Summary) { o.Records[0].ProjectMarker = "other" }, false},
			{"ambiguous_note", func(o *Summary) { o.Records[0].UnrecognizedNote = true }, false},
		} {
			t.Run(stage+"/"+tc.name, func(t *testing.T) {
				x, item, _ := responseIntent(t, "sub2api")
				if stage == "upload_unknown" {
					var err error
					item, err = x.repo.Transition(t.Context(), item.ID, item.OperationID, inventory.Update{State: stage, Code: "upload_result_unknown"})
					if err != nil {
						t.Fatal(err)
					}
				}
				obs := Summary{At: time.Now().UTC(), Complete: true, IdentitiesRedacted: true, Records: []remote.Record{{RemoteID: "73", Binding: item.Binding, InScope: true}}}
				tc.change(&obs)
				// Removing the local item detaches this binding without changing
				// the evidence needed to report an outstanding attempt.
				detached := item
				detached.RemovalRequestedAt = time.Now()
				for _, sample := range []inventory.Item{item, detached} {
					r := Run{Target: "sub2api", Action: "preview"}
					pending, err := x.svc.reconcile(t.Context(), "sub2api", x.c, []inventory.Item{sample}, obs, true, &r)
					want := 1
					if tc.confirmed {
						want = 0
					}
					if err != nil || pending != want || len(r.ReceiptChecks) != want {
						t.Errorf("preview detached=%t pending=%d checks=%d, want %d, err=%v", !sample.RemovalRequestedAt.IsZero(), pending, len(r.ReceiptChecks), want, err)
					}
					checkPendingIntent(t, x, item)
				}
				r := Run{Target: "sub2api", Action: "observe"}
				read := func(o Summary) inventory.Item {
					t.Helper()
					input, err := x.repo.Get(t.Context(), item.ID)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := x.svc.reviewCurrentReceipts(t.Context(), r.Target, x.c, []inventory.Item{input}, o, false, &r); err != nil {
						t.Fatal(err)
					}
					got, err := x.repo.Get(t.Context(), item.ID)
					if err != nil {
						t.Fatal(err)
					}
					return got
				}
				got := read(obs)
				if !tc.confirmed {
					if got.State != stage || got.Revision != item.Revision {
						t.Fatalf("unconfirmed operation incorrectly promoted to %s", got.State)
					}
					checkPendingIntent(t, x, item)
					got = read(Summary{At: time.Now().UTC(), Complete: true, IdentitiesRedacted: true, Records: []remote.Record{{RemoteID: "73", Binding: item.Binding, InScope: true}}})
				}
				if got.State != "accepted" || got.Code != "remote_binding_confirmed" || got.RemoteID != "73" || got.Revision != item.Revision+1 ||
					x.f.creates+x.f.deletes+x.calls != 0 {
					t.Fatalf("later proof did not resolve the original operation once: %s", got.State)
				}
				// Losing visibility cannot turn an already confirmed save back
				// into an unanswered delivery or reserve another slot.
				if later := read(Summary{At: time.Now().UTC(), Complete: true, IdentitiesRedacted: true}); later.Revision != got.Revision {
					t.Fatal("confirmed save regressed")
				}
			})
		}
	}
}
