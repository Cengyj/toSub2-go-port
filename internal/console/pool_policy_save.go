package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

type poolMonitorRequest struct {
	Version          *int                  `json:"version"`
	Revision         *int64                `json:"revision"`
	CPARevision      *int64                `json:"cpaRevision,omitempty"`
	Target           *string               `json:"target"`
	Enabled          *bool                 `json:"enabled"`
	InventoryPolicy  *replenish.Policy     `json:"inventoryPolicy"`
	AutomationPolicy *poolAutomationPolicy `json:"automationPolicy"`
}

func (p *poolMonitorRequest) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if !completeSettingsFields(fields, reflect.TypeFor[poolMonitorRequest]()) {
		return errors.New("incomplete monitor policy")
	}
	type body poolMonitorRequest
	raw := struct {
		*body
		InventoryPolicy  json.RawMessage `json:"inventoryPolicy"`
		AutomationPolicy json.RawMessage `json:"automationPolicy"`
	}{body: (*body)(p)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	inventory, err := replenish.DecodePolicy(raw.InventoryPolicy)
	if err != nil {
		return err
	}
	automation, err := decodePoolAutomationPolicy(raw.AutomationPolicy)
	if err != nil {
		return err
	}
	p.InventoryPolicy, p.AutomationPolicy = &inventory, &automation
	return nil
}

func (p poolMonitorRequest) complete() bool {
	if p.Version == nil || *p.Version != 3 || p.Revision == nil || *p.Revision < 0 || *p.Revision >= 1<<53-1 || p.Target == nil ||
		*p.Target != "cpa" && *p.Target != "sub2api" || p.Enabled == nil || p.AutomationPolicy == nil || p.InventoryPolicy == nil {
		return false
	}
	if (*p.Target == "cpa") != (p.CPARevision != nil) || p.CPARevision != nil && (*p.CPARevision < 0 || *p.CPARevision >= 1<<53) {
		return false
	}
	// The next revision must still have an exact representation in the console.
	return p.InventoryPolicy.Revision < 1<<53-1 && completePipelinePolicy(*p.Target, *p.InventoryPolicy)
}

func (s *Server) savePoolMonitor(w http.ResponseWriter, r *http.Request) {
	var req poolMonitorRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.complete() {
		writeError(w, http.StatusBadRequest, "保存需要当前版本、目标以及完整的号池监控策略")
		return
	}
	status, state := s.commitPoolPolicy(r.Context(), req)
	// Release all leases before waking workers. A denied wakeup could defer
	// inspection by a full interval. A slow response must not block admission.
	if status == http.StatusOK {
		s.wakePoolMonitorSchedulers()
	}
	writeJSON(w, status, state)
}

func (s *Server) poolPipelineSaveBarrier(ctx context.Context) error {
	if s.poolPipeline == nil {
		return nil
	}
	return s.poolPipeline.SaveBarrier(ctx)
}

// A runtime-only CPA connection has no inventory revision. Compare its
// settings generation while the writer lease excludes connection changes,
// including a peer replacement since the editor loaded the draft.
func (s *Server) cpaDraftMatches(ctx context.Context, revision int64) bool {
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	if s.cpa.Revision != revision {
		return false
	}
	saved, err := s.readCPAConnectionAuthority(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return revision == 0 && s.cpa.BaseURL == ""
	}
	return err == nil && s.cpaConnectionMatchesLocked(saved)
}

