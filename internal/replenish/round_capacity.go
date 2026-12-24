package replenish

import "maps"

type roundCapacity struct {
	countGap     int
	advanceSpace int
	totalFree    int
}

// Compare this run's confirmed saves with each fresh listing. An unseen
// creation occupies a total slot. Until identified it also reserves one
// place against the active count or advance ceiling. A visible but unhealthy
// record does not reserve a place. Historical rounds supply no reservations.
func (r *Run) capacity(p Policy, o Summary) roundCapacity {
	slots := roundCapacity{totalFree: p.TotalLimit - len(o.Records)}
	if o.CountLow {
		slots.countGap = p.TargetCount - o.policyCount()
	} else if !o.QuotaLow && o.AdvanceLow && o.Advance != nil {
		// Reserve against physical headroom before applying the cohort's
		// remaining allowance. A hidden advance save has already spent one
		// cohort slot. Charging it against that allowance again underfills.
		slots.advanceSpace = max(0, p.TargetCount+o.Advance.Limit-o.policyCount())
	}
	if len(r.savedThisRound) == 0 && len(r.RoundSaves) == 0 {
		return slots
	}
	records := indexRemoteRecords(o.Records)
	seen := make(map[string]bool, len(r.savedThisRound))
	for _, saved := range r.savedThisRound {
		seen[saved.OperationID] = true
		if _, listed := records.byID[saved.RemoteID]; !listed {
			slots.totalFree--
		}
		if slots.reservable() && !records.listsUpload(saved, o.IdentitiesRedacted) {
			slots.reserve()
		}
	}
	for _, saved := range r.RoundSaves {
		if seen[saved.OperationID] {
			continue
		}
		seen[saved.OperationID] = true
		if _, listed := records.byID[saved.RemoteID]; !listed {
			slots.totalFree--
		}
		if slots.reservable() && !saved.listed(o.Records, o.IdentitiesRedacted) {
			slots.reserve()
		}
	}
	return slots
}

func (slots roundCapacity) reservable() bool {
	return slots.countGap > 0 || slots.advanceSpace > 0
}

func (slots *roundCapacity) reserve() {
	slots.countGap = max(0, slots.countGap-1)
	slots.advanceSpace = max(0, slots.advanceSpace-1)
}

func (slots roundCapacity) ordinaryGap(o Summary) bool {
	return slots.countGap > 0 || o.QuotaLow
}

// Initial planning, optional reviews and the final listing use the same
// order. Only advance-only demand consumes the separate cohort allowance.
func (slots roundCapacity) demand(o Summary) int {
	if slots.ordinaryGap(o) {
		return max(1, slots.countGap)
	}
	if slots.advanceSpace > 0 {
		return min(o.Advance.Remaining, slots.advanceSpace)
	}
	return 0
}

func (slots roundCapacity) planLimit(o Summary, remaining int) int {
	return min(slots.demand(o), remaining, slots.totalFree)
}

func (slots roundCapacity) waitingForQuota(o Summary, before map[quotaReading]bool) bool {
	return before != nil && slots.countGap == 0 && o.QuotaLow && maps.Equal(before, o.quotaReadings())
}
