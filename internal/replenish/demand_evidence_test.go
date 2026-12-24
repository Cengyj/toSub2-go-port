package replenish

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

func temporarySub2Row(now, end time.Time, status int) remote.Record {
	on := true
	row := remote.Record{RemoteID: "1", Source: "sub2_scoped_account", ObservedAt: now, InScope: true,
		Account: &remote.AccountSettings{Status: "active", Schedulable: &on}, UpstreamStatus: status,
		State: remote.Limited, Reason: "upstream_429"}
	if status == 401 {
		row.State, row.Reason = remote.Rejected, "remote_oauth_401_cooldown"
	}
	if !end.IsZero() {
		row.SchedulingBlockUntil = &end
	}
	return row
}

func TestDemandSub2TemporaryBlocks(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	end := now.Add(time.Second)
	p := DefaultPolicy()
	p.TargetCount, p.QuotaEnabled = 1, true
	for _, status := range []int{401, 429} {
		for _, tc := range []struct {
			name       string
			old, known bool
		}{
			{"temporary", false, false}, {"legacy temporary", true, false},
			{"legacy untimed", true, true}, {"legacy fingerprint", true, false},
			{"scheduling disabled", false, true},
			{"manager error", false, true}, {"outside scope", false, true},
		} {
			until := end
			if tc.old {
				until = time.Time{}
			}
			row := temporarySub2Row(now, until, status)
			row.Short = remote.Window{Status: "known", Source: remote.Sub2QuotaSnapshotSource, RemainingBP: 500, UpdatedAt: now, ValidUntil: now.Add(time.Minute)}
			row.Week, row.QuotaID = row.Short, "owner"
			switch tc.name {
			case "legacy untimed":
				row.Reason = "remote_account_http_error"
			case "legacy fingerprint":
				row.Reason, row.CleanupProof = "remote_account_http_error", "sub2_account_cooldown:synthetic"
				if status == 429 {
					row.CleanupProof = "sub2_account_quota:synthetic"
				}
			case "scheduling disabled":
				*row.Account.Schedulable = false
			case "manager error":
				row.Account.Status = "error"
			case "outside scope":
				row.InScope = false
			}
			o := remote.Observation{Complete: true, IdentitiesRedacted: true, ObservedAt: now, Records: []remote.Record{row}}
			before := Evaluate(p, o, end.Add(-time.Nanosecond))
			if before.CountLow != (!tc.old || tc.known) || before.QuotaLow != (row.InScope && before.CountLow) {
				t.Errorf("%d %s before deadline: %s", status, tc.name, before.Reason)
			}
			if !tc.old && !statusDeadline(&before, now).Equal(end) {
				t.Errorf("%d %s: retained conditional response beyond cooldown", status, tc.name)
			}
			for _, at := range []time.Time{end, end.Add(time.Nanosecond)} {
				after := Evaluate(p, o, at)
				if after.CountComplete != tc.known || after.CountLow != tc.known || after.QuotaLow != (row.InScope && tc.known) ||
					after.policyCount() != 0 || o.Records[0].State != row.State {
					t.Errorf("%d %s at deadline: %s count=%d complete=%v/%v", status, tc.name, after.Reason, after.policyCount(), after.CountComplete, after.QuotaComplete)
				}
			}
		}
	}
	// A legacy grant-health result does not establish a temporary scheduling
	// block. Redacted lists still count the independently active account.
	legacy := temporarySub2Row(now, time.Time{}, 0)
	legacy.State, legacy.Reason = remote.Stale, "health_observation_stale"
	o := remote.Observation{Complete: true, IdentitiesRedacted: true, ObservedAt: now, Records: []remote.Record{legacy}}
	if got := Evaluate(p, o, end); !got.CountComplete || got.policyCount() != 1 || got.QuotaLow {
		t.Error("legacy grant health changed an independent account status", got.Reason)
	}
}

