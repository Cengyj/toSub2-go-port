package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/replenish"
)

type poolHistoryEntry struct {
	value any
	at    time.Time
	key   string
}

func poolHistoryOwners(cycles []poolHistoryCycleRow) (map[string]int, error) {
	owners := make(map[string]int, len(cycles))
	for n, cycle := range cycles {
		if cycle.MaintenanceID == "" {
			continue
		}
		key := cycle.Target + "/" + cycle.MaintenanceID
		if _, exists := owners[key]; exists {
			return nil, errPoolPipelineStorage
		}
		owners[key] = n
	}
	return owners, nil
}

// Both history sources are read-only. A parent owns its maintenance receipt,
// which is embedded once rather than appearing as a second inspection.
func (s *Server) poolPipelineHistory(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	filter, valid := historyActivity(q)
	page, size, ok := inventoryPage(q)
	target, id := q.Get("target"), q.Get("operationId")
	if err != nil || !ok || !valid || target != "" && !poolPipelineTarget(target) || id != "" && !replenish.ValidID(id) {
		inventoryError(w, inventory.ErrInvalid)
		return
	}
	rows, total, err := s.readPoolActivity(r.Context(), target, id, page, size, filter)
	if err != nil {
		inventoryError(w, err)
		return
	}
	writeInventoryView(w, r, struct {
		Items    []any  `json:"items"`
		Total    int    `json:"total"`
		Activity string `json:"activity,omitempty"`
	}{rows, total, q.Get("activity")})
}

func (s *Server) readPoolHistory(ctx context.Context, target, id string, page, size int) ([]any, int, error) {
	return s.readPoolActivity(ctx, target, id, page, size, 0)
}

func (s *Server) readPoolActivity(ctx context.Context, target, id string, page, size int, filter replenish.RunActivity) ([]any, int, error) {
	for range 3 {
		rows, total, err := s.readPoolHistoryPage(ctx, target, id, page, size, filter)
		if errors.Is(err, errPoolHistoryChanged) {
			continue
		}
		return rows, total, err
	}
	return nil, 0, errPoolPipelineStorage
}

