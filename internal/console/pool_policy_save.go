package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

type poolMonitorRequest struct {
	Version           *int                  `json:"version"`
	Revision          *int64                `json:"revision"`
	CPARevision       *int64                `json:"cpaRevision"`
	Target            *string               `json:"target"`
	Enabled           *bool                 `json:"enabled"`
	ExcludedPlanTypes *[]string             `json:"excludedPlanTypes"`
	IntervalMinutes   *int                  `json:"intervalMinutes"`
	CooldownMinutes   *int                  `json:"cooldownMinutes"`
	Mode              *string               `json:"mode"`
	InventoryPolicy   *replenish.Policy     `json:"inventoryPolicy"`
	AutomationPolicy  *poolAutomationPolicy `json:"automationPolicy"`
}

func (p *poolMonitorRequest) UnmarshalJSON(data []byte) error {
	// decodeJSON already rejects duplicate names and their Go aliases. Null
	// cannot stand for an omitted version or a field of a different schema.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return errors.New("null monitor policy field")
		}
	}
	type body poolMonitorRequest
	raw := struct {
		*body
		InventoryPolicy  json.RawMessage `json:"inventoryPolicy"`
		AutomationPolicy json.RawMessage `json:"automationPolicy"`
	}{body: (*body)(p)}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&raw); err != nil {
		return err
	}
	if raw.InventoryPolicy != nil {
		value, err := decodeUnifiedInventoryPolicy(raw.InventoryPolicy)
		if err != nil {
			return err
		}
		p.InventoryPolicy = &value
	}
	if raw.AutomationPolicy != nil {
		value, err := decodePoolAutomationPolicy(raw.AutomationPolicy)
		if err != nil {
			return err
		}
		p.AutomationPolicy = &value
	}
	return nil
}

func (p poolMonitorRequest) pipeline() bool { return p.Version != nil && *p.Version == 3 }

func (p poolMonitorRequest) complete() bool {
	if p.Revision == nil || p.Target == nil || *p.Target != "cpa" && *p.Target != "sub2api" {
		return false
	}
	if p.CPARevision != nil && (!p.pipeline() || *p.Target != "cpa" || *p.CPARevision < 0 || *p.CPARevision >= 1<<53) {
		return false
	}
	// Successful saves advance the selected revision. The resulting receipt
	// must remain exactly representable in the console.
	if p.InventoryPolicy != nil && p.InventoryPolicy.Revision >= 1<<53-1 {
		return false
	}
	if p.pipeline() {
		return p.Enabled != nil && p.AutomationPolicy != nil && p.InventoryPolicy != nil &&
			p.Mode == nil && p.ExcludedPlanTypes == nil && p.IntervalMinutes == nil && p.CooldownMinutes == nil &&
			completePipelinePolicy(*p.Target, *p.InventoryPolicy)
	}
	if p.Mode != nil && *p.Mode == "inventory" {
		return p.InventoryPolicy != nil
	}
	return (p.Mode == nil || *p.Mode == "accounts") && p.InventoryPolicy == nil && p.Enabled != nil &&
		p.ExcludedPlanTypes != nil && p.IntervalMinutes != nil && p.CooldownMinutes != nil
}