func TestDemandSub2TemporaryStatusAndPreview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := setup(t)
		x.c.Adapter = selectedDeleteFixture{x.f}
		p := DefaultPolicy()
		p.TargetCount, p.ConfigRevision = 1, x.c.Revision
		p, err := x.svc.Save(t.Context(), "sub2api", p)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		x.f.rows = []remote.Record{temporarySub2Row(now, now.Add(time.Second), 429)}
		preview := func() Run {
			t.Helper()
			r, err := x.svc.Act(t.Context(), "sub2api", "preview", newID(), p.Revision, x.c.Revision)
			if err != nil || r.Observation == nil || r.Dispatched != 0 || x.f.creates != 0 || x.f.deletes != 0 {
				t.Fatal("preview", r.Code, err)
			}
			return r
		}
		if r := preview(); !r.Observation.CountLow {
			t.Fatal("expected known deficit before cooldown ended", r.Code)
		}
		previous := x.svc
		if err := previous.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		x.svc, err = New(previous.dataRoot, x.repo, previous.deps)
		if err != nil {
			t.Fatal(err)
		}
		body, tag, err := x.svc.StatusJSON(t.Context(), "sub2api", [32]byte{})
		var state Status
		if err != nil || json.Unmarshal(body, &state) != nil || state.Observation == nil || !state.Observation.CountLow {
			t.Fatal("first stored read lost cooldown", err)
		}
		time.Sleep(time.Second) // virtual time
		body, next, err := x.svc.StatusJSON(t.Context(), "sub2api", tag)
		if err != nil || body == nil || next == tag || json.Unmarshal(body, &state) != nil ||
			state.Observation == nil || state.Observation.CountComplete || state.Observation.Reason != "count_incomplete" {
			t.Error("conditional status hid cooldown expiry", body == nil, next == tag, err)
		}
		r := Run{Target: "sub2api"}
		check := x.svc.newDeliveryCondition(t.Context(), r.Target, p, x.c, &r, Summary{CountLow: true})
		live, err := x.c.Adapter.Observe(t.Context())
		if err != nil || check.check(live) != conditionUnavailable("count_incomplete") || !check.checked {
			t.Error("expired cooldown allowed delivery", err)
		}
		if r := preview(); r.Observation.CountComplete || r.Planned != 0 || r.Code != "count_incomplete" {
			t.Error("expired cooldown still allowed a plan", r.Code)
		}
		x.f.rows[0] = remote.Record{RemoteID: "1", InScope: true, ObservedAt: time.Now().UTC(), State: remote.Unknown, Account: x.f.rows[0].Account}
		if r := preview(); !r.Observation.CountComplete || r.Observation.policyCount() != 1 || r.Observation.CountLow {
			t.Fatal("fresh listing did not clear hold", r.Code)
		}
	})
}