func (s *Server) readPoolHistoryPage(ctx context.Context, target, id string, page, size int, filter replenish.RunActivity) ([]any, int, error) {
	if s.replenish == nil {
		return nil, 0, replenish.ErrStorage
	}
	var snapshot poolHistorySnapshot
	var err error
	if s.poolPipeline != nil {
		snapshot, err = s.poolPipeline.historyCycles(ctx, target)
	}
	if err != nil {
		return nil, 0, err
	}
	cycles := snapshot.rows
	owners, err := poolHistoryOwners(cycles)
	if err != nil {
		return nil, 0, err
	}
	// One slot per parent. Finding any owned child selects that entire
	// inspection, even when a sibling performed the requested action.
	type selection struct {
		selected, activity, sawReceipt bool
	}
	matches := make([]selection, len(cycles))
	for n, cycle := range cycles {
		matches[n].selected = id == "" || cycle.ID == id || cycle.MaintenanceID == id || slices.Contains(cycle.ChildIDs, id)
		matches[n].activity = filter == 0 || cycle.activity&filter != 0
	}
	var rows []poolHistoryEntry
	var archive poolHistoryArchive
	if id == "" {
		// Use the existing version-checked inventory index before decoding a
		// page. Skipping parent-owned rows must not scan all large receipts.
		runs, err := s.replenish.RunHistorySnapshot(ctx, target, filter)
		if err != nil {
			return nil, 0, err
		}
		archive = s.readPoolHistoryArchive(ctx)
		for _, head := range runs.Heads {
			key := head.Target + "/" + head.OperationID
			if owner, linked := owners[key]; linked {
				cycle, match := cycles[owner], &matches[owner]
				match.sawReceipt = true
				// Neither an unexpected receipt after rejected admission nor
				// a changed receipt can be hidden by an earlier archive.
				if cycle.needsReceipt && cycle.archived(archive) &&
					archive.includes("run", head.Target, head.OperationID, head.At) {
					confirmed, err := s.confirmedHistoryMaintenance(ctx, cycle, head, &runs)
					if err != nil {
						return nil, 0, err
					}
					if confirmed {
						match.selected = false
						continue
					}
				}
				if !match.activity {
					match.activity, err = s.historyHeadMatches(ctx, head, filter)
					if err != nil {
						return nil, 0, err
					}
				}
				continue
			}
			if s.archivedRun(ctx, archive, head) {
				continue
			}
			match, err := s.historyHeadMatches(ctx, head, filter)
			if err != nil {
				return nil, 0, err
			}
			if match {
				rows = append(rows, poolHistoryEntry{head, head.At, key})
			}
		}
	} else {
		err := s.walkExactHistory(ctx, target, id, func(run replenish.Run) {
			key := run.Target + "/" + run.OperationID
			match := filter == 0 || run.HistoryActivity()&filter != 0
			if owner, linked := owners[key]; linked {
				entry := &matches[owner]
				entry.selected, entry.sawReceipt = true, true
				entry.activity = entry.activity || match
			} else if match {
				rows = append(rows, poolHistoryEntry{run, run.At, key})
			}
		})
		if err != nil {
			return nil, 0, err
		}
	}
	for n, match := range matches {
		if !match.selected {
			continue
		}
		cycle := cycles[n]
		if !match.sawReceipt && !cycle.needsReceipt && cycle.archived(archive) {
			continue
		}
		if !match.activity {
			// A parent or repair-child lookup does not select the inventory
			// receipt by ID. Include its actions after checking ownership.
			if id == "" || match.sawReceipt || !cycle.needsReceipt {
				continue
			}
			full, err := s.poolPipeline.hydrateHistoryCycle(ctx, cycle)
			if err != nil {
				return nil, 0, err
			}
			run, _, err := s.historyMaintenance(ctx, full)
			if err != nil {
				return nil, 0, err
			}
			if run.HistoryActivity()&filter == 0 {
				continue
			}
			cycle.live = &full
		}
		rows = append(rows, poolHistoryEntry{cycle, cycle.At, cycle.Target + "/" + cycle.ID})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].at.Equal(rows[j].at) {
			return rows[i].key < rows[j].key
		}
		return rows[i].at.After(rows[j].at)
	})
	start, end := min((page-1)*size, len(rows)), min(page*size, len(rows))
	result := make([]any, 0, end-start)
	for _, row := range rows[start:end] {
		if entry, ok := row.value.(poolHistoryCycleRow); ok {
			cycle, err := s.poolPipeline.hydrateHistoryCycle(ctx, entry)
			if err != nil {
				return nil, 0, err
			}
			projected, err := s.projectPoolCycleHistory(ctx, cycle)
			if err != nil {
				return nil, 0, err
			}
			if filter != 0 && entry.activity&filter == 0 {
				// A pending send may have been canceled between selecting
				// the head and hydrating its live receipt. Rebuild the page.
				run, _ := projected["maintenanceRun"].(replenish.Run)
				if run.HistoryActivity()&filter == 0 {
					return nil, 0, errPoolHistoryChanged
				}
			}
			result = append(result, projected)
		} else if head, ok := row.value.(replenish.RunHistoryHead); ok {
			run, err := s.inspectHistoryHead(ctx, head)
			if err != nil {
				return nil, 0, err
			}
			if filter != 0 && run.HistoryActivity()&filter == 0 {
				return nil, 0, errPoolHistoryChanged
			}
			result = append(result, s.independentPoolHistory(ctx, run, snapshot.hasCurrent))
		} else if run, ok := row.value.(replenish.Run); ok {
			result = append(result, s.independentPoolHistory(ctx, run, snapshot.hasCurrent))
		} else {
			return nil, 0, errPoolPipelineStorage
		}
	}
	if s.poolPipeline != nil {
		if err := s.poolPipeline.verifyHistorySnapshot(ctx, snapshot); err != nil {
			return nil, 0, err
		}
	}
	return result, len(rows), ctx.Err()
}

