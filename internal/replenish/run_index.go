package replenish

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// One immutable index per target. A combined query holds both gates and
// chooses global ranks before reading page bodies. Never widen the dense
// rank table just because a directory grows past this boundary.
const maxIndexedRuns = 16384

var errRunWalkUnsupported = errors.New("reliable journal versions unavailable")

type runVersion struct {
	privatefile.Version
	generation uint32 // extra content generation from Darwin bulk enumeration
}

func journalVersion(info os.FileInfo) runVersion {
	return runVersion{Version: privatefile.VersionOf(info)}
}

var errRunRetry = errors.New("run changed during enumeration")

func (s *Service) indexedRuns(ctx context.Context, target, id string, page, size int) ([]Run, int, error) {
	var rows []Run
	var total int
	err := s.withRunViews(ctx, target, runIndexed, func(views *[len(historyTargets)]runTargetView) error {
		var err error
		rows, total, err = s.readRunPage(ctx, target, id, page, size, views)
		return err
	})
	if errors.Is(err, errRunRetry) {
		return s.scanRuns(ctx, target, id, page, size)
	}
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

// Called after any indexed attempt has released both gates. A full scan
// still spans multiple files, so it must pass the same directory checks.
// It publishes no index. If even this fallback cannot observe a stable
// publication, expose a read failure instead of a mixed page or status.
func (s *Service) withRunScan(ctx context.Context, target string, read func() error) error {
	err := s.withRunViews(ctx, target, runFallback, func(*[len(historyTargets)]runTargetView) error {
		return read()
	})
	if errors.Is(err, errRunRetry) {
		return ErrStorage
	}
	return err
}

type runReadMode uint8

const (
	runIndexed runReadMode = iota
	runFallback
)

// read may run up to three times. It must only observe local state, and
// must not reenter a public query while holding the reader gates.
func (s *Service) withRunViews(ctx context.Context, target string, mode runReadMode, read func(*[len(historyTargets)]runTargetView) error) error {
	// Concurrent walks of the same directory can stall a writer publishing
	// a replacement. Queue only readers, in fixed target order. A waiter
	// always rechecks versions after admission and can abandon the wait.
	for group, name := range historyTargets {
		if target != "" && target != name {
			continue
		}
		gate := s.historyWalk[group]
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for attempt := range 3 {
		if err := ctx.Err(); err != nil {
			return err
		}
		before, err := s.runDirectories(target)
		if err != nil {
			return err
		}
		if mode == runFallback && attempt == 2 {
			before, err = s.awaitRunGap(ctx, target, before)
			if err != nil {
				return err
			}
		}
		var views [len(historyTargets)]runTargetView
		err = read(&views)
		// A concurrent replacement can also make an individual open fail.
		// Recheck membership before exposing that failure as corruption.
		after, statErr := s.runDirectories(target)
		if errors.Is(err, errRunRetry) || statErr != nil || before.changed(after) {
			continue
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if mode == runFallback {
			return nil // a scan never publishes an index
		}
		// The gates prevent another reader publishing either target before
		// this common fence. Never hold mu across I/O, decoding or sorting.
		s.mu.Lock()
		if !s.closed {
			for i, view := range views {
				if view.updated {
					if s.history == nil {
						s.history = make(map[string]*runIndex)
					}
					s.history[historyTargets[i]] = view.index
				}
			}
		}
		s.mu.Unlock()
		return nil
	}
	return errRunRetry
}

type runDirectories [len(historyTargets)]os.FileInfo

func (s *Service) runDirectories(target string) (runDirectories, error) {
	var dirs runDirectories
	for i, name := range historyTargets {
		if target != "" && target != name {
			continue
		}
		info, err := os.Stat(s.runDir(name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			return dirs, ErrStorage
		}
		dirs[i] = info
	}
	return dirs, nil
}

// This fence detects replacement and membership changes during a read.
// It never exempts individual files from version checks.
func (before runDirectories) changed(after runDirectories) bool {
	for i, a := range before {
		b := after[i]
		if a == nil && b == nil {
			continue
		}
		if a == nil || b == nil || !os.SameFile(a, b) || !a.ModTime().Equal(b.ModTime()) || runDirectoryChange(a, b) {
			return true
		}
	}
	return false
}

// Three back-to-back scans can all intersect one short series of renames.
// After two interrupted full scans reserve the final one for a gap. Only
// readers hold the gates, so local writers can keep publishing. The gap
// schedules a fresh read, never proves freshness. Even at the wait limit
// the full read and its closing directory check are both mandatory.
func (s *Service) awaitRunGap(ctx context.Context, target string, before runDirectories) (runDirectories, error) {
	const interval = 20 * time.Millisecond
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for sample := 1; ; sample++ {
		select {
		case <-ctx.Done():
			return before, ctx.Err()
		case <-timer.C:
		}
		after, err := s.runDirectories(target)
		if err != nil || !before.changed(after) || sample == 20 {
			return after, err
		}
		before = after
		timer.Reset(interval)
	}
}

// A view and all names or bodies reachable through it belong to one read.
// Only index may be published, and only after both directories pass the fence.
type runTargetView struct {
	walk    *runWalk
	index   *runIndex
	sorted  []runSortKey
	updated bool
	reorder bool
}

func (s *Service) observeRunTarget(ctx context.Context, group int, w *runWalk) (runTargetView, error) {
	target := historyTargets[group]
	s.mu.Lock()
	old := s.history[target]
	s.mu.Unlock()
	if old != nil && !old.valid(target) {
		old = nil
	}
	err := walkRunFiles(ctx, s.runDir(target), func(name []byte, v runVersion) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if base, ok := bytes.CutSuffix(name, []byte(".json")); ok && ValidID(string(base)) {
			w.add(old, group, name, v)
		}
		return nil
	})
	if err != nil {
		return runTargetView{}, err
	}
	// First reads must open every journal. Use a single directory
	// descriptor until this refresh completes, never across a retry.
	if old == nil && w.total > 0 {
		if close := w.prepareColdJournals(s.runDir(target)); close != nil {
			defer close()
		}
	}
	changed, reorder, err := s.refreshRunGroups(ctx, w, old)
	if err != nil {
		return runTargetView{}, err
	}
	return runTargetView{walk: w, index: old, updated: changed, reorder: reorder}, nil
}

// Wait until both counts are known before choosing the representation.
// A single small target keeps its dense order on the normal history path.
func (view *runTargetView) finish(ctx context.Context, target string, oversize bool) error {
	if !view.updated {
		return nil
	}
	w := view.walk
	if view.reorder {
		if idx := w.prependRun(view.index); idx != nil {
			view.index = idx
		} else {
			w.preferCompact = oversize
			var err error
			view.sorted, view.index, err = w.sortPage(ctx, view.index, 0, w.total)
			if err != nil {
				return err
			}
		}
	} else {
		// A new receipt may change ownership without changing order.
		idx := *view.index
		idx.groups, idx.owners = w.stamps, w.owners
		view.index = &idx
	}
	view.index.seal = view.index.checksum(target)
	return nil
}

func (s *Service) readRunPage(ctx context.Context, target, id string, page, size int, views *[len(historyTargets)]runTargetView) ([]Run, int, error) {
	var matches []runSortKey
	total, keep := 0, 128
	for i, name := range historyTargets {
		if target != "" && target != name {
			continue
		}
		if id != "" {
			r, err := s.readRunContext(ctx, name, id)
			if err == nil {
				// Give a direct hit the same lexical input as a scanned
				// owner in the other target, without opening this directory.
				frame := make([]byte, runNamePrefix, runNamePrefix+len(id)+5)
				frame[0], frame[1] = byte(i), byte(len(id)+5)
				frame = append(frame, id...)
				frame = append(frame, ".json"...)
				matches = append(matches, runSortKey{name: runName(frame), at: r.At, first: &r})
				continue
			}
			if !errors.Is(err, os.ErrNotExist) {
				return nil, 0, err
			}
		}
		view, err := s.observeRunTarget(ctx, i, &runWalk{query: id, keep: keep})
		if err != nil {
			return nil, 0, err
		}
		views[i] = view
		total += view.walk.total
		keep = view.walk.keep
		matches = append(matches, view.walk.matches...)
	}
	start := min((page-1)*size, total)
	end := min(start+size, total)
	// A status or oversized combined read can seed a smaller target with
	// an order that only has cheap edges. On the first interior request
	// replace it with dense ranks if they fit. The same validation fence
	// publishes the replacement. Never keep both orders for one target.
	interior := id == "" && start < end && end > runHeadSize && total-start > runHeadSize
	for i := range views {
		v := &views[i]
		if interior && v.index != nil && v.index.large != nil && v.walk.total <= maxIndexedRuns {
			v.updated, v.reorder = true, true
		}
		if err := v.finish(ctx, historyTargets[i], !interior && total > maxIndexedRuns); err != nil {
			return nil, 0, err
		}
	}
	if id != "" {
		if err := sortRunNames(ctx, matches); err != nil {
			return nil, 0, err
		}
		if err := sortRunTimes(ctx, matches); err != nil {
			return nil, 0, err
		}
		start := min((page-1)*size, len(matches))
		return s.loadRunPage(ctx, id, matches[start:min(start+size, len(matches))], len(matches))
	}
	keys, err := globalRunPage(ctx, views, start, end)
	if err != nil {
		return nil, 0, err
	}
	return s.loadRunPage(ctx, "", keys, total)
}

func (r *Run) matchesRunSelection(at time.Time, id string) bool {
	return r.At.Equal(at) && (id == "" || r.OperationID == id || r.ownsUploadOperation(id))
}

func (s *Service) resolvePageStart(ctx context.Context, r Run, id string) (Run, error) {
	at := r.At
	next, err := s.resolveStartedChecked(ctx, r, func(raw *Run) bool {
		return raw.matchesRunSelection(at, id)
	})
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errRunRetry) {
		return Run{}, errRunRetry
	}
	if err != nil {
		return Run{}, ErrStorage
	}
	return next, nil
}

func (s *Service) loadRunPage(ctx context.Context, id string, keys []runSortKey, total int) ([]Run, int, error) {
	rows := make([]Run, len(keys))
	for i, key := range keys {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if key.first != nil {
			rows[i] = *key.first
			continue
		}
		r := &rows[i]
		_, _, err := s.readJournal(key.name.target(), key.name.id(), r)
		if errors.Is(err, os.ErrNotExist) || err == nil && !r.matchesRunSelection(key.at, id) {
			return nil, 0, errRunRetry
		}
		if err != nil {
			return nil, 0, ErrStorage
		}
		if r.Code == "started" {
			*r, err = s.resolvePageStart(ctx, *r, id)
			if err != nil {
				return nil, 0, err
			}
		}
	}
	return rows, total, nil
}

type visitRunFile func([]byte, runVersion) error

func walkRunFilesPortable(ctx context.Context, dir string, visit visitRunFile) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrStorage
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !ValidID(id) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return ErrStorage
		}
		if err := visit([]byte(e.Name()), journalVersion(info)); err != nil {
			return err
		}
	}
	return nil
}