func TestDemandQuotaEvidenceProgress(t *testing.T) {
	now := time.Now().UTC()
	stamp := now.Add(-time.Minute)
	on := true
	for _, target := range []string{"sub2api", "cpa"} {
		p := DefaultPolicy()
		p.QuotaEnabled, p.TargetCount = true, 1
		sub2 := target == "sub2api"
		w := remote.Window{Status: "known", Source: "cpa_codex_wham", UpdatedAt: stamp, ValidUntil: now.Add(time.Minute)}
		if sub2 {
			w.Source = remote.Sub2QuotaSnapshotSource
		}
		latest := remote.Record{RemoteID: "1", ObservedAt: now, State: remote.Normal, InScope: true, Short: w, Week: w, QuotaID: "owner"}
		latest.Short.RemainingBP, latest.Week.RemainingBP = 500, 9000
		if sub2 {
			latest.Account, latest.State = &remote.AccountSettings{Status: "active", Schedulable: &on}, remote.Unknown
		}
		earlier := latest
		earlier.RemoteID = "2"
		earlier.Short.UpdatedAt, earlier.Week.UpdatedAt = stamp.Add(-time.Second), stamp.Add(-time.Second)
		observe := func(rows ...remote.Record) remote.Observation {
			return remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: sub2, Records: rows}
		}
		for _, tc := range []struct {
			name string
			wait bool
		}{
			{"older alias disappears", true}, {"latest alias disappears", true},
			{"unchanged timestamp changed value", true}, {"unchanged timestamp changed minimum", true},
			{"new alias older measurement", true}, {"newer short", false}, {"newer week", false},
			{"new owner", false}, {"independent count", false},
		} {
			p.TargetCount = 1
			prior, live := observe(latest), observe(latest)
			row := &live.Records[0]
			switch tc.name {
			case "older alias disappears":
				prior = observe(latest, earlier)
			case "latest alias disappears":
				prior, live = observe(earlier, latest), observe(earlier)
			case "unchanged timestamp changed value":
				row.Week.RemainingBP = 8000
			case "unchanged timestamp changed minimum":
				row.Short.RemainingBP = 400
			case "new alias older measurement":
				live = observe(latest, earlier)
			case "newer short":
				row.Short.UpdatedAt = stamp.Add(time.Second)
			case "newer week":
				row.Week.UpdatedAt = stamp.Add(time.Second)
			case "new owner":
				row.QuotaID = "another"
			case "independent count":
				p.TargetCount = 2
			}
			initial, got := Evaluate(p, prior, now), Evaluate(p, live, now)
			if !initial.QuotaLow || !got.QuotaLow || got.CountLow != (tc.name == "independent count") {
				t.Fatalf("%s %s: %s to %s", target, tc.name, initial.Reason, got.Reason)
			}
			r := Run{Target: target}
			r.recordQuotaBaseline(initial.quotaReadings())
			r.checkpointRound()
			if len(r.QuotaCheckpoint) != 2 {
				t.Errorf("%s %s: retained %d samples for one owner", target, tc.name, len(r.QuotaCheckpoint))
			}
			// Old checkpoints may retain every alias in an arbitrary order.
			old := []RoundQuotaReading{{"owner", w.Source, 0, earlier.Short.UpdatedAt, 500}, {"owner", w.Source, 1, earlier.Week.UpdatedAt, 9000}}
			for _, restored := range []Run{r, {Target: target, QuotaCheckpoint: append(old, r.QuotaCheckpoint...)}, {Target: target, QuotaCheckpoint: append(r.QuotaCheckpoint, old...)}} {
				if restored.quotaBeforeSend == nil {
					restored.restoreRound()
				}
				wait := restored.roundStop(p, got, restored.capacity(p, got)) == "saved_waiting_quota_reading"
				var service Service
				check := service.newDeliveryCondition(t.Context(), target, p, Connection{}, &restored, got)
				err := check.check(live)
				if wait != tc.wait || tc.wait && err != errSameQuotaReading || !tc.wait && err != nil {
					t.Errorf("%s %s quotaLow=%v wait=%v preflight=%v", target, tc.name, got.QuotaLow, wait, err)
				}
			}
		}
	}
}

// The manager can merge the two windows independently. A newer short
// window can justify one save while an older weekly alias remains visible.
func TestDemandQuotaIndependentWindowProgress(t *testing.T) {
	now := time.Now().UTC()
	t0, t1, t2 := now.Add(-3*time.Minute), now.Add(-2*time.Minute), now.Add(-time.Minute)
	p := DefaultPolicy()
	p.TargetCount, p.QuotaEnabled = 1, true
	var service Service
	live := func(owner string, short, week time.Time) remote.Observation {
		w := remote.Window{Status: "known", Source: remote.Sub2QuotaSnapshotSource, RemainingBP: 500, UpdatedAt: short, ValidUntil: now.Add(time.Minute)}
		row := remote.Record{RemoteID: "1", ObservedAt: now, InScope: true, State: remote.Unknown, QuotaID: owner,
			Account: &remote.AccountSettings{Status: "active", Schedulable: new(true)}, Short: w, Week: w}
		row.Week.UpdatedAt, row.Week.RemainingBP = week, 9000
		return remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: true, Records: []remote.Record{row}}
	}
	r := Run{Target: "sub2api"}
	for _, o := range []remote.Observation{live("owner", t1, t1), live("owner", t2, t0)} {
		check := service.newDeliveryCondition(t.Context(), r.Target, p, Connection{}, &r, Evaluate(p, o, now))
		if err := check.check(o); err != nil {
			t.Fatal("independent progress did not release the quota hold", err)
		}
		r.recordQuotaBaseline(check.quota)
	}
	r.checkpointRound()
	resumed := Run{Target: r.Target, QuotaCheckpoint: r.QuotaCheckpoint}
	resumed.restoreRound()
	for _, tc := range []struct {
		owner string
		week  time.Time
		want  error
	}{
		{"owner", t1, errSameQuotaReading}, {"owner", t2, nil}, {"another", t1, nil},
	} {
		o := live(tc.owner, t2, tc.week)
		check := service.newDeliveryCondition(t.Context(), resumed.Target, p, Connection{}, &resumed, Evaluate(p, o, now))
		if err := check.check(o); err != tc.want {
			t.Errorf("owner=%s week=%v: got %v want %v", tc.owner, tc.week, err, tc.want)
		}
	}
}

