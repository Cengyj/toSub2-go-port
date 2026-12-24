package inventoryremote

import (
	"context"
	"net/http"
	"testing"
)

type repeatingObservation struct {
	Adapter
	obs Observation
}

func (a repeatingObservation) Observe(context.Context) (Observation, error) { return a.obs, nil }

func TestObservationSnapshotIsolation(t *testing.T) {
	cpa := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case credentialsPath:
			cpaPage(w, r, []map[string]any{cpaFile(1)})
		case cpaUsagePath:
			forward(w, http.StatusOK, whamBody(readForward(t, r)))
		default:
			t.Errorf("unexpected read %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	sub := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		subPage(t, w, r, []map[string]any{subRow(1)})
	}, 2)
	shared := repeatingObservation{obs: Observation{Complete: true, Records: []Record{{RemoteID: "1", InScope: true}}}}
	for name, adapter := range map[string]Adapter{"cpa": cpa, "sub2api": sub, "shared": shared} {
		t.Run(name, func(t *testing.T) {
			read := func() []Record {
				obs, err := ObserveSnapshot(t.Context(), adapter)
				if err != nil || !obs.Complete || len(obs.Records) != 1 || !obs.Records[0].InScope {
					t.Fatalf("incomplete or previously modified observation: %v", err)
				}
				return obs.Records
			}
			first, next := read(), read()
			first[0].InScope = false
			first[0].State = Stale
			if !next[0].InScope || next[0].State == Stale || !shared.obs.Records[0].InScope {
				t.Fatal("one observation changed another")
			}
		})
	}
}
