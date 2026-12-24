package replenish

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
)

var historyTargets = [...]string{"cpa", "sub2api"}

func (s *Service) Runs(target, id string, page, size int) ([]Run, int, error) {
	return s.RunsContext(context.Background(), target, id, page, size)
}

// RunsContext only reads local state. A canceled HTTP request must not cancel
// accepted work or change the durable receipt that a later request reads.
func (s *Service) RunsContext(ctx context.Context, target, id string, page, size int) ([]Run, int, error) {
	if page < 1 || size < 1 || size > 100 || page > 1000000 || target != "" && !validTarget(target) || id != "" && !ValidID(id) {
		return nil, 0, ErrPolicy
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	rows, total, err := s.queryRunPage(ctx, target, id, page, size)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, err
	}
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if !rows[i].FinishedAt.IsZero() {
			s.checkCPACleanupEvidence(ctx, &rows[i])
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

func (s *Service) queryRunPage(ctx context.Context, target, id string, page, size int) ([]Run, int, error) {
	// A single-target exact lookup never queues behind a scan. Recheck a
	// miss after admission: an exact owner may have appeared while waiting.
	if target != "" && id != "" {
		r, err := s.readRunContext(ctx, target, id)
		if err == nil {
			if page > 1 {
				return []Run{}, 1, nil
			}
			return []Run{r}, 1, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, 0, err
		}
	}
	if !historyVersions {
		return s.scanRuns(ctx, target, id, page, size)
	}
	rows, total, err := s.indexedRuns(ctx, target, id, page, size)
	if errors.Is(err, errRunWalkUnsupported) {
		return s.scanRuns(ctx, target, id, page, size)
	}
	return rows, total, err
}

// Exact lookup takes precedence within each target. Only Claims and Results
// own child IDs. A mention in a later ReceiptCheck does not transfer ownership.
// Filesystems without trustworthy change metadata also use this full scan.
func (s *Service) scanRuns(ctx context.Context, target, id string, page, size int) ([]Run, int, error) {
	var rows []Run
	var total int
	err := s.withRunScan(ctx, target, func() error {
		var err error
		rows, total, err = s.scanRunPage(ctx, target, id, page, size)
		return err
	})
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

func (s *Service) scanRunPage(ctx context.Context, target, id string, page, size int) ([]Run, int, error) {
	rows := []Run{}
	for _, name := range historyTargets {
		if target != "" && name != target {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if id != "" {
			r, err := s.readRunContext(ctx, name, id)
			if err == nil {
				rows = append(rows, r)
				continue
			}
			if !errors.Is(err, os.ErrNotExist) {
				return nil, 0, err
			}
		}
		entries, err := os.ReadDir(s.runDir(name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, 0, ErrStorage
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			base, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !ValidID(base) {
				continue
			}
			r, err := s.loadRun(name, base)
			if err != nil {
				if id != "" {
					return nil, 0, err
				}
				return nil, 0, ErrStorage
			}
			if id != "" && !r.ownsUploadOperation(id) {
				continue
			}
			if r.Code == "started" {
				r, err = s.resolvePageStart(ctx, r, id)
				if err != nil {
					return nil, 0, err
				}
			}
			rows = append(rows, r)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	sort.Slice(rows, func(i, j int) bool { return runBefore(rows[i].At, rows[j].At) })
	start := min((page-1)*size, len(rows))
	return rows[start:min(start+size, len(rows))], len(rows), nil
}