func TestDemandQuotaAlternatingEvidence(t *testing.T) {
	now := time.Now().UTC()
	stamp := now.Add(-time.Minute)
	for _, target := range []string{"sub2api", "cpa"} {
		for _, single := range []bool{false, true} {
			name := "alternating eligible owner"
			if single {
				// The adapters currently produce two windows. The policy also
				// accepts one applicable window in compatible observations.
				name = "alternating applicable window"
			}
			t.Run(target+"/"+name, func(t *testing.T) {
				p := DefaultPolicy()
				p.CountEnabled, p.QuotaEnabled, p.TargetCount = false, true, 1
				list := func(second bool, at time.Time) remote.Observation {
					o := remote.Observation{ObservedAt: now, Complete: true, IdentitiesRedacted: target == "sub2api"}
					for n, id := range []string{"1", "2"} {
						active := single || (n == 1) == second
						w := remote.Window{Status: "known", Source: "cpa_codex_wham", RemainingBP: 500, UpdatedAt: at, ValidUntil: now.Add(time.Minute)}
						row := remote.Record{InScope: true, RemoteID: id, QuotaID: "owner-" + id, ObservedAt: now, State: remote.Normal}
						if o.IdentitiesRedacted {
							row.State, w.Source = remote.Unknown, remote.Sub2QuotaSnapshotSource
							row.Account = &remote.AccountSettings{Status: "active", Schedulable: &active}
						} else if !active {
							row.State = remote.Disabled
						}
						row.Short, row.Week = w, w
						if single {
							if second {
								row.Short.Status = "not_applicable"
							} else {
								row.Week.Status = "not_applicable"
							}
						}
						o.Records = append(o.Records, row)
						if single {
							break
						}
					}
					return o
				}
				var service Service
				r := Run{Target: target}
				check := func(o remote.Observation, wait bool) quotaBaseline {
					t.Helper()
					summary := Evaluate(p, o, now)
					if !summary.QuotaLow || summary.policyCount() != 1 || summary.Percent != 5 {
						t.Fatal("unexpected observed quota", summary.Reason, summary.Percent)
					}
					held := r.roundStop(p, summary, r.capacity(p, summary)) == "saved_waiting_quota_reading"
					condition := service.newDeliveryCondition(t.Context(), target, p, Connection{}, &r, summary)
					err := condition.check(o)
					if held != wait || wait && err != errSameQuotaReading || !wait && err != nil {
						t.Errorf("saves=%d held=%t preflight=%v want wait=%t", r.Accepted, held, err, wait)
					}
					return condition.quota
				}
				first, second := list(false, stamp), list(true, stamp)
				for _, o := range []remote.Observation{first, second} {
					check(o, false) // a check without a save cannot consume a reading
					r.recordQuotaBaseline(check(o, false))
					r.Accepted++
					r.Dispatched++
				}
				check(first, true)
				r.checkpointRound()
				raw, err := json.Marshal(r)
				r = Run{}
				if err != nil || json.Unmarshal(raw, &r) != nil {
					t.Fatal("checkpoint failed")
				}
				r.restoreRound()
				check(first, true)
				check(second, true)
				check(list(false, stamp.Add(time.Second)), false)
				p.CountEnabled, p.TargetCount = true, 2
				check(first, false)
				if r.Dispatched != 2 || r.Accepted != 2 {
					t.Fatal("preflight changed receipt counts")
				}
			})
		}
	}
}

