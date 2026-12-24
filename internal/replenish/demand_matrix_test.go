package replenish

import (
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

// Two distinct eligible rows contribute 0 and the test value in basis points.
// Change the evidence, threshold and switches independently for each target.
func TestIndependentCountAndQuotaDemand(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	on := true
	for _, target := range []string{"cpa", "sub2api"} {
		for _, evidence := range []struct {
			name         string
			count, quota bool
		}{
			{"complete", true, true},
			{"expired window", true, false},
			{"missing window", true, false},
			{"unknown eligibility", false, false},
			{"incomplete list", false, false},
			{"expired list", false, false},
		} {
			for _, quota := range []struct {
				bp, threshold int
				low           bool
			}{
				{0, 0, false}, {0, 20, true}, {1999, 20, true}, {2000, 20, false}, {2001, 20, false},
			} {
				o := remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: target == "sub2api"}
				for i, id := range []string{"1", "2"} {
					w := remote.Window{Status: "known", Source: "test", UpdatedAt: now, ValidUntil: now.Add(time.Minute)}
					if i == 1 {
						w.RemainingBP = quota.bp
					}
					if o.IdentitiesRedacted {
						w.Source = remote.Sub2QuotaSnapshotSource
					}
					o.Records = append(o.Records, remote.Record{RemoteID: id, QuotaID: id, InScope: true, ObservedAt: now,
						State: remote.Normal, Account: &remote.AccountSettings{Status: "active", Schedulable: &on}, Week: w, Short: w})
				}
				row := &o.Records[1]
				switch evidence.name {
				case "expired window":
					row.Short.ValidUntil = now
				case "missing window":
					row.Short = remote.Window{}
				case "unknown eligibility":
					row.Account, row.State = nil, remote.Unknown
				case "incomplete list":
					o.Complete = false
				case "expired list":
					o.ObservedAt = now.Add(-10 * time.Minute)
				}
				for _, count := range []struct {
					target int
					low    bool
				}{{1, false}, {2, false}, {3, true}} {
					for _, switches := range []struct{ count, quota bool }{{}, {true, false}, {false, true}, {true, true}} {
						p := DefaultPolicy()
						p.TargetCount, p.ThresholdPercent = count.target, quota.threshold
						p.CountEnabled, p.QuotaEnabled = switches.count, switches.quota
						wantCount := count.low && evidence.count && switches.count
						wantQuota := quota.low && evidence.quota && switches.quota
						s := Evaluate(p, o, now)
						if s.CountComplete != evidence.count || s.QuotaComplete != evidence.quota ||
							s.CountLow != wantCount || s.QuotaLow != wantQuota || s.needsUpload() != (wantCount || wantQuota) {
							t.Fatalf("%s %s count target=%d quota=%d bp threshold=%d%% switches=%v: %s complete=%t/%t low=%t/%t",
								target, evidence.name, count.target, quota.bp, quota.threshold, switches, s.Reason,
								s.CountComplete, s.QuotaComplete, s.CountLow, s.QuotaLow)
						}
					}
				}
			}
		}
	}
}
