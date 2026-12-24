package replenish

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

func TestQuotaAdvanceCachedOwnerGuard(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.QuotaEnabled, p.TargetCount, p.AdvancePercent = true, 1, 100
	c := x.c
	now := time.Now().UTC()
	d, row := accountReceiptFixture("sub2api", c, "100", now.Add(-110*time.Minute))
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	row.Short.RemainingBP, row.Week.RemainingBP = 500, 500
	x.f.rows = []remote.Record{row}
	a := cachedOwnerFixture{sub2QuotaFixture{x.f}}
	live, err := a.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r := Run{OperationID: newID(), Target: "sub2api"}
	initial := Evaluate(p, live, time.Now())
	if _, err := x.svc.evaluateAdvance(t.Context(), "sub2api", p, c, &initial, sourceEvidence{}, time.Now()); err != nil || !initial.AdvanceLow || !initial.QuotaLow || initial.CountLow {
		t.Fatal("bad fixture", err, initial.AdvanceLow, initial.QuotaLow, initial.CountLow)
	}
	first := x.svc.newDeliveryCondition(t.Context(), "sub2api", p, c, &r, initial)
	if err := first.check(live); err != nil || first.advance != nil {
		t.Fatal("quota must take precedence", err)
	}
	r.quotaBeforeSend = first.quota
	second := x.svc.newDeliveryCondition(t.Context(), "sub2api", p, c, &r, initial)
	if err := second.check(live); !errors.Is(err, errSameQuotaReading) {
		t.Errorf("same owner observations passed the second preflight, comparator nil %v, error %v", r.quotaBeforeSend == nil, err)
	}
	if !r.capacity(p, initial).waitingForQuota(initial, r.quotaBeforeSend) {
		t.Error("loop skipped guard")
	}
}

func TestQuotaAdvanceCachedOwnerDispatch(t *testing.T) {
	for _, pref := range []string{AccountsFirst, CredentialsFirst} {
		t.Run(pref, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", pref, 2, 2, 1, 4, 6)
			p := f.policy
			p.QuotaEnabled, p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = true, true, 120, 20, 100
			var err error
			f.policy, err = f.x.svc.Save(t.Context(), f.target, p)
			if err != nil {
				t.Fatal(err)
			}
			stamp := time.Now().UTC().Add(-time.Minute)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := f.upstream
				if r.Method == http.MethodGet {
					u.mu.Lock()
					for _, row := range u.rows {
						row["credentials"] = map[string]any{"chatgpt_user_id": "owner", "chatgpt_account_id": "workspace"}
						row["extra"] = map[string]any{"codex_5h_used_percent": 95, "codex_7d_used_percent": 95, "codex_5h_reset_at": stamp.Add(5 * time.Hour), "codex_7d_reset_at": stamp.Add(7 * 24 * time.Hour), "codex_usage_updated_at": stamp}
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
			f.upstream.rows["first@example.invalid"] = map[string]any{"id": 1, "notes": d.Marker, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
			r := f.execute(t, "quota-advance")
			if r.InitialObservation == nil || !r.InitialObservation.AdvanceLow || !r.InitialObservation.QuotaLow || r.InitialObservation.CountLow {
				t.Fatal("fixture", r.Code, r.InitialObservation)
			}
			writes, _ := f.upstream.snapshot()
			if r.Code != "saved_waiting_quota_reading" || r.Dispatched != 1 || r.Accepted != 1 || len(writes) != 1 || len(r.AdvanceUploads) != 0 {
				t.Errorf("cached quota: before=%g after=%g code=%s dispatched=%d accepted=%d writes=%d advance=%d", r.InitialObservation.Percent, r.Observation.Percent, r.Code, r.Dispatched, r.Accepted, len(writes), len(r.AdvanceUploads))
			}
		})
	}
}