func TestDemandQuotaCheckpointBudget(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	// Exercise the actual wire shape without constructing a full-size pool.
	widest := RoundQuotaReading{strings.Repeat("a", 64), remote.Sub2QuotaSnapshotSource, 1, now.Add(time.Nanosecond), 10000}
	entry, err := json.Marshal(widest)
	if err != nil || (len(entry)+1)*maxQuotaCheckpointKeys > maxMetadataSize*3/4 {
		t.Fatal("checkpoint exceeds its share of the run journal", len(entry), err)
	}
	at := func(n int) time.Time { return now.Add(time.Duration(n) * time.Second) }
	merge := func(r *Run, samples map[string]int) {
		incoming := make(quotaBaseline)
		for owner, n := range samples {
			incoming[quotaWindow{owner, "sample", 0}] = quotaReading{at(n), 500}
		}
		r.mergeQuotaReadings(incoming, 2)
	}
	var r Run
	merge(&r, map[string]int{"A": 0})
	merge(&r, map[string]int{"A": 1, "B": 0})
	if r.QuotaOmittedThrough != nil || len(r.quotaBeforeSend) != 2 {
		t.Fatal("updates to known windows used new slots")
	}
	merge(&r, map[string]int{"A": 2, "C": 3, "D": 4})
	merge(&r, map[string]int{"C": 2}) // a later save may have an independent count gap
	r.checkpointRound()
	if len(r.QuotaCheckpoint) != 2 || r.QuotaOmittedThrough == nil || !r.QuotaOmittedThrough.Equal(at(4)) {
		t.Fatal("unbounded checkpoint or missing cutoff")
	}
	raw, err := json.Marshal(r)
	var restored Run
	if err != nil || json.Unmarshal(raw, &restored) != nil {
		t.Fatal("checkpoint failed")
	}
	restored.restoreRound()
	for _, tc := range []struct {
		owner string
		stamp int
		wait  bool
	}{
		{"A", 2, true}, {"A", 3, false}, {"B", 1, false}, {"C", 3, true}, {"D", 4, true}, {"D", 5, false},
	} {
		row := remote.Record{InScope: true, State: remote.Normal, QuotaID: tc.owner,
			Short: remote.Window{Status: "known", Source: "sample", UpdatedAt: at(tc.stamp), RemainingBP: 500}}
		o := Summary{QuotaLow: true, Records: []remote.Record{row}}
		slots := restored.capacity(DefaultPolicy(), o)
		if slots.waitingForQuota(o, restored.quotaBeforeSend) != tc.wait {
			t.Errorf("%s at %d wait=%v", tc.owner, tc.stamp, tc.wait)
		}
		slots.countGap = 1
		if slots.waitingForQuota(o, restored.quotaBeforeSend) {
			t.Fatal("budget blocked independent count")
		}
	}
	restored.recordQuotaBaseline(nil)
	restored.checkpointRound()
	if restored.QuotaOmittedThrough != nil || restored.QuotaCheckpoint != nil {
		t.Fatal("independent non-quota save retained previous guard")
	}
	merge(&restored, map[string]int{"X": 0, "Y": 1, "Z": 2})
	restored.checkpointRound()
	if restored.QuotaCheckpoint == nil || len(restored.QuotaCheckpoint) > 2 || restored.QuotaOmittedThrough == nil || !restored.QuotaOmittedThrough.Equal(at(2)) {
		t.Fatal("oversize first batch lost its cutoff")
	}
}

