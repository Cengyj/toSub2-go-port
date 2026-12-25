package replenish

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

func TestSub2SnapshotQuotaStaysIndependentOfHealthAndRecordCount(t *testing.T) {
	now := time.Now().UTC()
	on := true
	window := remote.Window{Status: "known", RemainingBP: 1900, UpdatedAt: now, ValidUntil: now.Add(5 * time.Minute), Source: remote.Sub2QuotaSnapshotSource}
	a := remote.Record{InScope: true, Account: &remote.AccountSettings{Status: "active", Schedulable: &on}, QuotaID: "owner-a",
		State: remote.Unknown, Short: window, Week: window}
	a.Week.RemainingBP = 800
	b := a
	b.QuotaID, b.Short.RemainingBP = "owner-b", 400
	disabled := remote.Record{InScope: true, State: remote.Disabled}
	rows := []remote.Record{a, a, b, disabled}
	observe := func(rows []remote.Record, at time.Time) Summary {
		p := DefaultPolicy()
		p.TargetCount, p.QuotaEnabled, p.ThresholdPercent = 2, true, 10
		return Evaluate(p, remote.Observation{Complete: true, IdentitiesRedacted: true, ObservedAt: now, Records: rows}, at)
	}
	if s := observe(rows, now); !s.QuotaComplete || s.Percent != 12 || s.QuotaLow || s.CountLow || s.Normal != 0 || s.policyCount() != 3 || s.ObservedRecords == nil || *s.ObservedRecords != 4 || s.Reason != "satisfied" {
		t.Fatalf("independent usable quota and record count: %+v", s)
	}
	zero := b
	zero.Short.RemainingBP = 0
	if s := observe([]remote.Record{zero, zero}, now); !s.QuotaComplete || s.Percent != 0 || !s.QuotaLow || s.Reason != "quota_low" {
		t.Fatalf("measured zero: %+v", s)
	}
	for name, alter := range map[string]func(*remote.Record){
		"owner missing":         func(r *remote.Record) { r.QuotaID = "" },
		"conflicting duplicate": func(r *remote.Record) { r.Week.RemainingBP = 200 },
		"missing window":        func(r *remote.Record) { r.Week.Status = "missing" },
	} {
		mixed := slices.Clone(rows)
		alter(&mixed[0])
		if s := observe(mixed, now); s.QuotaComplete || s.QuotaLow || !s.CountComplete || s.QuotaAvailability != "incomplete" || s.Reason != "quota_incomplete" {
			t.Fatalf("%s generated an unsupported quota decision: %+v", name, s)
		}
	}
	if s := observe(rows, now.Add(6*time.Minute)); s.QuotaComplete || s.QuotaLow || !s.CountComplete || s.Reason != "quota_incomplete" {
		t.Fatalf("expired run cache renewed the quota: %+v", s)
	}
	if s := observe(rows, now.Add(11*time.Minute)); s.QuotaComplete || s.CountComplete || s.Reason != "observation_stale" || s.QuotaAvailability == "unsupported" {
		t.Fatalf("an expired full-list observation lost its quota provenance: %+v", s)
	}
}

