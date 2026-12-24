package replenish

import (
	"context"
	"testing"

	remote "tosub2-go-port/internal/inventoryremote"
)

type visibleBlockedCreation struct{ *fixtureRemote }

func (f visibleBlockedCreation) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	id, err := f.fixtureRemote.Create(ctx, d)
	if err == nil && f.creates == 1 {
		f.rows[len(f.rows)-1].State = remote.Limited
	}
	return id, err
}

func TestCountReservationEndsWhenSavedAccountIsActuallyListed(t *testing.T) {
	x := setup(t)
	x.add(t, 2, true)
	x.c.Adapter = visibleBlockedCreation{x.f}
	x.p.TargetCount, x.p.RoundLimit, x.p.QuotaEnabled = 1, 2, false
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	r := x.act(t, "execute")
	if x.f.creates != 2 || r.Accepted != 2 || r.Observation.Normal != 1 {
		t.Fatalf("visible quota-blocked account reserved an unlisted slot: creates=%d saved=%d normal=%d code=%s", x.f.creates, r.Accepted, r.Observation.Normal, r.Code)
	}
}
