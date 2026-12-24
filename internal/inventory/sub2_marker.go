package inventory

// Sub2MarkerProof belongs to one candidate in one live maintenance plan.
// The first local scan pins the issuer (including a verified lack of local
// references). The plan then publishes a read-only proof to both full-list
// checks. Losing a receipt mid-cycle can never turn it into an external upload.
type Sub2MarkerProof struct {
	allSources bool
	first      sub2MarkerReference
}

type sub2MarkerReference struct {
	id, marker, source, owner, operation string
}

func NewSub2MarkerProof(allSources bool) *Sub2MarkerProof {
	return &Sub2MarkerProof{allSources: allSources}
}

// Marker returns the single explicit marker of a validated candidate.
func (c Sub2CleanupIdentity) Marker() string {
	if c.Binding != "" {
		return c.Binding
	}
	return c.ProjectMarker
}

// MarkersMatchListing is stricter than Compatible. An explicit marker
// supplied by the candidate must actually occur in this complete listing.
func (c Sub2CleanupIdentity) MarkersMatchListing() bool {
	for _, marker := range [...]string{c.Binding, c.ProjectMarker} {
		if marker != "" && (!c.Observed.Visible(marker) || !c.Observed.Compatible(marker, c.RemoteID)) {
			return false
		}
	}
	return true
}

// CheckIssuer is called by the ledger for this marker kind, after rejecting
// duplicates, unresolved operations and conflicting references. Empty fields
// mean the ledger has no reference at all, not merely no accepted delivery.
func (c Sub2CleanupIdentity) CheckIssuer(source, owner, operation string) bool {
	marker := c.Marker()
	if marker == "" || c.RemoteID == "" || c.Binding != "" && c.ProjectMarker != "" {
		return false
	}
	p := c.MarkerProof
	switch source {
	case "":
		if p == nil || !p.allSources || owner != "" || operation != "" {
			return false
		}
	case "stock":
		if c.Binding == "" || owner == "" || operation == "" {
			return false
		}
	case "manual", "account":
		if c.ProjectMarker == "" || owner == "" || operation == "" {
			return false
		}
	default:
		return false
	}
	if p == nil {
		// Standalone ownership checks still need a positive local issuer.
		return true
	}
	ref := sub2MarkerReference{c.RemoteID, marker, source, owner, operation}
	if c.Observed == nil && p.first.id == "" {
		// The error-only listing cannot prove uniqueness across groups.
		// This initial result authorizes a fresh observation only.
		p.first = ref
		return true
	}
	return p.first == ref && c.MarkersMatchListing()
}

// MatchesStockIssuer never initializes a proof. A later observation cannot
// stand in for an absent claim or its independent upload receipt.
func (c Sub2CleanupIdentity) MatchesStockIssuer(owner, operation string) bool {
	return c.MarkerProof != nil && c.MarkerProof.first == (sub2MarkerReference{c.RemoteID, c.Binding, "stock", owner, operation})
}