// An upstream Date or Age can precede the manager listing. A rejection no
// longer proves zero usable capacity when its own health evidence expires.
func TestDemandExpiresIndependentHealthEvidence(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	end := now.Add(time.Second)
	p := DefaultPolicy()
	p.TargetCount, p.QuotaEnabled = 1, true
	for _, tc := range []struct {
		state, reason string
		fromList      bool
	}{
		{remote.Limited, "upstream_429", false},
		{remote.Rejected, "upstream_401", false},
		{remote.Invalid, "terminal_renewal_and_current_401", false},
		{remote.Limited, "remote_quota_blocked", true},
		{remote.Disabled, "manager_disabled", true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			for _, inScope := range []bool{true, false} {
				row := remote.Record{InScope: inScope, RemoteID: "a", ObservedAt: end.Add(-remote.ObservationTTL), State: tc.state, Reason: tc.reason}
				o := remote.Observation{Complete: true, ObservedAt: now, Records: []remote.Record{row}}
				before := Evaluate(p, o, end.Add(-time.Nanosecond))
				if !before.CountLow || !before.QuotaLow || before.Records[0].State != tc.state {
					t.Fatal("fresh observation lost", before.Reason)
				}
				deadline := end
				if tc.fromList {
					deadline = now.Add(remote.ObservationTTL)
				}
				if got := statusDeadline(&before, now); !got.Equal(deadline) {
					t.Errorf("inScope=%v: conditional status valid until %v, want %v", inScope, got, deadline)
				}
				for _, at := range []time.Time{end, end.Add(time.Nanosecond)} {
					after := Evaluate(p, o, at)
					known := !inScope || tc.fromList
					wantState := remote.Stale
					if tc.fromList {
						wantState = tc.state
					}
					if after.CountComplete != known || after.QuotaComplete != known || after.CountLow != known || after.QuotaLow != known ||
						after.Records[0].State != wantState || o.Records[0].State != tc.state {
						t.Errorf("inScope=%v: %s row=%s complete=%t/%t low=%t/%t", inScope, after.Reason, after.Records[0].State,
							after.CountComplete, after.QuotaComplete, after.CountLow, after.QuotaLow)
					}
				}
				o.Records[0].ObservedAt = end
				if after := Evaluate(p, o, end); !after.CountLow || !after.QuotaLow {
					t.Fatal("fresh evidence did not release the hold")
				}
			}
		})
	}
}

func TestDemandExpiresMeasuredQuotaBlock(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	reset := now.Add(time.Second)
	p := DefaultPolicy()
	p.TargetCount, p.QuotaEnabled = 1, true
	for _, tc := range []struct {
		name         string
		week         int
		stillBlocked bool
	}{
		{"only zero resets", 8000, false},
		{"weekly zero remains", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			short := remote.Window{Status: "known", UpdatedAt: now, ValidUntil: reset}
			week := remote.Window{Status: "known", RemainingBP: tc.week, UpdatedAt: now, ValidUntil: now.Add(remote.ObservationTTL)}
			row := remote.Record{RemoteID: "a", InScope: true, ObservedAt: now, State: remote.Limited, Reason: "upstream_quota_exhausted",
				Short: short, Week: week, UpstreamStatus: 200}
			o := remote.Observation{Complete: true, ObservedAt: now, Records: []remote.Record{row}}
			before := Evaluate(p, o, reset.Add(-time.Nanosecond))
			if !before.CountLow || !before.QuotaLow || !statusDeadline(&before, now).Equal(reset) {
				t.Fatal("fresh zero measurement not respected", before.Reason)
			}
			after := Evaluate(p, o, reset)
			if after.CountLow != tc.stillBlocked || after.QuotaLow != tc.stillBlocked || after.CountComplete != tc.stillBlocked || after.QuotaComplete != tc.stillBlocked {
				t.Fatal("unexpected capacity at reset", after.Reason, after.CountLow, after.QuotaLow)
			}
		})
	}
}

