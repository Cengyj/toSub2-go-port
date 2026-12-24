package console

import (
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/replenish"
)

type poolHistoryClearResult struct {
	Target   string `json:"target"`
	Cleared  int    `json:"cleared"`
	Retained int    `json:"retained"`
}

var errPoolArchiveFull = errors.New("pool history archive full")

func (s *Server) clearPoolHistory(w http.ResponseWriter, r *http.Request) {
	var request map[string]string
	if !decodeJSON(w, r, &request) {
		return
	}
	target := request["target"]
	if r.URL.RawQuery != "" || len(request) != 1 || target != "all" && !poolPipelineTarget(target) {
		writeError(w, http.StatusBadRequest, "请选择清空记录的目标范围。")
		return
	}
	result, err := s.archivePoolHistory(r.Context(), target)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, result)
	case errors.Is(err, errPoolHistoryChanged), errors.Is(err, accountlock.ErrBusy):
		writeError(w, http.StatusConflict, "巡检记录正在更新，请刷新后重新确认。")
	case errors.Is(err, errPoolArchiveFull):
		writeError(w, http.StatusConflict, "归档清单已达上限，本次未清空记录。")
	case errors.Is(err, maintenance.ErrPaused):
		writeError(w, http.StatusConflict, "维护期间无法清空巡检记录。")
	default:
		writeError(w, http.StatusInternalServerError, "无法确认巡检记录归档，请刷新列表核实。")
	}
}

// Serialize only writers of the display manifest. The coordinator and exact
// receipt lookups continue to use their original journals without this lock.
func (s *Server) archivePoolHistory(ctx context.Context, scope string) (poolHistoryClearResult, error) {
	result := poolHistoryClearResult{Target: scope}
	p := s.poolPipeline
	if p == nil || s.replenish == nil {
		return result, errPoolPipelineStorage
	}
	task, err := maintenance.AcquireTask(p.dataRoot)
	if err != nil {
		return result, err
	}
	defer task()
	unlock, err := accountlock.Acquire("https://pool-history-archive.invalid", p.identity)
	if err != nil {
		return result, err
	}
	defer unlock()
	path := filepath.Join(p.root, poolArchiveFilename)
	archive := s.readPoolHistoryArchive(ctx)
	if archive == nil {
		// List reads fail open. A writer must never replace a damaged manifest.
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return result, errPoolPipelineStorage
		}
		archive = make(poolHistoryArchive)
	} else {
		archive = maps.Clone(archive)
	}
	target := scope
	if scope == "all" {
		target = ""
	}
	snapshot, err := p.historyCycles(ctx, target)
	if err != nil {
		return result, err
	}
	owners, err := poolHistoryOwners(snapshot.rows)
	if err != nil {
		return result, err
	}
	heads, err := s.replenish.RunHistoryHeads(ctx, target)
	if err != nil {
		return result, err
	}
	// A maintenance receipt belongs to its parent. Archive both or neither,
	// counting one row in the unified list.
	linked := make([]*replenish.RunHistoryHead, len(snapshot.rows))
	for i, head := range heads {
		if n, ok := owners[head.Target+"/"+head.OperationID]; ok {
			linked[n] = &heads[i]
			continue
		}
		if !s.replenish.ArchiveSettled(ctx, head) {
			if !s.reviewedLegacyRun(ctx, archive, head) {
				result.Retained++
			}
			continue
		}
		key := poolArchiveKey("run", head.Target, head.OperationID, head.At)
		if _, exists := archive[key]; !exists {
			archive[key] = struct{}{}
			result.Cleared++
		}
	}
	for i, row := range snapshot.rows {
		head := linked[i]
		if !row.settled || row.needsReceipt != (head != nil) || head != nil && !s.replenish.ArchiveSettled(ctx, *head) {
			result.Retained++
			continue
		}
		key := poolArchiveKey("cycle", row.Target, row.ID, row.At)
		if _, exists := archive[key]; exists && (head == nil || archive.includes("run", head.Target, head.OperationID, head.At)) {
			continue
		}
		if head != nil {
			cycle, err := p.hydrateHistoryCycle(ctx, row)
			if err != nil {
				return result, err
			}
			run, err := s.inspectHistoryHead(ctx, *head)
			if err != nil {
				return result, err
			}
			if !ownsMaintenanceRun(cycle.Configuration, cycle.Maintenance, &run) || !cycle.Maintenance.preservesResult(poolMaintenanceProjection(run)) {
				result.Retained++
				continue
			}
			archive[poolArchiveKey("run", head.Target, head.OperationID, head.At)] = struct{}{}
		}
		archive[key] = struct{}{}
		result.Cleared++
	}
	if len(archive) > maxPoolArchiveKeys {
		return result, errPoolArchiveFull
	}
	if err := p.verifyHistorySnapshot(ctx, snapshot); err != nil {
		return result, err
	}
	if result.Cleared == 0 {
		return result, nil
	}
	file := poolArchiveFile{SchemaVersion: 1, Keys: make([]string, 0, len(archive))}
	for digest := range archive {
		file.Keys = append(file.Keys, hex.EncodeToString(digest[:]))
	}
	sort.Strings(file.Keys)
	return result, p.saveJSON(ctx, path, file)
}
