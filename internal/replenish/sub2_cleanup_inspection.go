package replenish

import (
	"context"
	"strings"

	"tosub2-go-port/internal/inventory"
)

// ConflictingSub2StockObservations checks secondary references that can
// survive a lost inventory row. They can veto, never establish ownership.
func (s *Service) ConflictingSub2StockObservations(ctx context.Context, instance string, rows []inventory.Sub2CleanupIdentity) (map[string]bool, error) {
	byMarker := make(map[string]inventory.Sub2CleanupIdentity)
	byID := make(map[string]string)
	for _, c := range rows {
		if marker := c.Marker(); marker != "" && c.MarkerProof != nil {
			byMarker[marker], byID[c.RemoteID] = c, marker
		}
	}
	if len(byMarker) == 0 || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	index, err := s.inspectionIndex("sub2api")
	if err != nil {
		return nil, err
	}
	blocked := make(map[string]bool)
	for key, e := range index.Items {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.Binding == "" {
			continue
		}
		if marker := byID[e.RemoteID]; marker != "" && e.Instance == instance && e.Binding != marker {
			blocked[e.RemoteID] = true
		}
		if c, ok := byMarker[e.Binding]; ok {
			owner, operation, qualified := strings.Cut(key, "/")
			if e.Instance != instance || e.RemoteID != c.RemoteID || qualified && operation != e.OperationID ||
				!c.MatchesStockIssuer(owner, e.OperationID) {
				blocked[c.RemoteID] = true
			}
		}
	}
	return blocked, nil
}
