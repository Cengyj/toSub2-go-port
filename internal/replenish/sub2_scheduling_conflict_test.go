package replenish

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

// A scheduling block has its own clock. Identity contradictions veto
// cleanup regardless of whether that clock is still running.
func TestSub2SchedulingBlockWithConflictingGrant(t *testing.T) {
	u := newMixedSourceUpstream("sub2api", 0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { u.serve(t, w, r) }))
	server.Config.SetKeepAlivesEnabled(false)
	t.Cleanup(server.Close)
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		end := now.Add(time.Second)
		cases := []struct {
			name     string
			status   int
			disabled bool
		}{
			{"member conflict", 401, false},
			{"another client", 401, false},
			{"scheduling off", 401, true},
			{"payment block", 402, false},
			{"other account block", 403, false},
			{"unconfirmed rate limit", 429, false},
			{"no diagnostic", 0, false},
			{"unrecognized reason", 0, false},
		}
		u.mu.Lock()
		for n, tc := range cases {
			row := map[string]any{"id": n + 1, "type": "oauth", "platform": "openai", "group_ids": []int{}, "status": "active", "schedulable": !tc.disabled}
			if tc.name != "no diagnostic" {
				row["credentials"] = map[string]any{"chatgpt_user_id": "one"}
				row["extra"] = map[string]any{"chatgpt_user_id": "two"}
				row["temp_unschedulable_until"] = end
				row["temp_unschedulable_reason"] = "OAuth 401: synthetic"
				switch tc.name {
				case "another client":
					row["credentials"] = map[string]any{"client_id": "other"}
				case "payment block", "other account block", "unconfirmed rate limit":
					row["temp_unschedulable_reason"] = `{"scope":"account","status_code":` + strconv.Itoa(tc.status) + "}"
				case "unrecognized reason":
					row["temp_unschedulable_reason"] = "ignored 401"
				}
			}
			u.rows[strconv.Itoa(n+1)] = row
		}
		u.mu.Unlock()
		adapter, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		observe := func() remote.Observation {
			t.Helper()
			list, err := adapter.Observe(t.Context())
			if err != nil || !list.Complete || len(list.Records) != len(cases) {
				t.Fatal("listing failed", err)
			}
			return list
		}
		first := observe()
		for n, row := range first.Records {
			if row.UpstreamStatus != cases[n].status || remote.Sub2CleanupEligible(row, now) || row.CleanupProof != "" || !row.ProofAt.IsZero() {
				t.Fatalf("%s: conflicting evidence granted cleanup or lost the diagnostic", cases[n].name)
			}
			if cases[n].status != 0 && cases[n].status != 429 && row.CleanupStatus != "unavailable" {
				t.Fatalf("%s: unexpected cleanup status %s", cases[n].name, row.CleanupStatus)
			}
			if err := adapter.Delete(t.Context(), row); !errors.Is(err, remote.ErrUnsent) {
				t.Fatal("cleanup entered transport", err)
			}
		}
		time.Sleep(time.Second)
		fresh := observe()
		p := DefaultPolicy()
		p.TargetCount = 1
		for n, tc := range cases {
			evaluateOne := func(o remote.Observation, at time.Time) Summary {
				o.Records = o.Records[n : n+1]
				return Evaluate(p, o, at)
			}
			before := evaluateOne(first, end.Add(-time.Nanosecond))
			at := evaluateOne(first, end)
			after := evaluateOne(fresh, end)
			if !before.CountComplete || before.CountLow != (tc.status != 0) || at.CountComplete != (tc.status == 0 || tc.disabled) ||
				at.CountLow != tc.disabled || !after.CountComplete || after.CountLow != tc.disabled || fresh.Records[n].UpstreamStatus != 0 {
				t.Errorf("%s: before=%s boundary=%s new listing=%s", tc.name, before.Reason, at.Reason, after.Reason)
			}
		}
		if writes, reads := u.snapshot(); len(writes) != 0 || reads != 2 {
			t.Fatalf("reads=%d writes=%d", reads, len(writes))
		}
	})
}

// Schema 2 retained the account-level status but once lost the cutoff
// when grant validation failed before the row's state could be updated.
func TestSub2SchedulingLegacyConflict(t *testing.T) {
	x := setup(t)
	p := DefaultPolicy()
	p.ConfigRevision, p.TargetCount = x.c.Revision, 1
	if _, err := x.svc.Save(t.Context(), "sub2api", p); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := remote.Record{RemoteID: "1", InScope: true, ObservedAt: now, Source: "sub2_scoped_account",
		State: remote.Unknown, Reason: "scoped_grant_redacted", UpstreamStatus: 401, CleanupStatus: "unavailable",
		Account: &remote.AccountSettings{Status: "active", Schedulable: new(true)}}
	saved := storedObservation{Schema: 2, Revision: x.c.Revision, SelectionIdentityChecked: true, SelectionDigests: map[string]string{}, ProjectMarkerDigests: map[string]string{}, Summary: Summary{
		SourceScope: SourceAll, At: now, Complete: true, IdentitiesRedacted: true, CountComplete: true, EligibleRecords: new(1), Reason: "satisfied",
		CountBasis: "eligible_oauth_records", QuotaBasis: sumQuotaBasis, ObservedRecords: new(1),
		Records: []remote.Record{old},
	}}
	if err := commit(t.Context(), x.svc.path("sub2api", "observation"), saved); err != nil {
		t.Fatal(err)
	}
	prior := x.svc
	if err := prior.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var err error
	x.svc, err = New(prior.dataRoot, x.repo, prior.deps)
	if err != nil {
		t.Fatal(err)
	}
	state, err := x.svc.Status("sub2api")
	if err != nil || state.Observation == nil {
		t.Fatal("legacy snapshot unavailable", err)
	}
	v := state.Observation
	if v.CountComplete || v.CountLow || v.policyCount() != 0 || v.Reason != "count_incomplete" {
		t.Errorf("legacy diagnostic without a deadline gave a definite answer: %s count=%d", v.Reason, v.policyCount())
	}
	for _, tc := range []struct {
		status         int
		cleanup        string
		enabled, known bool
		count          int
	}{
		{401, "unavailable", true, false, 0}, {402, "unavailable", true, false, 0}, {403, "unavailable", true, false, 0},
		{401, "unavailable", false, true, 0}, {0, "unavailable", true, true, 1}, {401, "", true, true, 1}, {500, "unavailable", true, true, 1},
	} {
		row := old
		row.UpstreamStatus, row.CleanupStatus = tc.status, tc.cleanup
		row.Account = &remote.AccountSettings{Status: "active", Schedulable: new(tc.enabled)}
		o := remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: true, Records: []remote.Record{row}}
		got := Evaluate(p, o, now)
		if got.CountComplete != tc.known || got.policyCount() != tc.count || got.CountLow != (tc.known && tc.count == 0) {
			t.Errorf("status %d cleanup %q enabled=%v: %s count=%d", tc.status, tc.cleanup, tc.enabled, got.Reason, got.policyCount())
		}
	}
}