// Each active row is a separate Sub2API account. CPA counts one normal
// identity. Both need consistent evidence for each window of a quota owner.
func TestDemandDistinguishesConflictingQuotaSamples(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	stamp := now.Add(-time.Minute)
	on := true
	for _, target := range []string{"cpa", "sub2api"} {
		for _, tc := range []struct {
			name        string
			short, week int
			complete    bool
		}{
			{"identical", 500, 8000, true},
			{"same minimum", 8000, 500, false},
			{"week conflict", 500, 7000, false},
			{"distinct samples", 500, 7000, true},
			{"other minimum", 400, 8000, false},
			{"distinct owner", 8000, 500, true},
			{"other group", 8000, 500, true},
			{"disabled", 8000, 500, true},
			{"nonadjacent conflict", 500, 7000, false},
		} {
			t.Run(target+"/"+tc.name, func(t *testing.T) {
				p := DefaultPolicy()
				p.QuotaEnabled, p.ThresholdPercent = true, 10
				sub2 := target == "sub2api"
				w := remote.Window{Status: "known", Source: "test", UpdatedAt: stamp, ValidUntil: stamp.Add(remote.ObservationTTL)}
				if sub2 {
					w.Source = remote.Sub2QuotaSnapshotSource
				}
				first := remote.Record{InScope: true, RemoteID: "1", QuotaID: "owner", State: remote.Normal, ObservedAt: now,
					Account: &remote.AccountSettings{Status: "active", Schedulable: &on}, Short: w, Week: w}
				first.Short.RemainingBP, first.Week.RemainingBP = 500, 8000
				if sub2 {
					first.State = remote.Unknown
				}
				peer := first
				peer.RemoteID, peer.ObservedAt = "2", now.Add(-time.Second)
				peer.Short.RemainingBP, peer.Week.RemainingBP = tc.short, tc.week
				count := 1
				if sub2 {
					count = 2
				}
				percent := 5.0
				var earlier []remote.Record
				switch tc.name {
				case "distinct samples":
					peer.Week.UpdatedAt = stamp.Add(time.Second)
				case "distinct owner":
					peer.QuotaID, count, percent = "another", 2, 10
				case "other group":
					peer.InScope, count = false, 1
				case "disabled":
					peer.State, count = remote.Disabled, 1
				case "nonadjacent conflict":
					// The first sample of this owner does not itself conflict.
					third := first
					third.RemoteID, third.Week.UpdatedAt = "3", stamp.Add(-time.Second)
					earlier = []remote.Record{third}
					if sub2 {
						count = 3
					}
				}
				for _, rows := range [][]remote.Record{append(earlier, first, peer), append(earlier, peer, first)} {
					o := remote.Observation{Complete: true, ObservedAt: now, Records: rows, IdentitiesRedacted: sub2}
					for _, limit := range []int{count, count + 1} {
						p.TargetCount = limit
						got := Evaluate(p, o, now)
						quotaLow := tc.complete && percent < 10
						if got.QuotaComplete != tc.complete || tc.complete && got.Percent != percent || got.QuotaLow != quotaLow || !got.CountComplete ||
							got.CountLow != (limit > count) || got.policyCount() != count || got.needsUpload() != (quotaLow || limit > count) {
							t.Fatalf("target=%d: %s count=%d low=%v quota=%g complete=%t low=%t", limit, got.Reason,
								got.policyCount(), got.CountLow, got.Percent, got.QuotaComplete, got.QuotaLow)
						}
					}
				}
			})
		}
	}
}

func TestDemandFinalReviewRequiresCurrentEvidence(t *testing.T) {
	first := record("a", 500)
	first.Week.RemainingBP = 8000
	second := first
	second.RemoteID = "b"
	now := time.Now().UTC()
	second.Week.RemainingBP = 7000
	expired := remote.Record{RemoteID: "b", InScope: true, State: remote.Limited, Reason: "upstream_429", ObservedAt: now.Add(-remote.ObservationTTL)}
	for _, tc := range []struct {
		name string
		row  remote.Record
		need int
		want error
	}{
		{"conflicting quota", second, 1, conditionUnavailable("quota_incomplete")},
		{"count independently low", second, 2, nil},
		{"expired negative", expired, 2, conditionUnavailable("count_incomplete")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultPolicy()
			p.QuotaEnabled, p.TargetCount = true, tc.need
			o := remote.Observation{Complete: true, ObservedAt: now, Records: []remote.Record{first}}
			initial := Evaluate(p, o, now)
			if !initial.QuotaLow {
				t.Fatal("expected initial low quota")
			}
			var service Service
			r := Run{Target: "cpa"}
			condition := service.newDeliveryCondition(t.Context(), r.Target, p, Connection{}, &r, initial)
			o.Records = append(o.Records, tc.row)
			if err := condition.check(o); err != tc.want || !condition.checked || r.Observation == nil ||
				r.Observation.QuotaLow || r.Observation.CountLow != (tc.want == nil) || r.Dispatched != 0 || r.Accepted != 0 {
				t.Fatal("final decision reused old demand", err, r.Observation)
			}
		})
	}
}