// Workers acquire their operation lease before consulting policy, so the
// writer takes it first too.
func (s *Server) commitPoolPolicy(ctx context.Context, req poolMonitorRequest) (int, map[string]any) {
	if s.jobs != nil {
		resume := s.jobs.PauseAutomaticRepairs()
		defer resume()
	}
	id, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	var release func() error
	if err == nil {
		release, err = accountlock.Acquire("https://pool-monitor-interlock.invalid", id)
	}
	if err != nil {
		state := s.publicPoolMonitorState()
		if !poolUpdateBusy(err) {
			state["error"], state["outcome"], state["code"], state["uncertain"] = poolStorageRefusal, "failed", "save_failed", false
			return http.StatusServiceUnavailable, state
		}
		state["error"], state["outcome"], state["code"], state["uncertain"] = "自动任务正在运行或等待确认，请在任务结束后保存；原配置未改变", "failed", "busy", false
		return http.StatusConflict, state
	}
	defer release()
	s.poolMonitorMu.Lock()
	defer s.poolMonitorMu.Unlock()
	fail := func(status int, code, message string) (int, map[string]any) {
		state := s.publicPoolMonitorStateLocked()
		state["error"], state["outcome"], state["code"], state["uncertain"] = message, "failed", code, false
		if code == "save_unknown" {
			state["outcome"], state["uncertain"] = "unknown", true
		}
		return status, state
	}
	if !s.poolMonitorSchemaKnown || *req.Revision != s.poolMonitor.Revision {
		return fail(http.StatusConflict, "conflict", "策略已更新，请读取核实后保存；当前草稿保留")
	}
	if req.CPARevision != nil && !s.cpaDraftMatches(ctx, *req.CPARevision) {
		return fail(http.StatusConflict, "conflict", "CPA 服务配置已变化或无法确认，请重新读取并核对原草稿")
	}
	if err := s.poolPipelineSaveBarrier(ctx); err != nil {
		if !poolUpdateBusy(err) {
			return fail(http.StatusServiceUnavailable, "save_failed", poolStorageRefusal)
		}
		return fail(http.StatusConflict, "busy", "本轮自动任务尚未结案，请先处理等待输入或待核实的任务。原配置未改变")
	}
	if s.replenish == nil {
		return fail(http.StatusServiceUnavailable, "save_failed", "号池策略服务不可用，原配置保留")
	}
	endControl, err := s.replenish.TryHoldControlUpdate(ctx)
	if err != nil {
		if !poolUpdateBusy(err) {
			return fail(http.StatusServiceUnavailable, "save_failed", poolStorageRefusal)
		}
		return fail(http.StatusConflict, "busy", "凭证操作正在进行或尚未结束，请结束或显式取消该操作后保存。原配置未改变")
	}
	defer endControl()
	p := s.poolMonitor.clone()
	if rejected := s.preparePoolPolicyLocked(ctx, req, &p); rejected != nil {
		return fail(rejected.status, rejected.code, rejected.message)
	}
	if err := s.publishPoolPolicyLocked(ctx, p); err != nil {
		switch {
		case errors.Is(err, privatefile.ErrDurabilityUncertain):
			return fail(http.StatusServiceUnavailable, "save_unknown", s.poolMonitorError)
		case errors.Is(err, errPoolMonitorChanged):
			return fail(http.StatusConflict, "conflict", errPoolMonitorChanged.Error())
		default:
			return fail(http.StatusInternalServerError, "save_failed", "号池监控保存失败，原配置保留")
		}
	}
	state := s.publicPoolMonitorStateLocked()
	s.poolInventoryReceipt(ctx, state, *req.Target)
	return http.StatusOK, state
}

type poolPolicyRejection struct {
	status        int
	code, message string
}

// Edit a detached copy so the inactive target and all switches survive
// validation errors, a busy lease, or a failed write unchanged.
func (s *Server) preparePoolPolicyLocked(ctx context.Context, req poolMonitorRequest, p *poolMonitorSettings) *poolPolicyRejection {
	prepare := s.replenish.PreparePolicy
	if !*req.Enabled {
		prepare = s.replenish.PreparePausedPolicy
	}
	policy, err := prepare(ctx, *req.Target, *req.InventoryPolicy)
	if err != nil {
		return &poolPolicyRejection{http.StatusConflict, "policy_invalid", err.Error()}
	}
	if p.Target != *req.Target {
		p.InventoryTargetRevision++
	}
	p.Revision++
	p.Target, p.Enabled = *req.Target, *req.Enabled
	p.InventoryPolicies[p.Target] = policy
	p.AutomationPolicies[p.Target] = req.AutomationPolicy.clone()
	p.projectSelectedPolicy()
	if err := p.normalize(); err != nil {
		return &poolPolicyRejection{http.StatusBadRequest, "policy_invalid", err.Error()}
	}
	if p.Enabled {
		if configured, _, _ := s.poolPipelineConnection(p.Target, policy); !configured {
			return &poolPolicyRejection{http.StatusBadRequest, "connection_unavailable", "请先保存所选目标服务的连接"}
		}
	}
	return nil
}

// Readers see either the previous authority or the entire replacement. After
// the rename, even a failed directory sync must keep the new revision visible
// and admission closed until an explicit confirmation.
func (s *Server) publishPoolPolicyLocked(ctx context.Context, p poolMonitorSettings) error {
	closed := &poolMonitorGate{}
	previous := s.poolMonitorGate.Swap(closed)
	s.poolSnapshotMu.Lock()
	err := s.writePoolMonitor(ctx, p, false)
	uncertain := errors.Is(err, privatefile.ErrDurabilityUncertain)
	if err != nil && !uncertain {
		s.poolSnapshotMu.Unlock()
		s.poolMonitorGate.Store(previous)
		return err
	}
	s.poolMonitor, s.poolMonitorSchemaKnown, s.poolMonitorUncertain, s.poolMonitorError = p, true, uncertain, ""
	if uncertain {
		s.poolMonitorError = "配置已替换但持久化未确认，自动任务已暂停；请读取核实后重新保存"
	}
	s.publishPoolSnapshotLocked()
	s.poolSnapshotMu.Unlock()
	if err := s.applyPoolMonitorLocked(false); err != nil {
		s.poolMonitorError = "策略已保存但运行状态未确认，自动任务已暂停"
		s.poolMonitorGate.Store(closed)
		return privatefile.ErrDurabilityUncertain
	}
	return err
}
