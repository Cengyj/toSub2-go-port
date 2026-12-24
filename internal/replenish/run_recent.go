package replenish

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/privatefile"
)

// last.json is a lookup hint, never proof of an outcome. An active writer
// can change directory metadata repeatedly. Keep its previous completion
// available without scanning unrelated operations, but verify the source.
func (s *Service) recentRun(ctx context.Context, target string, running bool, digest *[sha256.Size]byte) (Run, error) {
	if err := ctx.Err(); err != nil {
		return Run{}, err
	}
	dir, err := os.Stat(s.runDir(target))
	if errors.Is(err, os.ErrNotExist) {
		return Run{}, os.ErrNotExist
	}
	if err != nil || !dir.IsDir() {
		return Run{}, ErrStorage
	}
	if running {
		var hint Run
		if read(s.path(target, "last"), &hint) == nil && hint.Schema == 1 && hint.Target == target && ValidID(hint.OperationID) {
			run, err := s.loadRun(target, hint.OperationID)
			if err == nil && !run.FinishedAt.IsZero() {
				return run, nil
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return Run{}, err
			}
		}
	}
	// A newer hint timestamp says nothing about which journal finished
	// last. Validate every version before using any completion summary.
	var latest Run
	var info os.FileInfo
	if historyVersions {
		err = s.withRunViews(ctx, target, runIndexed, func(views *[len(historyTargets)]runTargetView) error {
			for i, name := range historyTargets {
				if name != target {
					continue
				}
				view, err := s.observeRunTarget(ctx, i, &runWalk{completionsOnly: true})
				if err != nil {
					return err
				}
				if err := view.finish(ctx, target, false); err != nil {
					return err
				}
				views[i] = view
				latest, info, err = s.readLatestCompletion(ctx, view.walk, digest)
				return err
			}
			return ErrPolicy
		})
	}
	if !historyVersions || errors.Is(err, errRunRetry) || errors.Is(err, errRunWalkUnsupported) {
		// A retried walk may have produced a digest for a discarded view.
		if digest != nil {
			*digest = [sha256.Size]byte{}
		}
		latest, err = s.scanCompletions(ctx, target)
		if err == nil && latest.OperationID != "" {
			info = s.completionHint(&latest, nil)
		}
	}
	if err != nil {
		return Run{}, err
	}
	if latest.OperationID == "" {
		return Run{}, os.ErrNotExist
	}
	if err := ctx.Err(); err != nil {
		return Run{}, err
	}
	if info != nil {
		dir, err := os.Stat(s.runDir(target))
		if err != nil {
			return Run{}, ErrStorage
		}
		if !dir.ModTime().After(info.ModTime()) {
			return latest, nil
		}
	}
	if err := privatefile.SyncDirectory(s.runDir(target)); err != nil {
		return Run{}, ErrStorage
	}
	return latest, nil
}

// Always choose and strictly validate the authoritative journal first.
// Only a byte-identical hint may skip its own decode. Different encodings
// and scan fallbacks still use the original identity and completion check.
// Neither buffer is retained by the index or held by a queued reader.
func (s *Service) completionHint(latest *Run, encoded []byte) os.FileInfo {
	data, info, err := readMetadataFile(s.path(latest.Target, "last"), os.Open)
	if err != nil {
		return nil
	}
	if encoded != nil && bytes.Equal(encoded, data) {
		return info
	}
	var hint Run
	if authmaterial.DecodeMetadata(data, &hint) != nil || hint.Schema != 1 || hint.Target != latest.Target ||
		hint.OperationID != latest.OperationID || !hint.FinishedAt.Equal(latest.FinishedAt) {
		return nil
	}
	return info
}

func (g *runGroupStamp) completion() time.Time {
	return time.Unix(int64(g.seconds), int64(g.nanos)).UTC()
}

// The scan visits full file names in lexical order, retaining the first
// on equal FinishedAt. Reproduce that rule within and across groups.
func (s *Service) readLatestCompletion(ctx context.Context, w *runWalk, digest *[sha256.Size]byte) (Run, os.FileInfo, error) {
	var selected runName
	var finished time.Time
	for i := range w.stamps {
		stamp := &w.stamps[i]
		if stamp.last == 0 || selected != "" && stamp.completion().Before(finished) {
			continue
		}
		for j, name := range w.groups[i].entries {
			if j+1 == stamp.last {
				if selected == "" || stamp.completion().After(finished) || name.file() < selected.file() {
					selected, finished = name, stamp.completion()
				}
				break
			}
		}
	}
	if err := ctx.Err(); err != nil || selected == "" {
		return Run{}, nil, err
	}
	var r Run
	data, _, err := s.readJournal(selected.target(), selected.id(), &r)
	if errors.Is(err, os.ErrNotExist) || err == nil && !r.FinishedAt.Equal(finished) {
		return Run{}, nil, errRunRetry
	}
	if err != nil {
		return Run{}, nil, err
	}
	if err := ctx.Err(); err != nil {
		return Run{}, nil, err
	}
	if digest != nil {
		*digest = sha256.Sum256(data)
	}
	return r, s.completionHint(&r, data), nil
}

func (s *Service) scanCompletions(ctx context.Context, target string) (Run, error) {
	var latest Run
	err := s.withRunScan(ctx, target, func() error {
		var err error
		latest, err = s.scanLatestCompletion(ctx, target)
		return err
	})
	if err != nil {
		return Run{}, err
	}
	return latest, nil
}

func (s *Service) scanLatestCompletion(ctx context.Context, target string) (Run, error) {
	entries, err := os.ReadDir(s.runDir(target))
	if err != nil {
		return Run{}, ErrStorage
	}
	var latest Run
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return Run{}, err
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !ValidID(id) {
			continue
		}
		run, err := s.loadRun(target, id)
		if err != nil {
			return Run{}, ErrStorage
		}
		if !run.FinishedAt.IsZero() && (latest.OperationID == "" || run.FinishedAt.After(latest.FinishedAt)) {
			latest = run
		}
	}
	return latest, nil
}
