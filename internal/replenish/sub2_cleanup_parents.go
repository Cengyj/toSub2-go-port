package replenish

import (
	"context"
	"errors"
	"slices"
	"strings"
)

// The operation and the delivery journal are independent commits. Starting
// only from the delivery directory misses a still-visible parent whose
// delivery was lost. The history index can exclude operations that never
// had account children, but only the original journal can prove settlement.
type sub2CleanupParent struct {
	delivery AccountDelivery
	settled  bool
}

func (s *Service) sub2CleanupParents(ctx context.Context, target string, relevant func(*AccountDelivery) bool) ([]sub2CleanupParent, error) {
	var parents []sub2CleanupParent
	read := func(id string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		r, err := s.loadRun(target, id)
		if err != nil {
			return ErrStorage
		}
		checked, valid := false, false
		for i := range r.AccountAttempts {
			a := &r.AccountAttempts[i]
			d := normalizedAccountDelivery(a.Delivery)
			if d.Email == "" {
				d.Email = a.Candidate.Email // no delivery identity before preparation
			}
			if !relevant(&d) {
				continue
			}
			if !checked {
				valid = !r.At.IsZero() && !r.FinishedAt.Before(r.At) &&
					(r.Action == "execute" || r.Action == "automatic" || r.Action == "auto-maintain") && r.validateAccountReceipts() == nil
				checked = true
			}
			parents = append(parents, sub2CleanupParent{d, valid && r.settledAccount(a)})
		}
		return nil
	}
	// Use the same version, membership and retry fences as run history.
	// Do not resolve starts or resume an operation while holding its lease.
	err := errRunWalkUnsupported
	if historyVersions {
		err = s.withRunViews(ctx, target, runIndexed, func(views *[len(historyTargets)]runTargetView) error {
			parents = nil
			pos := slices.Index(historyTargets[:], target)
			view, err := s.observeRunTarget(ctx, pos, &runWalk{completionsOnly: true})
			if err != nil {
				return err
			}
			w := view.walk
			for i := range w.groups {
				for j, name := range w.groups[i].entries {
					if w.stamps[i].mayHaveAccounts(j) {
						if err := read(name.id()); err != nil {
							return err
						}
					}
				}
			}
			views[pos] = view
			return views[pos].finish(ctx, target, w.total > maxIndexedRuns)
		})
	}
	if errors.Is(err, errRunRetry) || errors.Is(err, errRunWalkUnsupported) {
		err = s.withRunScan(ctx, target, func() error {
			parents = nil
			return walkRunFilesPortable(ctx, s.runDir(target), func(file []byte, _ runVersion) error {
				return read(strings.TrimSuffix(string(file), ".json"))
			})
		})
	}
	if err != nil {
		return nil, err
	}
	if len(parents) != 0 {
		if err := confirmReceiptDirectory(s.runDir(target)); err != nil {
			return nil, err
		}
	}
	return parents, ctx.Err()
}

// An issuer on another connection cannot establish local ownership here.
// Its exact random marker still contradicts the "no local reference" case.
func (s *Service) excludeForeignProjectMarkers(ctx context.Context, instance string, markers map[string]string, allowed map[string]bool) error {
	conflicts, err := s.repo.ForeignProjectMarkers(ctx, "sub2api", instance, markers)
	if err != nil {
		return err
	}
	for id := range conflicts {
		delete(allowed, id)
	}
	if err := s.visitAccountDeliveries(ctx, "cpa", func(d AccountDelivery) error {
		delete(allowed, markers[d.Marker])
		return nil
	}); err != nil {
		return err
	}
	parents, err := s.sub2CleanupParents(ctx, "cpa", func(d *AccountDelivery) bool {
		return markers[d.Marker] != ""
	})
	if err != nil {
		return err
	}
	for _, p := range parents {
		delete(allowed, markers[p.delivery.Marker])
	}
	return nil
}
