package replenish

import (
	"encoding/json"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestQuotaOverlapOrdering(t *testing.T) {
	x := setup(t)
	p := advanceTestPolicy()
	p.QuotaEnabled, p.TargetCount, p.AdvancePercent = true, 1, 100
	now := time.Now().UTC()
	item, row := advanceTestOwner("sub2api", x.c, "100", now.Add(-110*time.Minute), now)
	row.Short.Source, row.Week.Source = remote.Sub2QuotaSnapshotSource, remote.Sub2QuotaSnapshotSource
	row.Short.RemainingBP, row.Week.RemainingBP = 500, 500
	observe := func() Summary {
		_, o := advanceTestEvaluate(t, x.svc, "sub2api", p, x.c, []inventory.Item{item}, []remote.Record{row}, now, true)
		return o
	}
	initial := observe()
	if !initial.AdvanceLow || !initial.QuotaLow || initial.CountLow {
		t.Fatal("overlap fixture did not trigger both conditions")
	}
	r := Run{quotaBeforeSend: initial.quotaReadings()}
	r.checkpointRound()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var resumed Run
	if err := json.Unmarshal(b, &resumed); err != nil {
		t.Fatal(err)
	}
	// A local worker transition can be checkpointed before restoreRound.
	resumed.checkpointRound()
	resumed.restoreRound()
	waiting := func(o Summary) bool { return resumed.capacity(p, o).waitingForQuota(o, resumed.quotaBeforeSend) }
	if !waiting(initial) {
		t.Fatal("lost quota guard after restoring a wait")
	}
	p.TargetCount = 2
	if count := observe(); !count.CountLow || count.AdvanceLow || !count.QuotaLow || waiting(count) {
		t.Fatal("ordinary count shortage blocked by prior quota reading")
	}
	p.TargetCount = 1
	row.Short.UpdatedAt = now
	if fresh := observe(); !fresh.QuotaLow || !fresh.AdvanceLow || waiting(fresh) {
		t.Fatal("new source window treated as a repeated reading")
	}
	p.QuotaEnabled = false
	if advance := observe(); !advance.AdvanceLow || advance.QuotaLow || waiting(advance) || advance.quotaReadings() != nil || resumed.capacity(p, advance).planLimit(advance, 2) != 1 {
		t.Fatal("independent advance demand lost")
	}
	resumed.recordQuotaBaseline(nil)
	resumed.checkpointRound()
	if resumed.QuotaCheckpoint != nil {
		t.Fatal("a later non-quota save retained the old quota checkpoint")
	}
}

// A complete empty CPA listing has a known total of zero. Seeing a newly
// saved row can start an account preparation, but that row can temporarily
// disappear again by the time the worker finishes.
func TestQuotaEmptyReadingSurvivesAccountWait(t *testing.T) {
	f := newMixedSourceFixture(t, "cpa", CredentialsFirst, 1, 1, 1, 2, 3)
	p := f.policy
	p.QuotaEnabled, p.CountEnabled, p.ThresholdPercent = true, false, 150
	var err error
	f.policy, err = f.x.svc.Save(t.Context(), f.target, p)
	if err != nil {
		t.Fatal(err)
	}
	ready := suspendMixedAccounts(t, f)
	waiting := f.execute(t, "empty-quota")
	if waiting.Code != "waiting_account" || waiting.Dispatched != 1 || waiting.Accepted != 1 ||
		waiting.InitialObservation == nil || !waiting.InitialObservation.QuotaLow || waiting.InitialObservation.Percent != 0 ||
		waiting.Observation == nil || waiting.Observation.Percent != 100 {
		t.Fatal("expected a single save and a second preparation", waiting.Code)
	}
	f.upstream.mu.Lock()
	f.upstream.hidden["credential-00@example.invalid"] = true
	f.upstream.mu.Unlock()
	ready.Store(true)
	got, err := f.x.svc.Continue(t.Context(), f.target, waiting.OperationID)
	writes, _ := f.upstream.snapshot()
	if err != nil || got.Code != "saved_waiting_quota_reading" || got.Dispatched != 1 || got.Accepted != 1 ||
		len(writes) != 1 || f.accounts.preparationCount() != 1 {
		t.Fatal("the same empty reading allowed another delivery after restart", got.Code, got.Dispatched, len(writes), err)
	}
}

func TestCredentialCooldownDoesNotRollBack(t *testing.T) {
	for _, preference := range []string{AccountsFirst, CredentialsFirst} {
		t.Run(preference, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", preference, 1, 1, 1, 1, 2)
			future := time.Now().UTC().Add(5 * time.Minute)
			path := f.x.svc.path(f.target, "dispatch-time")
			if err := commit(t.Context(), path, future); err != nil {
				t.Fatal(err)
			}
			r := f.execute(t, "clock-rollback")
			var got time.Time
			if err := read(path, &got); err != nil || r.Accepted != 1 || !got.Equal(future) {
				t.Fatalf("accepted=%d later cooldown lost=%v err=%v", r.Accepted, !got.Equal(future), err)
			}
		})
	}
}
