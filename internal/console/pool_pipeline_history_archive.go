package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

// Normal display archival requires individually verified, settled receipts.
// Hash the kind, target, operation ID and UTC start time on separate lines.
// A cycle and its nested run have distinct keys. No time cutoff, operation
// prefix or pending count can prove the outcome of a different operation.
type poolHistoryArchive map[[sha256.Size]byte]struct{}

// Keep at most one immutable set of 16,384 binary digests per pipeline.
// Larger manifests remain readable without retaining them between requests.
const maxPoolHistoryCachedArchiveKeys = 16384
const maxPoolArchiveKeys = 100000
const poolArchiveFilename = "history-archive.json"

type poolArchiveFile struct {
	SchemaVersion int      `json:"schemaVersion"`
	Keys          []string `json:"keys"`
}

type poolHistoryArchiveSnapshot struct {
	version privatefile.Version
	keys    poolHistoryArchive
}

func (s *Server) readPoolHistoryArchive(ctx context.Context) poolHistoryArchive {
	p := s.poolPipeline
	if p == nil || ctx.Err() != nil {
		return nil
	}
	// An optional display preference must never become a dependency of
	// the scheduler, startup recovery, or the exact receipt lookup. Reject
	// the whole list on a malformed entry or an uncertain file replacement.
	path := filepath.Join(p.root, poolArchiveFilename)
	const maxBytes = 8 << 20
	cached := p.history.archive.Load()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		if cached != nil {
			p.history.archive.CompareAndSwap(cached, nil)
		}
		return nil
	}
	// Version covers the inode, permissions and change time. Capture it
	// before reading: a weak Linux version must never become trusted just
	// because decoding the file took it past the timestamp safety window.
	version := privatefile.VersionOf(info)
	if cached != nil {
		if cached.version.Matches(version) {
			if ctx.Err() != nil {
				return nil
			}
			return cached.keys
		}
		p.history.archive.CompareAndSwap(cached, nil)
	}
	data, before, err := p.readPrivate(ctx, path)
	if err != nil || len(data) > maxBytes || bytes.Count(data, []byte(",")) > maxPoolArchiveKeys {
		return nil
	}
	var file poolArchiveFile
	if decodePoolJournal(data, &file) != nil || file.SchemaVersion != 1 || len(file.Keys) == 0 || len(file.Keys) > maxPoolArchiveKeys || ctx.Err() != nil {
		return nil
	}
	archive := make(poolHistoryArchive, len(file.Keys))
	for _, key := range file.Keys {
		var digest [sha256.Size]byte
		if len(key) != hex.EncodedLen(len(digest)) || strings.ToLower(key) != key {
			return nil
		}
		if _, err := hex.Decode(digest[:], []byte(key)); err != nil {
			return nil
		}
		if _, exists := archive[digest]; exists {
			return nil
		}
		archive[digest] = struct{}{}
	}
	after, err := os.Lstat(path)
	if err != nil || !samePoolJournalFile(before, after) || ctx.Err() != nil {
		return nil
	}
	if len(archive) <= maxPoolHistoryCachedArchiveKeys && version.Matches(privatefile.VersionOf(after)) {
		p.history.archive.CompareAndSwap(nil, &poolHistoryArchiveSnapshot{version: version, keys: archive})
	}
	return archive
}

func (a poolHistoryArchive) includes(kind, target, id string, at time.Time) bool {
	if len(a) == 0 || at.IsZero() {
		return false
	}
	_, ok := a[poolArchiveKey(kind, target, id, at)]
	return ok
}

func poolArchiveKey(kind, target, id string, at time.Time) [sha256.Size]byte {
	var buf [160]byte
	data := append(buf[:0], kind...)
	data = append(append(data, '\n'), target...)
	data = append(append(data, '\n'), id...)
	data = at.UTC().AppendFormat(append(data, '\n'), time.RFC3339Nano)
	return sha256.Sum256(data)
}

func (s *Server) archivedRun(ctx context.Context, archive poolHistoryArchive, head replenish.RunHistoryHead) bool {
	if archive.includes("run", head.Target, head.OperationID, head.At) {
		return s.replenish.ArchiveSettled(ctx, head)
	}
	return s.reviewedLegacyRun(ctx, archive, head)
}

