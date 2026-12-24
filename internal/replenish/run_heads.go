package replenish

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"sort"
	"strings"
	"time"
)

// RunHistoryHead identifies one validated journal without loading its public
// result projection. At is the original run time, not its completion time.
type RunHistoryHead struct {
	OperationID    string    `json:"operationId"`
	Target         string    `json:"target"`
	At             time.Time `json:"at"`
	archive        archiveEvidence
	activity       RunActivity
	verifyActivity bool
}

type archiveEvidence uint8

const (
	archiveSettled archiveEvidence = iota
	archiveBlocked
	archiveVerify
)

// A later CPA confirmation or recovered local rotation lives outside the
// journal. Never cache that proof under the immutable journal's version.
func (r *Run) archiveEvidence() archiveEvidence {
	if last := len(r.Results) - 1; last >= 0 && r.Results[last].State == "refresh_save_pending" {
		return archiveVerify
	}
	if r.Target == "cpa" {
		for i := range r.CleanupResults {
			if r.CleanupResults[i].Outcome == "unknown" {
				return archiveVerify
			}
		}
	}
	if !r.archiveConfirmed() {
		return archiveBlocked
	}
	return archiveSettled
}

// InspectArchiveReceipt checks later inventory evidence only when deciding
// whether a receipt can be hidden or a parent still has its original result.
// It never continues the run or republishes either journal.
func (s *Service) InspectArchiveReceipt(ctx context.Context, target, id string) (Run, bool, error) {
	run, err := s.lookupRunReceipt(ctx, target, id, s.loadRun, s.checkCompletionEvidence)
	return run, err == nil && run.archiveConfirmed(), err
}

// ArchiveSettled is for list visibility only. Call after an exact
// manifest match. A folded position or later inventory proof needs a fresh
// receipt. Neither an unavailable result nor a changed head may hide it.
func (s *Service) ArchiveSettled(ctx context.Context, head RunHistoryHead) bool {
	if ctx.Err() != nil || head.At.IsZero() {
		return false
	}
	switch head.archive {
	case archiveSettled:
		return true
	case archiveVerify:
		run, confirmed, err := s.InspectArchiveReceipt(ctx, head.Target, head.OperationID)
		return err == nil && confirmed && run.Target == head.Target && run.OperationID == head.OperationID && run.At.Equal(head.At)
	}
	return false
}

// A folded mask can rule a category out but never prove that it belongs
// to this exact operation. Started journals may have newer per-item receipts.
func (h RunHistoryHead) MatchesActivity(filter RunActivity) (match, certain bool) {
	if filter == 0 {
		return true, true
	}
	if h.activity&filter == 0 {
		return false, true
	}
	return true, !h.verifyActivity
}

type runHeadHints struct {
	archive        archiveEvidence
	activity       RunActivity
	verifyActivity bool
}

// Only exceptions need to survive the permutation from traversal order
// to time order. The temporary keys refer to names already in this walk.
// Unfiltered reads need no entries for ordinary, settled actions.
func historyHints(views *[len(historyTargets)]runTargetView, filter RunActivity) map[runName]runHeadHints {
	var found map[runName]runHeadHints
	for _, view := range views {
		if view.walk == nil {
			continue
		}
		for i := range view.walk.stamps {
			stamp := &view.walk.stamps[i]
			masks := stamp.positions
			if masks == nil || filter == 0 && masks.open == (runPositionMask{}) {
				continue
			}
			for pos, name := range view.walk.groups[i].entries {
				width := len(masks.open) * 8
				folded := pos >= width || pos+width < stamp.count
				var hints runHeadHints
				if masks.open.contains(pos) {
					hints.archive = archiveBlocked
					if stamp.checkInventory || folded {
						hints.archive = archiveVerify
					}
					if stamp.volatile && filter != 0 {
						hints.activity, hints.verifyActivity = ActivityAny, true
					}
				}
				for bit, pending := 0, filter; pending != 0; bit, pending = bit+1, pending>>1 {
					if pending&1 != 0 && masks.activities[bit].contains(pos) {
						hints.activity |= 1 << bit
						hints.verifyActivity = hints.verifyActivity || folded
					}
				}
				if hints == (runHeadHints{}) {
					continue
				}
				if found == nil {
					found = make(map[runName]runHeadHints)
				}
				found[name] = hints
			}
		}
	}
	return found
}

// RunHistoryHeads returns the complete current order for one target, or both
// targets when target is empty. It shares the normal history validation and
// publication fence, but does not hydrate every selected Run or resolve live
// operations. A caller can load only the journals needed for its own page.
func (s *Service) RunHistoryHeads(ctx context.Context, target string) ([]RunHistoryHead, error) {
	return s.RunHistoryActivityHeads(ctx, target, 0)
}

