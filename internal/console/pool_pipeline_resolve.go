package console

import (
	"context"
	"errors"
	"net/http"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/replenish"
)

// Resolve ends the parent's wait only. It never changes child settlement,
// delivery evidence, login state or any grant's protection against resend.
func (p *poolPipeline) Resolve(parent context.Context, cycleID string, revision uint64) error {
	_, err := p.resolve(parent, cycleID, revision)
	return err
}

// Return the exact archive while the leader still owns its revision.
// The live card can already point at a different selected target.
func (p *poolPipeline) resolve(parent context.Context, cycleID string, revision uint64) (poolPipelineStatus, error) {
	ctx, finish, err := p.begin(parent)
	if err != nil {
		return poolPipelineStatus{}, err
	}
	defer finish()
	maintenanceRelease, err := maintenance.AcquireTask(p.dataRoot)
	if err != nil {
		return poolPipelineStatus{}, errPoolPipelineBusy
	}
	defer maintenanceRelease()
	policyRelease, err := accountlock.Acquire("https://pool-monitor-interlock.invalid", p.identity)
	if err != nil {
		return poolPipelineStatus{}, errPoolPipelineBusy
	}
	defer policyRelease()
	release, err := p.leader()
	if err != nil {
		return poolPipelineStatus{}, err
	}
	defer release()
	document, err := p.readDocument(ctx)
	if err != nil {
		return poolPipelineStatus{}, err
	}
	cycle := document.Current
	if cycle == nil || cycle.ID != cycleID || document.Revision != revision {
		return poolPipelineStatus{}, errPoolMonitorChanged
	}
	p.confirmAdoption(cycle)
	for i := range cycle.Children {
		child := &cycle.Children[i]
		if child.Admission == "planned" || child.localRefusal() {
			continue
		}
		state, err := p.deps.ChildState(ctx, child.Ref)
		if err == nil && !child.matches(state) {
			return poolPipelineStatus{}, errPoolPipelineBusy
		}
		if err != nil || !state.ExecutionDone {
			if p.deps.ChildInactive == nil {
				return poolPipelineStatus{}, errPoolPipelineBusy
			}
			inactive, checkErr := p.deps.ChildInactive(ctx, child.Ref)
			if checkErr != nil || !inactive {
				return poolPipelineStatus{}, errPoolPipelineBusy
			}
			child.Code = "child_unconfirmed"
			continue
		}
		child.applyReceipt(state, nil)
	}
	cycle.updateRepairCounts()
	maintenanceConflict := false
	if p.deps.ResolveMaintenance != nil {
		state, release, err := p.deps.ResolveMaintenance(ctx, cycle.Configuration, cycle.Maintenance)
		if err != nil {
			return poolPipelineStatus{}, err
		}
		defer release()
		if state.OperationID != cycle.Maintenance.OperationID || state.PolicyRevision != cycle.Maintenance.PolicyRevision ||
			state.ConfigRevision != cycle.Maintenance.ConfigRevision {
			return poolPipelineStatus{}, errPoolPipelineStorage
		}
		prior := cycle.Maintenance
		if !prior.preservesResult(state) {
			// A no-live proof can release the wait, but a missing or
			// contradictory result cannot replace a known terminal one.
			maintenanceConflict = true
		} else {
			cycle.Maintenance = state
		}
	} else if cycle.Maintenance.OperationID != "" && !cycle.Maintenance.Settled {
		return poolPipelineStatus{}, errPoolPipelineBusy
	}
	resolved := *cycle
	resolved.NeedsReview = maintenanceConflict || pipelineNeedsReview(&resolved)
	resolved.Resolution, resolved.Phase = "finish-waiting", "resolved"
	resolved.ResolvedAt = p.now().UTC()
	resolved.FinishedAt = resolved.ResolvedAt
	if resolved.Maintenance.OperationID != "" {
		scheduled, err := p.deps.Schedule(ctx, resolved.Configuration.Target)
		if err != nil {
			return poolPipelineStatus{}, err
		}
		if scheduled.Found && scheduled.OperationID == resolved.Maintenance.OperationID {
			if document.ReleasedOperations == nil {
				document.ReleasedOperations = map[string]string{}
			}
			document.ReleasedOperations[resolved.Configuration.Target] = resolved.Maintenance.OperationID
		}
	}
	if err := p.archiveCycle(ctx, &document, resolved); err != nil {
		return poolPipelineStatus{}, err
	}
	return p.withRecovery(pipelineStatus(document, resolved.Configuration.Target, nil)), nil
}

func (s *Server) resolvePoolPipeline(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var request struct {
		CycleID  string  `json:"cycleId"`
		Revision *uint64 `json:"revision"`
		Action   string  `json:"action"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.CycleID == "" || request.Revision == nil || request.Action != "finish-waiting" {
		writeError(w, http.StatusBadRequest, "结束等待需要本轮编号、当前记录版本和明确操作")
		return
	}
	if s.poolPipeline == nil {
		writeError(w, http.StatusServiceUnavailable, errPoolPipelineStorage.Error())
		return
	}
	receipt, err := s.poolPipeline.resolve(r.Context(), request.CycleID, *request.Revision)
	state := s.publicPoolMonitorState()
	if err != nil {
		status, code, message := http.StatusServiceUnavailable, "resolution_unconfirmed", errPoolPipelineStorage.Error()
		if errors.Is(err, errPoolPipelineBusy) || errors.Is(err, replenish.ErrBusy) {
			status, code, message = http.StatusConflict, "busy", "任务仍在执行、等待输入或无法证明已退出，请先核对原任务；本轮等待未结束"
		} else if errors.Is(err, errPoolMonitorChanged) {
			status, code, message = http.StatusConflict, "conflict", "巡检记录已改变，请重新读取后操作"
		}
		state["error"], state["code"] = message, code
		writeJSON(w, status, state)
		return
	}
	state["pipeline"], state["outcome"] = receipt, "waiting_ended"
	writeJSON(w, http.StatusOK, state)
}
