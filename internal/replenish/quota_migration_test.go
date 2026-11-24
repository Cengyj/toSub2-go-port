package replenish

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

func TestLegacyQuotaThresholdReadAndResave(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	path := x.svc.path("cpa", "policy")
	old := x.p
	old.TargetCount, old.ThresholdPercent, old.QuotaBasis = 3, 30, ""
	if err := commit(ctx, path, storedPolicy{Schema: 1, Policy: old}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	status, err := x.svc.Status("cpa")
	if err != nil {
		t.Fatal(err)
	}
	readback := status.Policy
	if readback.ThresholdPercent != 90 || readback.QuotaBasis != sumQuotaBasis || readback.Revision != old.Revision {
		t.Fatal("legacy threshold was not translated into its equivalent sum")
	}
	if _, err := x.svc.Save(ctx, "cpa", old); !errors.Is(err, ErrQuotaBasis) {
		t.Fatal("ambiguous old-client save", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("read or rejected save altered the stored legacy policy", err)
	}
	readback.ThresholdPercent = 30
	saved, err := x.svc.Save(ctx, "cpa", readback)
	if err != nil {
		t.Fatal(err)
	}
	var disk storedPolicy
	if err := read(path, &disk); err != nil || disk.Schema != 2 || disk.Policy != saved {
		t.Fatal("stored policy", err)
	}
	again, err := x.svc.policy("cpa")
	if err != nil || again.ThresholdPercent != 30 || again.Revision != old.Revision+1 {
		t.Fatal("sum threshold was converted twice", err)
	}

	old.TargetCount, old.ThresholdPercent = 100000, 10000
	if err := commit(ctx, path, storedPolicy{Schema: 1, Policy: old}); err != nil {
		t.Fatal(err)
	}
	large, err := x.svc.policy("cpa")
	if err != nil || large.ThresholdPercent != 1000000000 {
		t.Fatal("maximum legacy threshold", err)
	}
	if _, err = x.svc.Save(ctx, "cpa", large); err != nil {
		t.Fatal(err)
	}
}

func TestLiveQuotaUpdatesWithoutRewritingPastRun(t *testing.T) {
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
	if err != nil || status.Observation == nil || status.Observation.Percent != 23 || status.Observation.QuotaBasis != sumQuotaBasis {
		t.Fatal("new live display", err)
	}
	rows, _, err := x.svc.Runs("cpa", id, 1, 1)
	if err != nil || len(rows) != 1 || rows[0].Observation.Percent != old.Percent || rows[0].Observation.QuotaBasis != "" {
		t.Fatal("historical receipt", err)
	}
}