func (s *Server) projectPoolCycleHistory(ctx context.Context, cycle poolPipelineCycle) (map[string]any, error) {
	state, children := cycle.progress()
	cfg := cycle.Configuration
	detail := map[string]any{"cycleId": cycle.ID, "target": cfg.Target, "phase": cycle.Phase, "state": state, "startedAt": cycle.StartedAt,
		"repairCapability": cycle.RepairCapability, "needsReview": cycle.NeedsReview, "code": cycle.Code, "children": children,
		"repairSummary": cycle.RepairSummary, "observationSummary": cycle.ObservationSummary,
		"maintenanceOperationId": cycle.Maintenance.OperationID, "maintenanceCode": cycle.Maintenance.Code,
		"configuration": map[string]any{"autoReloginEnabled": cfg.AutoReloginEnabled, "reloginFirst": cfg.ReloginFirst, "repairBeforeCleanup": cycle.RepairBeforeCleanup, "excludedPlanTypes": append([]string{}, cfg.ExcludedPlanTypes...), "cooldownMinutes": cfg.ReloginCooldownMinutes, "policy": cfg.Policy}}
	result := map[string]any{"action": "pool-inspection", "operationId": cycle.ID, "target": cfg.Target, "at": cycle.StartedAt,
		"code": cycle.Code, "policyRevision": cfg.Revision, "configRevision": cfg.ConfigRevision, "pipeline": detail}
	if !cycle.FinishedAt.IsZero() {
		result["finishedAt"], detail["finishedAt"] = cycle.FinishedAt, cycle.FinishedAt
	}
	if cycle.Phase == "resolved" {
		detail["resolution"], detail["resolvedAt"] = cycle.Resolution, cycle.ResolvedAt
	}
	run, confirmed, err := s.historyMaintenance(ctx, cycle)
	if err != nil {
		return nil, err
	}
	if run.OperationID != "" {
		result["maintenanceRun"] = run
	}
	closedWaiting := cycle.closedWaiting()
	if (cycle.Phase == "settled" || closedWaiting) && cycle.Maintenance.OperationID != "" && cycle.Maintenance.Code != "not_started" &&
		(!confirmed || !matchesHistoryResult(cycle.Maintenance, run)) {
		// Keep the original parent and all surviving evidence available,
		// without turning a missing or changed child into confirmed work.
		detail["state"], detail["needsReview"] = "attention", true
	} else if closedWaiting {
		detail["closedWaiting"] = true
	}
	return result, nil
}

func (s *Server) historyMaintenance(ctx context.Context, cycle poolPipelineCycle) (replenish.Run, bool, error) {
	if cycle.Maintenance.OperationID == "" {
		return replenish.Run{}, false, nil
	}
	var run replenish.Run
	var confirmed bool
	var err error
	if cycle.Phase == "settled" || cycle.closedWaiting() {
		run, confirmed, err = s.replenish.InspectArchiveReceipt(ctx, cycle.Configuration.Target, cycle.Maintenance.OperationID)
	} else {
		run, err = s.replenish.InspectRunReceipt(ctx, cycle.Configuration.Target, cycle.Maintenance.OperationID)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return replenish.Run{}, false, err
	}
	if run.OperationID != "" && !ownsMaintenanceRun(cycle.Configuration, cycle.Maintenance, &run) {
		return replenish.Run{}, false, errPoolPipelineStorage
	}
	return run, confirmed, nil
}

func matchesHistoryResult(prior poolPipelineMaintenance, run replenish.Run) bool {
	state := poolMaintenanceProjection(run)
	// Early schedulers derived due time from the side file at adoption.
	// That pointer can now belong to another run. Keep the parent's recorded
	// interval only for a missing value, never over a contradictory journal.
	if run.IsScheduledMaintenance() && state.NextAt.IsZero() && !prior.NextAt.IsZero() {
		interval := prior.NextAt.Sub(state.FinishedAt)
		if interval >= time.Minute && interval <= 7*24*time.Hour && interval%time.Minute == 0 {
			state.NextAt = prior.NextAt
		}
	}
	return prior.preservesResult(state)
}

// Check the immutable binding stored by the parent. An adopted scheduled
// run keeps its own policy and connection even after the schedule advances.
// Continuing it also requires the live schedule proof in readOwnedMaintenance.
func ownsMaintenanceRun(cfg poolPipelineConfiguration, prior poolPipelineMaintenance, run *replenish.Run) bool {
	if run == nil || cfg.RepairOnly || prior.Code == "not_started" || prior.OperationID == "" ||
		run.Target != cfg.Target || run.OperationID != prior.OperationID ||
		run.PolicyRevision != prior.PolicyRevision || run.ConfigRevision != prior.ConfigRevision {
		return false
	}
	return run.IsScheduledMaintenance() || !run.Scheduled && run.Action == cfg.maintenanceAction() &&
		run.PolicyRevision == cfg.Policy.Revision && run.ConfigRevision == cfg.ConfigRevision
}

// The hint belongs only to independent history rows, never to the inventory
// journal, a nested maintenance receipt, or a v3 automatic operation. The
// write barrier excludes a live parent even outside the filtered target.
func (s *Server) independentPoolHistory(ctx context.Context, run replenish.Run, hasCurrent bool) any {
	if hasCurrent || !s.legacyPoolWait(ctx, &run) {
		return run
	}
	return struct {
		replenish.Run
		LegacyWait bool `json:"legacyWait"`
	}{run, true}
}