func TestQuotaThresholdRequiresSumBasisWithoutConversion(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	path := x.svc.path("cpa", "policy")
	old := x.p
	old.TargetCount, old.ThresholdPercent, old.QuotaBasis = 3, 30, ""
	if _, err := x.svc.Save(ctx, "cpa", old); !errors.Is(err, ErrQuotaBasis) {
		t.Fatal("ambiguous threshold was accepted", err)
	}
	for _, schema := range []int{1, policySchema} {
		if err := commit(ctx, path, storedPolicy{Schema: schema, Policy: old}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := x.svc.Status("cpa"); !errors.Is(err, ErrPolicyUnreadable) {
			t.Fatal("ambiguous threshold was converted to a sum", err)
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("read of an unsupported policy altered its bytes", err)
		}
	}
	if err := commit(ctx, path, storedPolicy{Schema: policySchema, Policy: x.p}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{30, maxSumThreshold} {
		x.p.TargetCount, x.p.ThresholdPercent = maxTargetCount, n
		saved, err := x.svc.Save(ctx, "cpa", x.p)
		if err != nil {
			t.Fatal(err)
		}
		readback, err := x.svc.policy("cpa")
		if err != nil || readback != saved || readback.ThresholdPercent != n || readback.Revision != x.p.Revision+1 {
			t.Fatal("explicit threshold was converted", err)
		}
		x.p = saved
	}
}

func TestUnversionedQuotaCacheIgnoredWithoutRewritingPastRun(t *testing.T) {
	x := setup(t)
	now := time.Now().UTC()
	records := []remote.Record{record("one", 500), record("two", 1000), record("three", 800)}
	old := Summary{At: now, Complete: true, CountComplete: true, QuotaComplete: true, Normal: 3, Capacity: 0.23, Percent: 23.0 / 3, Records: records}
	if err := commit(t.Context(), x.svc.path("cpa", "observation"), map[string]any{"Revision": x.c.Revision, "GroupID": 0, "Summary": old}); err != nil {
		t.Fatal(err)
	}
	id := newID()
	old.Records = nil
	run := Run{Schema: 1, OperationID: id, Target: "cpa", Code: "quota_low", Observation: &old}
	if err := commit(t.Context(), x.svc.runPath("cpa", id), run); err != nil {
		t.Fatal(err)
	}
	status, err := x.svc.Status("cpa")
	if err != nil || status.Observation != nil {
		t.Fatal("unversioned quota cache used as a current reading", err)
	}
	x.f.rows = records
	fresh := x.act(t, "observe")
	if fresh.Observation == nil || fresh.Observation.Percent != 23 || fresh.Observation.QuotaBasis != sumQuotaBasis {
		t.Fatal("new live display did not use sum quota")
	}
	rows, _, err := x.svc.Runs("cpa", id, 1, 1)
	if err != nil || len(rows) != 1 || rows[0].Observation.Percent != old.Percent || rows[0].Observation.QuotaBasis != "" {
		t.Fatal("historical receipt", err)
	}
}

func TestScopedQuotaAvailabilityAndCountDemand(t *testing.T) {
	now := time.Now().UTC()
	rows := make([]remote.Record, 3)
	for i := range rows {
		rows[i] = remote.Record{InScope: true, State: remote.Unknown, Account: &remote.AccountSettings{Status: "active"}}
	}
	rows = append(rows, remote.Record{State: remote.Unknown, Account: &remote.AccountSettings{Status: "disabled"}})
	current := remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: true, Records: rows}
	p := DefaultPolicy()
	p.QuotaEnabled, p.ThresholdPercent = true, 10
	for _, tc := range []struct {
		target       int
		count, quota bool
		reason       string
	}{
		{2, true, true, "count_satisfied_quota_unsupported"},
		{3, true, true, "count_satisfied_quota_unsupported"},
		{4, true, true, "count_low"},
		{2, false, true, "quota_unsupported"},
		{4, false, true, "quota_unsupported"},
		{2, true, false, "satisfied"},
	} {
		p.TargetCount, p.CountEnabled, p.QuotaEnabled = tc.target, tc.count, tc.quota
		s := Evaluate(p, current, now)
		if s.Reason != tc.reason || s.QuotaAvailability != "unsupported" || s.QuotaComplete || s.QuotaLow || !s.CountComplete || s.CountLow != (tc.count && tc.target > 3) {
			t.Fatalf("target=%d count=%t quota=%t: %+v", tc.target, tc.count, tc.quota, s)
		}
		if s.policyCount() != 3 || s.Normal != 0 || s.AccountStatuses["active"] != 3 || s.AccountStatuses["disabled"] != 0 {
			t.Fatal("visible records, active status and verified identity counts", s)
		}
	}
	p.CountEnabled, p.QuotaEnabled = true, true
	old := Summary{At: now, Complete: true, IdentitiesRedacted: true, Records: rows, Reason: "quota_incomplete"}
	if s := displaySummary(p, old, now); s.Reason != "count_satisfied_quota_unsupported" || s.QuotaAvailability != "unsupported" || s.QuotaComplete {
		t.Fatal("live display from a prior-version scoped cache", s)
	}
	if s := displaySummary(p, old, now.Add(11*time.Minute)); s.Complete || s.Reason != "observation_stale" || s.CountLow || s.QuotaLow {
		t.Fatal("stale list established demand", s)
	}
	current.Complete = false
	if s := Evaluate(p, current, now); s.Reason != "range_incomplete" || s.CountComplete || s.CountLow || s.QuotaLow {
		t.Fatal("incomplete list established demand", s)
	}
}