// An offline review can dismiss a specific old display receipt without
// certifying its delivery. Neither normal clear nor recovery writes these
// keys. Even a change under the same operation ID invalidates the review.
func (s *Server) reviewedLegacyRun(ctx context.Context, archive poolHistoryArchive, head replenish.RunHistoryHead) bool {
	if head.Target != "sub2api" || !archive.includes("legacy-review", head.Target, head.OperationID, head.At) {
		return false
	}
	r, err := s.inspectHistoryHead(ctx, head)
	if err != nil || r.Schema != 1 || r.FinishedAt.Before(r.At) || r.InspectionCode == "local_commit_pending" ||
		len(r.AccountAttempts) != 0 || r.CleanupStage != nil || r.ReplenishStage != nil || r.CleanupDispatched != 0 {
		return false
	}
	manual := r.Action == "manual-upload" && (r.Code == "verification_pending" || r.Code == "management_denied")
	if !manual && !(r.Action == "automatic" && r.Code == "quota_incomplete") {
		return false
	}
	data, err := json.Marshal(r)
	if err != nil {
		return false
	}
	_, reviewed := archive[sha256.Sum256(append([]byte("legacy-receipt\n"), data...))]
	return reviewed
}

func (s *Server) inspectHistoryHead(ctx context.Context, head replenish.RunHistoryHead) (replenish.Run, error) {
	run, err := s.replenish.InspectRunReceipt(ctx, head.Target, head.OperationID)
	if err == nil && (run.OperationID != head.OperationID || run.Target != head.Target || !run.At.Equal(head.At)) {
		return replenish.Run{}, errPoolHistoryChanged
	}
	return run, err
}

func (s *Server) historyHeadMatches(ctx context.Context, head replenish.RunHistoryHead, filter replenish.RunActivity) (bool, error) {
	if match, certain := head.MatchesActivity(filter); certain {
		return match, nil
	}
	run, err := s.inspectHistoryHead(ctx, head)
	return err == nil && run.HistoryActivity()&filter != 0, err
}

// Keep exact-ID precedence per target, including child ownership. An
// exact lookup bypasses display archival but still honors the filter.
func (s *Server) walkExactHistory(ctx context.Context, target, id string, visit func(replenish.Run)) error {
	for page := 1; ; page++ {
		rows, total, err := s.replenish.RunsContext(ctx, target, id, page, 100)
		if err != nil {
			return err
		}
		for _, run := range rows {
			visit(run)
		}
		if page*100 >= total {
			return ctx.Err()
		}
	}
}

// Compatibility lists show raw inventory runs, including maintenance
// receipts. Keep their original order and hydrate only the requested page.
func (s *Server) readInventoryHistory(ctx context.Context, target, id string, page, size int, filter replenish.RunActivity) ([]replenish.Run, int, error) {
	if id != "" {
		if filter == 0 {
			return s.replenish.RunsContext(ctx, target, id, page, size)
		}
		rows, total := []replenish.Run{}, 0
		err := s.walkExactHistory(ctx, target, id, func(run replenish.Run) {
			if run.HistoryActivity()&filter == 0 {
				return
			}
			if total >= (page-1)*size && len(rows) < size {
				rows = append(rows, run)
			}
			total++
		})
		if err != nil {
			return nil, 0, err
		}
		return rows, total, nil
	}
	archive := s.readPoolHistoryArchive(ctx)
	if len(archive) == 0 && filter == 0 {
		return s.replenish.RunsContext(ctx, target, id, page, size)
	}
retry:
	for range 3 {
		heads, err := s.replenish.RunHistoryActivityHeads(ctx, target, filter)
		if err != nil {
			return nil, 0, err
		}
		visible := heads[:0]
		for _, head := range heads {
			if s.archivedRun(ctx, archive, head) {
				continue
			}
			match, err := s.historyHeadMatches(ctx, head, filter)
			if errors.Is(err, errPoolHistoryChanged) {
				continue retry
			}
			if err != nil {
				return nil, 0, err
			}
			if match {
				visible = append(visible, head)
			}
		}
		start, end := min((page-1)*size, len(visible)), min(page*size, len(visible))
		rows := make([]replenish.Run, 0, end-start)
		for _, head := range visible[start:end] {
			run, err := s.inspectHistoryHead(ctx, head)
			if errors.Is(err, errPoolHistoryChanged) {
				continue retry
			}
			if err != nil {
				return nil, 0, err
			}
			if filter != 0 && run.HistoryActivity()&filter == 0 {
				continue retry
			}
			rows = append(rows, run)
		}
		return rows, len(visible), ctx.Err()
	}
	return nil, 0, replenish.ErrStorage
}
