package console

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
)

// An all-record request must be explicit. Empty or misspelled fields from
// a selected-record request cannot silently expand it to the whole directory.
func TestAccountObservationRefreshRequiresUnambiguousScope(t *testing.T) {
	for _, feature := range []string{"quality", "insights"} {
		t.Run(feature, func(t *testing.T) {
			var s *Server
			var calls *atomic.Int32
			var eligible []string
			var unavailable string
			var idle func() bool
			if feature == "quality" {
				s, calls = qualityAPIFixture(t, nil)
				enableQualityAPI(t, s)
				eligible = []string{"normal-10", "second-20"}
				unavailable = "unavailable"
				idle = func() bool {
					status := s.quality.Service.Status()
					return status.Active == 0 && status.Queued == 0
				}
			} else {
				f := newAccountInsightAPIFixture(t, nil)
				s, calls = f.server, &f.calls
				eligible = []string{"synthetic-first", "synthetic-second"}
				unavailable = "synthetic-busy"
				idle = func() bool {
					status := s.insights.Status()
					return status.Active == 0 && status.Queued == 0
				}
			}
			path := "/api/account-" + feature + "/refresh"
			invalid := []string{
				`{"ids":["` + eligible[0] + `"]}`,
				`{"ids":["` + eligible[0] + `"],"authorizationRevisions":{}}`,
				`{"ids":["` + eligible[0] + `"],"authorizationRevisions":{"` + eligible[0] + `":"r1"}}`,
				`{"all":true,"accountVersions":{}}`,
				`{"ids":["` + eligible[0] + `"],"accountVersions":{}}`,
				`{"ids":["` + eligible[0] + `"],"accountVersions":{"` + eligible[0] + `":"v"}}`,
				`{"ids":["` + eligible[0] + `"],"accountVersions":{"` + eligible[1] + `":"v"},"authorizationRevisions":{"` + eligible[0] + `":"r"}}`,
				`{"ids":["` + eligible[0] + `"],"accountVersions":{"` + eligible[0] + `":null},"authorizationRevisions":{"` + eligible[0] + `":"r"}}`,
				`{"ids":["` + eligible[0] + `"],"accountVersions":{"` + eligible[0] + `":"v","` + eligible[0] + `":"v2"},"authorizationRevisions":{"` + eligible[0] + `":"r"}}`,
				`{"ids":["` + eligible[0] + `"],"authorizationRevisions":{"` + eligible[0] + `":"r","` + eligible[0] + `":"r2"}}`,
				`{"all":true,"ids":[]}`, `{"all":true,"ids":null}`, `{"all":true,"ids":["` + eligible[0] + `"]}`,
				`{"all":true,"authorizationRevisions":{}}`, `{"all":true,"authorizationRevisions":null}`,
				`{"all":true,"authorizationRevisions":{"` + eligible[0] + `":"r1"}}`,
				`{"all":true,"id":"` + eligible[0] + `"}`, `{"all":true,"jobIds":[]}`, `{"all":true,"IDS":[]}`,
				`{"all":true,"all":false}`, `{"all":true,"ALL":false}`, `{"all":true,"ids":[],"Ids":["` + eligible[0] + `"]}`,
				`{"all":null,"ids":["` + eligible[0] + `"]}`, `{"ids":["` + eligible[0] + `"],"authorizationRevisions":null}`,
				`{"ids":["` + eligible[0] + `"],"authorizationRevisions":{"` + eligible[1] + `":"r1"}}`,
				`{"all":false,"ids":[]}`, `{"all":false}`, `{"ids":[null]}`, `{}`,
			}
			if feature == "insights" {
				// Keep the existing typed request decoder's nested alias check.
				invalid = append(invalid, `{"ids":["synthetic-first","SYNTHETIC-FIRST"],"authorizationRevisions":{"synthetic-first":"synthetic-first-v1","SYNTHETIC-FIRST":"r2"}}`)
			}
			for _, body := range invalid {
				if w := accountInsightAPIRequest(s, http.MethodPost, path, body); w.Code != http.StatusBadRequest {
					t.Fatalf("ambiguous scope %s got HTTP %d", body, w.Code)
				}
			}
			if !idle() || calls.Load() != 0 {
				t.Fatal("rejected request dispatched work")
			}
			// An unavailable account still has a directory identity. Selecting
			// it twice must not expand the request to eligible accounts.
			type receipt struct {
				Accepted []string
				Skipped  []struct{ ID string }
			}
			body := selectedObservationRequest(unavailable, unavailable)
			body["all"] = false
			w := accountInsightAPIRequest(s, http.MethodPost, path, accountInsightJSON(t, body))
			var selected receipt
			if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &selected) != nil || len(selected.Accepted) != 0 ||
				len(selected.Skipped) != 1 || selected.Skipped[0].ID != unavailable || !idle() || calls.Load() != 0 {
				t.Fatal("selected scope did not return a single skip", w.Code)
			}
			w = accountInsightAPIRequest(s, http.MethodPost, path, `{"all":true}`)
			var all receipt
			if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &all) != nil || !slices.Equal(all.Accepted, eligible) {
				t.Fatal("explicit all did not admit exactly the eligible accounts", w.Code)
			}
			waitAccountInsightAPI(t, idle)
			if calls.Load() != 2 {
				t.Fatal("unexpected number of executed observations", calls.Load())
			}
		})
	}
}