func (s *Server) savePoolMonitor(w http.ResponseWriter, r *http.Request) {
	var req poolMonitorRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !req.pipeline() {
		if snapshot := s.poolSnapshot.Load(); req.Version != nil || req.AutomationPolicy != nil || snapshot != nil && snapshot.settings.Version == 3 {
			writeError(w, http.StatusConflict, "号池策略格式已更新，请刷新页面后保存完整统一策略")
			return
		}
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

// All schema versions commit through one transaction. Workers acquire their
// operation lease before consulting policy, so the writer takes it first too.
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
	if *req.Revision != s.poolMonitor.Revision || !req.pipeline() && s.poolMonitor.Version == 3 {
		return fail(http.StatusConflict, "conflict", "策略已更新，请读取核实后保存；当前草稿保留")
	}
	if req.CPARevision != nil && !s.cpaDraftMatches(ctx, *req.CPARevision) {
		return fail(http.StatusConflict, "conflict", "CPA 服务配置已变化或无法确认，请重新读取并核对原草稿")
	}
	if s.poolMonitorChecking {
		return fail(http.StatusConflict, "busy", "巡检正在执行，原配置未改变")
	}
	if req.pipeline() {
		if s.poolMonitor.Version < 3 && s.jobs != nil && s.jobs.HasLegacyAutomaticWork() {
			return fail(http.StatusConflict, "busy", "旧巡检的自动重登仍在排队或收尾，请等待其结束后应用统一策略；原任务和配置保留")
		}
		if err := s.poolPipelineSaveBarrier(ctx); err != nil {
			if !poolUpdateBusy(err) {
				return fail(http.StatusServiceUnavailable, "save_failed", poolStorageRefusal)
			}
			return fail(http.StatusConflict, "busy", "本轮自动任务尚未结案，请先处理等待输入或待核实的任务；原配置未改变")
		}
	}
	// Only a v2 account-only edit leaves both inventory policies and their
	// selection untouched. All other edits must exclude manual target work.
	if req.InventoryPolicy != nil || s.poolMonitor.Version != 2 {
		if s.replenish == nil {
			return fail(http.StatusServiceUnavailable, "save_failed", "号池策略服务不可用，原配置保留")
		}
		endControl, err := s.replenish.TryHoldControlUpdate(ctx)
		if err != nil {
			if !poolUpdateBusy(err) {
				return fail(http.StatusServiceUnavailable, "save_failed", poolStorageRefusal)
			}
			return fail(http.StatusConflict, "busy", "凭证操作正在进行或尚未结束，请结束或显式取消该操作后保存；原配置未改变")
		}
		defer endControl()
	}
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
	if req.InventoryPolicy != nil {
		s.poolInventoryReceipt(ctx, state, *req.Target)
	}
	return http.StatusOK, state
}

type poolPolicyRejection struct {
	status        int
	code, message string
}

// Work only on a detached candidate. In v1 the projected target may be
// inferred, so advance the selection revision against the disk selection
// captured before projection.
func (s *Server) preparePoolPolicyLocked(ctx context.Context, req poolMonitorRequest, p *poolMonitorSettings) *poolPolicyRejection {
	if err := s.snapshotLegacyInventory(p); err != nil {
		return &poolPolicyRejection{http.StatusConflict, "conflict", "原凭证策略或目标无法确认，未覆盖原配置；请核对历史文件后重新读取"}
	}
	priorTarget := p.InventoryTarget
	if req.pipeline() {
		if s.poolMonitor.Version < 3 {
			// Only a migration commit needs the original, byte-exact archive.
			legacy, err := s.confirmedPoolMonitorData()
			if err != nil {
				return &poolPolicyRejection{http.StatusConflict, "conflict", "原完整策略无法核实，未覆盖配置"}
			}
			p.LegacyConfiguration = legacy
		}
		if err := s.projectPoolPipelineLocked(p); err != nil {
			return &poolPolicyRejection{http.StatusConflict, "conflict", "原完整策略无法核实，未覆盖配置"}
		}
	}
	if req.InventoryPolicy != nil {
		prepare := s.replenish.PreparePolicy
		if req.pipeline() && !*req.Enabled {
			prepare = s.replenish.PreparePausedPolicy
		}
		policy, err := prepare(ctx, *req.Target, *req.InventoryPolicy)
		if err != nil {
			if req.pipeline() {
				return &poolPolicyRejection{http.StatusConflict, "policy_invalid", err.Error()}
			}
			if errors.Is(err, replenish.ErrRevision) || errors.Is(err, replenish.ErrBusy) || errors.Is(err, replenish.ErrPolicyUnreadable) || errors.Is(err, replenish.ErrConnection) {
				return &poolPolicyRejection{http.StatusConflict, "conflict", err.Error()}
			}
			return &poolPolicyRejection{http.StatusBadRequest, "policy_invalid", err.Error()}
		}
		p.InventoryPolicies[*req.Target] = policy
		p.InventoryTarget = *req.Target
		if priorTarget != p.InventoryTarget {
			p.InventoryTargetRevision++
		}
	}
	p.Revision++
	switch {
	case req.pipeline():
		p.Target, p.Enabled = *req.Target, *req.Enabled
		p.AutomationPolicies[p.Target] = req.AutomationPolicy.clone()
		p.projectSelectedPolicy()
	case req.InventoryPolicy != nil:
		p.Mode = "inventory"
	default:
		p.Mode, p.Target, p.Enabled = "accounts", *req.Target, *req.Enabled
		p.ExcludedPlanTypes = *req.ExcludedPlanTypes
		p.IntervalMinutes, p.CooldownMinutes = *req.IntervalMinutes, *req.CooldownMinutes
	}
	if err := p.normalize(); err != nil {
		return &poolPolicyRejection{http.StatusBadRequest, "policy_invalid", err.Error()}
	}
	if req.pipeline() {
		if !p.Enabled {
			return nil
		}
		if configured, _, _ := s.poolPipelineConnection(p.Target, p.InventoryPolicies[p.Target]); !configured {
			return &poolPolicyRejection{http.StatusBadRequest, "connection_unavailable", "请先保存所选目标服务的连接"}
		}
		return nil
	}
	running, configured := s.legacyPoolMonitorAvailability(p.Target)
	if running {
		return &poolPolicyRejection{http.StatusConflict, "busy", "巡检正在进行，请等待结束后保存配置"}
	}
	if p.Mode == "accounts" && p.Enabled && !configured {
		return &poolPolicyRejection{http.StatusBadRequest, "connection_unavailable", "请先保存所选服务的管理地址和管理密钥"}
	}
	return nil
}

// Caller holds poolMonitorMu. Inspect the connection used by the legacy
// scheduler, which can differ from the inventory connection in the editor.
func (s *Server) legacyPoolMonitorAvailability(target string) (running, configured bool) {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	running = s.monitor.Running() || s.monitorCheckActive || s.cpaMonitor.running
	if target == "cpa" {
		configured = s.cpaConfiguredLocked() && s.cpaConnectionConfirmedLocked(context.Background())
	} else {
		configured = s.monitorConfig.BaseURL != "" && s.monitorConfig.APIKey != "" && !s.monitorUncertain &&
			s.legacySub2ConnectionCurrentLocked()
	}
	return running, configured
}

// Readers see either the previous authority or the entire replacement. After
// the rename, even a failed directory sync must keep the new revision visible
// and admission closed until an explicit confirmation.
func (s *Server) publishPoolPolicyLocked(ctx context.Context, p poolMonitorSettings) error {
	closed := &poolMonitorGate{Unified: true, Pipeline: p.Version == 3}
	previous := s.poolMonitorGate.Swap(closed)
	s.poolSnapshotMu.Lock()
	err := s.writePoolMonitor(ctx, p, false)
	uncertain := errors.Is(err, privatefile.ErrDurabilityUncertain)
	if err != nil && !uncertain {
		s.poolSnapshotMu.Unlock()
		s.poolMonitorGate.Store(previous)
		if s.poolMonitor.Version < 3 {
			s.monitorMu.Lock()
			s.updateAutoRepairPolicy()
			s.monitorMu.Unlock()
			s.cpaMu.Lock()
			s.updateCPAAutoRepairPolicyLocked()
			s.cpaMu.Unlock()
		}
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
