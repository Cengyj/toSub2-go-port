package replenish

import (
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

type roundCapacity struct {
	countGap            int
	advanceSpace        int
	totalFree           int
	quotaOmittedThrough *time.Time
}

// A save can be present in memory and on the checkpoint during the same
// invocation. The caller deduplicates by operation, never by public email.
func (r *Run) roundSaves(yield func(RoundSave) bool) {
	for n := range r.savedThisRound {
		if !yield(credentialRoundSave(&r.savedThisRound[n])) {
			return
		}
	}
	for _, saved := range r.RoundSaves {
		if !yield(saved) {
			return
		}
	}
}

// Index only this round's IDs and markers. Zero means not seen, a positive
// value is a one-based row position, and -1 means present but ambiguous.
type roundPositions map[string]int

func (p roundPositions) observe(key string, index int) {
	if key == "" {
		return
	}
	if pos, wanted := p[key]; wanted {
		if pos == 0 {
			p[key] = index + 1
		} else {
			p[key] = -1
		}
	}
}

type roundListing struct {
	ids, credentials, accounts roundPositions
}

func (v roundListing) markers(source string) roundPositions {
	if source == "account" {
		return v.accounts
	}
	return v.credentials
}

func (v roundListing) index(r *Run, rows []remote.Record) {
	if len(rows) == 0 {
		return
	}
	var opaque map[string]string
	if r.Target == "cpa" {
		opaque = make(map[string]string, max(len(r.savedThisRound), len(r.RoundSaves)))
	}
	for saved := range r.roundSaves {
		v.ids[saved.RemoteID] = 0
		if opaque != nil {
			opaque[remote.CPAFileReference(saved.RemoteID)] = saved.RemoteID
		}
		v.markers(saved.Source)[saved.Marker] = 0
	}
	for n := range rows {
		row := &rows[n]
		v.ids.observe(row.RemoteID, n)
		v.credentials.observe(row.Binding, n)
		v.accounts.observe(row.ProjectMarker, n)
		// Even without the original operation marker, the exact CPA file
		// reference proves physical presence. It cannot settle ownership.
		if opaque != nil {
			if name, found := opaque[row.RemoteID]; found {
				v.ids[name] = -1
			}
		}
	}
}

// Compare this run's confirmed saves with each fresh listing. An unseen
// creation occupies a total slot. Until identified it also reserves one
// place against the active count or advance ceiling. A visible but unhealthy
// record does not reserve a place. Historical rounds supply no reservations.
func (r *Run) capacity(p Policy, o Summary) roundCapacity {
	slots := roundCapacity{totalFree: p.TotalLimit - len(o.Records), quotaOmittedThrough: r.QuotaOmittedThrough}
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
	accounts := 0
	for n := range r.RoundSaves {
		if r.RoundSaves[n].Source == "account" {
			accounts++
		}
	}
	credentials := max(len(r.savedThisRound), len(r.RoundSaves)-accounts)
	listing := roundListing{make(roundPositions, accounts+credentials), make(roundPositions, credentials), make(roundPositions, accounts)}
	listing.index(r, o.Records)
	seen := make(map[string]bool, accounts+credentials)
	for saved := range r.roundSaves {
		if seen[saved.OperationID] {
			continue
		}
		seen[saved.OperationID] = true
		id := listing.ids[saved.RemoteID]
		if id == 0 {
			slots.totalFree--
		}
		if !slots.reservable() {
			continue
		}
		marker := listing.markers(saved.Source)[saved.Marker]
		if id <= 0 || marker != 0 && marker != id || !saved.matchesListing(&o.Records[id-1], o.IdentitiesRedacted) {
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

func (slots roundCapacity) waitingForQuota(o Summary, before quotaBaseline) bool {
	if before == nil && slots.quotaOmittedThrough == nil || slots.countGap > 0 || !o.QuotaLow {
		return false
	}
	// Dropping an alias or changing a value at the same timestamp cannot
	// establish a fresh sample. Compare directly, without a second map.
	for key, reading := range o.quotaSamples {
		prior, seen := before[key]
		if !seen && slots.quotaOmittedThrough != nil {
			prior.updated = *slots.quotaOmittedThrough
		}
		if reading.updated.After(prior.updated) {
			return false
		}
	}
	return true
}