// RunHistoryActivityHeads keeps all owners, including nonmatching runs.
// MatchesActivity is only valid for the filter supplied to this read.
func (s *Service) RunHistoryActivityHeads(ctx context.Context, target string, filter RunActivity) ([]RunHistoryHead, error) {
	result, err := s.RunHistorySnapshot(ctx, target, filter)
	return result.Heads, err
}

// RunHistorySnapshot borrows the immutable indexes of this read only.
// A parent can reuse a verified journal binding without storing a digest
// for every head or reading a newer index after the publication fence.
type RunHistorySnapshot struct {
	Heads   []RunHistoryHead
	indexes [len(historyTargets)]*runIndex
}

// GroupVersion is nonzero only for stable groups in this snapshot. It
// binds file versions, never a later independent inventory confirmation.
func (snapshot *RunHistorySnapshot) GroupVersion(head RunHistoryHead) [sha256.Size]byte {
	for i, target := range historyTargets {
		if idx := snapshot.indexes[i]; target == head.Target && idx != nil {
			group := &idx.groups[runGroupNumber([]byte(head.OperationID+".json"))]
			if !group.volatile {
				return group.digest
			}
		}
	}
	return [sha256.Size]byte{}
}

func (s *Service) RunHistorySnapshot(ctx context.Context, target string, filter RunActivity) (RunHistorySnapshot, error) {
	var snapshot RunHistorySnapshot
	if target != "" && !validTarget(target) || filter&^ActivityAny != 0 {
		return snapshot, ErrPolicy
	}
	if err := ctx.Err(); err != nil {
		return snapshot, err
	}
	scan := func() (RunHistorySnapshot, error) {
		heads, err := s.scanRunHistoryHeads(ctx, target)
		return RunHistorySnapshot{Heads: heads}, err
	}
	if !historyVersions {
		return scan()
	}
	err := s.withRunViews(ctx, target, runIndexed, func(views *[len(historyTargets)]runTargetView) error {
		total := 0
		for i, name := range historyTargets {
			if target != "" && target != name {
				continue
			}
			// A started run remains volatile and visible. No header
			// needs the projection of an interrupted operation.
			view, err := s.observeRunTarget(ctx, i, &runWalk{completionsOnly: true})
			if err != nil {
				return err
			}
			views[i] = view
			total += view.walk.total
		}
		for i := range views {
			if err := views[i].finish(ctx, historyTargets[i], total > maxIndexedRuns); err != nil {
				return err
			}
			snapshot.indexes[i] = views[i].index
		}
		keys, err := globalRunPage(ctx, views, 0, total)
		if err != nil {
			return err
		}
		exceptions := historyHints(views, filter)
		snapshot.Heads = make([]RunHistoryHead, len(keys))
		for i, key := range keys {
			if err := ctx.Err(); err != nil {
				return err
			}
			hint := exceptions[key.name]
			snapshot.Heads[i] = RunHistoryHead{OperationID: key.name.id(), Target: key.name.target(), At: key.at, archive: hint.archive, activity: hint.activity, verifyActivity: hint.verifyActivity}
		}
		return nil
	})
	if ctx.Err() != nil {
		return RunHistorySnapshot{}, ctx.Err()
	}
	if errors.Is(err, errRunRetry) || errors.Is(err, errRunWalkUnsupported) {
		return scan()
	}
	if err != nil {
		return RunHistorySnapshot{}, err
	}
	return snapshot, nil
}

// Filesystems without reliable versions still validate every raw journal and
// share the existing stable-directory fence. Keep only headers after decoding;
// the fallback does not resolve unfinished work or publish a reusable index.
func (s *Service) scanRunHistoryHeads(ctx context.Context, target string) ([]RunHistoryHead, error) {
	var heads []RunHistoryHead
	err := s.withRunScan(ctx, target, func() error {
		heads = []RunHistoryHead{}
		for _, name := range historyTargets {
			if target != "" && target != name {
				continue
			}
			entries, err := os.ReadDir(s.runDir(name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return ErrStorage
			}
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return err
				}
				id, ok := strings.CutSuffix(entry.Name(), ".json")
				if !ok || !ValidID(id) {
					continue
				}
				run, err := s.loadRun(name, id)
				if err != nil {
					return ErrStorage
				}
				head := RunHistoryHead{OperationID: run.OperationID, Target: run.Target, At: run.At, archive: run.archiveEvidence(), activity: run.HistoryActivity()}
				if run.Code == "started" {
					head.activity, head.verifyActivity = ActivityAny, true
				}
				heads = append(heads, head)
			}
		}
		// The same lexical input and time-only sort preserve the historical
		// order of ties, including ties spanning the two target directories.
		sort.Slice(heads, func(i, j int) bool { return runBefore(heads[i].At, heads[j].At) })
		return ctx.Err()
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return heads, nil
}
