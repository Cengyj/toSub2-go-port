package replenish

import (
	"tosub2-go-port/internal/authmaterial"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Both inventory adapters limit complete lists to 1,000 pages of 100 rows.
const maxObservationRecords = 100_000

type storedObservation struct {
	Schema   int
	Revision string
	Summary  Summary
	// Sub2API selection and CPA advance timing retain separate marker
	// evidence outside the public summary. Only Sub2API uses it for deletion.
	ProjectMarkerDigests map[string]string `json:"projectMarkerDigests,omitzero"`
	// Older Sub2API snapshots omitted notes on rows outside the selected
	// groups. Absence of such a note can only be trusted on a full snapshot.
	OutsideScopeMarkersChecked bool `json:"outsideScopeMarkersChecked,omitempty"`
	// Keep only a digest of the selected resource and the kind of note
	// visible at observation time. A nil map predates this evidence.
	SelectionDigests map[string]string `json:"selectionDigests,omitzero"`
	// Older observations skipped visible member and workspace fields. A
	// restricted list can legitimately produce an empty map in either version.
	SelectionIdentityChecked bool `json:"selectionIdentityChecked,omitempty"`
}

// Only a cache from this connection and the current measurement model
// can be displayed or used as the starting point of a delete review.
func (saved *storedObservation) current(target, revision, scope string) bool {
	if revision == "" || saved.Revision != revision || saved.Summary.SourceScope != scope || saved.Summary.QuotaBasis != sumQuotaBasis {
		return false
	}
	if !(target == "cpa" && saved.Schema == 1 || target == "sub2api" && saved.Schema == 2) {
		return false
	}
	if target == "sub2api" && saved.Summary.Complete && (!saved.SelectionIdentityChecked || saved.ProjectMarkerDigests == nil || saved.SelectionDigests == nil) {
		return false
	}
	if saved.Summary.IdentitiesRedacted {
		return saved.Summary.CountBasis == "eligible_oauth_records" && (!saved.Summary.Complete || saved.Summary.EligibleRecords != nil)
	}
	return saved.Summary.CountBasis == "verified_identities"
}

// A review only reads its live observation. Build private evidence for
// persisted snapshots, including when advance is enabled after the read.
func newStoredObservation(target, revision string, summary Summary, cpaMarkers map[string]string) storedObservation {
	saved := storedObservation{Schema: 1, Revision: revision, Summary: summary}
	if target == "sub2api" {
		saved.Schema = 2
	}
	if !summary.Complete {
		return saved
	}
	if target == "cpa" {
		if len(cpaMarkers) != 0 {
			saved.ProjectMarkerDigests = cpaMarkers
		}
		return saved
	}
	saved.ProjectMarkerDigests = make(map[string]string)
	saved.SelectionDigests = make(map[string]string)
	saved.SelectionIdentityChecked = true
	for i := range summary.Records {
		row := &summary.Records[i]
		if row.ProjectMarker != "" {
			saved.ProjectMarkerDigests[row.RemoteID] = projectMarkerDigest(row.ProjectMarker)
		}
		if !row.InScope {
			// Outside the selected groups, a note can rule out a clock.
			// The row cannot be selected for deletion, so its creation
			// timestamp alone is never used.
			saved.OutsideScopeMarkersChecked = true
			if !row.UnrecognizedNote {
				continue
			}
		}
		if stamp := selectionDigest(row); stamp != "" {
			saved.SelectionDigests[row.RemoteID] = stamp
		}
	}
	return saved
}

func decodeObservation(data []byte, dst *storedObservation) error {
	plain, err := unpackMetadata(data, packedObservationSchema)
	if err != nil || dst == nil {
		return ErrStorage
	}
	var saved storedObservation
	var count int
	prepare := func(n int) {
		count = n
		if n == 0 {
			return
		}
		// encoding/json's legacy merge semantics preserve pre-existing
		// slice fields for missing and null integers. A measured zero is
		// always explicit on disk. A single exact allocation also avoids
		// growing and copying the entire slice as each page is decoded.
		rows := make([]remote.Record, n)
		for i := range rows {
			rows[i].Short.RemainingBP, rows[i].Week.RemainingBP = -1, -1
		}
		saved.Summary.Records = rows
	}
	if authmaterial.DecodeMetadataCollection(plain, &saved, []string{"Summary", "records"}, maxObservationRecords, prepare) != nil ||
		len(saved.Summary.Records) != count || !saved.normalizeRows() {
		return ErrStorage
	}
	*dst = saved
	return nil
}

func (saved *storedObservation) normalizeRows() bool {
	v := &saved.Summary
	if !v.Complete {
		// Keep partial diagnostics, including the original management error,
		// but never use stale totals or a previous successful result.
		v.CountComplete, v.QuotaComplete = false, false
		v.CountLow, v.QuotaLow, v.AdvanceLow = false, false, false
		if v.Reason == "" || v.Reason == "satisfied" || v.Reason == "count_satisfied_quota_unsupported" {
			v.Reason = "range_incomplete"
		}
	}
	var seen map[string]bool
	if v.Complete && len(v.Records) > 1 {
		seen = make(map[string]bool, len(v.Records))
	}
	inScope := 0
	for n := range v.Records {
		row := &v.Records[n]
		counted := v.Complete && row.InScope
		if counted {
			if row.RemoteID == "" {
				return false
			}
			inScope++
		}
		if seen != nil && row.RemoteID != "" {
			if prior, duplicate := seen[row.RemoteID]; duplicate && (prior || row.InScope) {
				return false
			}
			seen[row.RemoteID] = row.InScope
		}
		for _, w := range []*remote.Window{&row.Short, &row.Week} {
			// The saved deadline cannot extend the adapter's original
			// evidence. Preserve an earlier reset and the last measured value
			// for diagnostics. displaySummary ages it against the read time.
			if w.Status == "known" {
				if w.UpdatedAt.IsZero() || w.ValidUntil.IsZero() {
					w.Status = "unknown"
				} else if deadline := w.UpdatedAt.Add(remote.ObservationTTL); w.ValidUntil.After(deadline) {
					w.ValidUntil = deadline
				}
			}
			if w.RemainingBP >= 0 && w.RemainingBP <= 10_000 {
				continue
			}
			if w.Status == "known" && counted {
				return false
			}
			if w.Status == "known" || w.Status == "stale" && !w.ValidUntil.IsZero() {
				w.Status = "unknown"
			}
			w.RemainingBP = 0
		}
	}
	if !v.Complete {
		return true
	}
	// A published count basis always has an explicit measured total.
	if v.ObservedRecords == nil && v.CountBasis != "" || v.ObservedRecords != nil && *v.ObservedRecords != inScope {
		return false
	}
	if v.EligibleRecords != nil && (*v.EligibleRecords < 0 || *v.EligibleRecords > inScope) {
		return false
	}
	// Multiple rows can contribute to one normal identity, never the reverse.
	return v.Normal >= 0 && v.Normal <= inScope && v.Unknown >= 0 && v.Unknown <= inScope-v.Normal &&
		v.Abnormal >= 0 && v.Abnormal <= inScope-v.Normal-v.Unknown
}
