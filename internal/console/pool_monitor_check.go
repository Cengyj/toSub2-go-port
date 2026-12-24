package console

import (
	"errors"
	"net/http"
)

type poolCheckRequest struct {
	Revision         *int64  `json:"revision"`
	Target           string  `json:"target"`
	ConfigRevision   *string `json:"configRevision"`
	PipelineRevision *uint64 `json:"pipelineRevision"`
	CPARevision      *int64  `json:"cpaRevision"`
}

// The editor has no inventory connection for a runtime-only CPA key. Bind
// the public settings generation to that process's private connection epoch.
// The coordinator rechecks the result under its leader and execution leases.
func (s *Server) poolCheckSnapshotLocked(req poolCheckRequest) (poolCheckSnapshot, bool) {
	p := s.poolMonitor
	if req.Revision == nil || *req.Revision != p.Revision || req.Target != p.Target || req.ConfigRevision == nil || req.PipelineRevision == nil {
		return poolCheckSnapshot{}, false
	}
	expected := poolCheckSnapshot{Revision: *req.Revision, Target: req.Target, ConfigRevision: *req.ConfigRevision, PipelineRevision: *req.PipelineRevision}
	if expected.ConfigRevision != "" {
		return expected, req.CPARevision == nil
	}
	if expected.Target != "cpa" || req.CPARevision == nil {
		return poolCheckSnapshot{}, false
	}
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	if s.cpa.persistent || !s.cpaConfiguredLocked() || *req.CPARevision != s.cpa.Revision {
		return poolCheckSnapshot{}, false
	}
	expected.ConfigRevision, expected.RepairOnly = s.poolRepairConnectionRevisionLocked(), true
	return expected, true
}

func (s *Server) checkPoolMonitor(w http.ResponseWriter, r *http.Request) {
	var req poolCheckRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	s.poolMonitorMu.Lock()
	p := s.poolMonitor
	if p.Version == 3 {
		expected, matched := s.poolCheckSnapshotLocked(req)
		if !matched || !p.Enabled || s.poolMonitorError != "" || s.poolMonitorUncertain || s.poolPipeline == nil {
			state := s.publicPoolMonitorStateLocked()
			s.poolMonitorMu.Unlock()
			message := "请读取并保存已启用的巡检策略后再检查"
			if !matched {
				message = "缺少当前目标、连接或巡检版本，或版本已变化。本次未启动，请刷新页面并核对后再执行"
			}
			state["error"], state["outcome"], state["code"], state["uncertain"] = message, "failed", "conflict", false
			writeJSON(w, http.StatusConflict, state)
			return
		}
		s.poolMonitorMu.Unlock()
		err := s.poolPipeline.CheckNow(r.Context(), expected)
		state := s.publicPoolMonitorState()
		if err != nil {
			state["error"], state["outcome"] = "本次巡检尚未完成，请读取原记录核实", "unknown"
			status := http.StatusServiceUnavailable
			switch {
			case errors.Is(err, errPoolPipelineBusy):
				state["error"], state["outcome"], state["code"] = "巡检仍在执行、等待结案或处于维护状态，本次未启动", "failed", "busy"
				status = http.StatusConflict
			case errors.Is(err, errPoolMonitorChanged), errors.Is(err, errPoolMonitorInactive), errors.Is(err, errMonitorInterlock):
				state["error"], state["outcome"], state["code"] = "巡检轮次、策略或连接已变化或无法核实，本次未启动，请重新读取", "failed", "conflict"
				status = http.StatusConflict
			}
			writeJSON(w, status, state)
			return
		}
		writeJSON(w, http.StatusOK, state)
		return
	}
	if req.Target != "" || req.ConfigRevision != nil || req.PipelineRevision != nil || req.CPARevision != nil ||
		req.Revision == nil || *req.Revision != p.Revision || p.Mode == "inventory" || !p.Enabled || s.poolMonitorError != "" || s.poolMonitorUncertain || s.poolMonitorChecking {
		state := s.publicPoolMonitorStateLocked()
		s.poolMonitorMu.Unlock()
		state["error"] = "请重新读取并保存已启用的巡检配置后再检查"
		state["outcome"] = "failed"
		writeJSON(w, http.StatusConflict, state)
		return
	}
	running, configured := s.legacyPoolMonitorAvailability(p.Target)
	if running || !configured {
		state := s.publicPoolMonitorStateLocked()
		s.poolMonitorMu.Unlock()
		message := errPoolMonitorInactive.Error()
		if running {
			message = errPoolMonitorBusy.Error()
		}
		state["error"], state["outcome"], state["uncertain"] = message, "failed", false
		writeJSON(w, http.StatusConflict, state)
		return
	}
	s.poolMonitorChecking = true
	s.poolMonitorMu.Unlock()
	var err error
	if p.Target == "cpa" {
		_, err = s.cpaMonitorCheck(r.Context())
	} else {
		_, err = s.monitorCheck(r.Context(), "manual")
	}
	s.poolMonitorMu.Lock()
	s.poolMonitorChecking = false
	state := s.publicPoolMonitorStateLocked()
	s.poolMonitorMu.Unlock()
	if err != nil {
		for _, known := range []error{errPoolMonitorInactive, errPoolMonitorBusy, errCPAMonitorDisabled, errCPAMonitorBusy, errMonitorInterlock} {
			if errors.Is(err, known) {
				state["error"], state["outcome"], state["uncertain"] = known.Error(), "failed", false
				writeJSON(w, http.StatusConflict, state)
				return
			}
		}
		state["error"] = "本次巡检未完成，请读取状态核对结果"
		if errors.Is(err, errCPAMonitorChanged) {
			// Earlier accounts may already have entered the queue.
			state["error"] = errCPAMonitorChanged.Error()
			state["outcome"], state["uncertain"] = "unknown", true
			writeJSON(w, http.StatusConflict, state)
			return
		}
		state["outcome"], state["uncertain"] = "unknown", true
		writeJSON(w, http.StatusBadGateway, state)
		return
	}
	writeJSON(w, http.StatusOK, state)
}
