package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

// Versions 1 and 2 retain the account policy as the top-level fields. In v3
// those fields project the selected target's rules for compatibility. Its
// independent policies and the shared enabled bit drive the only scheduler.
type poolMonitorSettings struct {
	Version                 int                             `json:"version"`
	Revision                int64                           `json:"revision"`
	Target                  string                          `json:"target"`
	Enabled                 bool                            `json:"enabled"`
	ExcludedPlanTypes       []string                        `json:"excludedPlanTypes"`
	IntervalMinutes         int                             `json:"intervalMinutes"`
	CooldownMinutes         int                             `json:"cooldownMinutes"`
	Mode                    string                          `json:"mode,omitempty"`
	InventoryTarget         string                          `json:"inventoryTarget,omitempty"`
	InventoryTargetRevision int64                           `json:"inventoryTargetRevision,omitempty"`
	InventoryPolicies       map[string]replenish.Policy     `json:"inventoryPolicies,omitempty"`
	AutomationPolicies      map[string]poolAutomationPolicy `json:"automationPolicies,omitempty"`
	LegacyConfiguration     []byte                          `json:"legacyConfiguration,omitempty"`
}

var (
	errPoolMonitorInactive = errors.New("所选服务尚未启用或连接不可用，请先保存巡检配置")
	errPoolMonitorBusy     = errors.New("巡检正在进行，请稍后查看结果")
	errPoolMonitorChanged  = errors.New("号池监控文件已变化、无法核实或正在写入，本次未覆盖原文件")
)

type poolMonitorGate struct {
	Target   string
	Enabled  bool
	Mode     string
	Unified  bool
	Pipeline bool
}

// An existing authoritative file must contain the complete schema. Defaults
// are reserved for a missing-file migration, never for partial/corrupt JSON.
func (p *poolMonitorSettings) UnmarshalJSON(data []byte) error {
	var value struct {
		Version                 *int                       `json:"version"`
		Revision                *int64                     `json:"revision"`
		Target                  *string                    `json:"target"`
		Enabled                 *bool                      `json:"enabled"`
		ExcludedPlanTypes       *[]string                  `json:"excludedPlanTypes"`
		IntervalMinutes         *int                       `json:"intervalMinutes"`
		CooldownMinutes         *int                       `json:"cooldownMinutes"`
		Mode                    *string                    `json:"mode"`
		InventoryTarget         *string                    `json:"inventoryTarget"`
		InventoryTargetRevision *int64                     `json:"inventoryTargetRevision"`
		InventoryPolicies       map[string]json.RawMessage `json:"inventoryPolicies"`
		AutomationPolicies      map[string]json.RawMessage `json:"automationPolicies"`
		LegacyConfiguration     []byte                     `json:"legacyConfiguration"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := authmaterial.DecodeMetadata(data, &value); err != nil {
		return err
	}
	if err := d.Decode(&value); err != nil {
		return err
	}
	if value.Version == nil || value.Revision == nil || value.Target == nil || value.Enabled == nil || value.ExcludedPlanTypes == nil || value.IntervalMinutes == nil || value.CooldownMinutes == nil {
		return errors.New("incomplete shared pool monitor configuration")
	}
	*p = poolMonitorSettings{Version: *value.Version, Revision: *value.Revision, Target: *value.Target, Enabled: *value.Enabled, ExcludedPlanTypes: *value.ExcludedPlanTypes, IntervalMinutes: *value.IntervalMinutes, CooldownMinutes: *value.CooldownMinutes}
	if p.Version == 2 || p.Version == 3 {
		if p.Version == 2 && value.Mode == nil || value.InventoryTarget == nil || value.InventoryTargetRevision == nil || len(value.InventoryPolicies) != 2 {
			return errors.New("incomplete unified monitor configuration")
		}
		p.InventoryTarget, p.InventoryTargetRevision = *value.InventoryTarget, *value.InventoryTargetRevision
		if value.Mode != nil {
			p.Mode = *value.Mode
		}
		p.InventoryPolicies = make(map[string]replenish.Policy, 2)
		for _, target := range []string{"sub2api", "cpa"} {
			policy, err := decodeUnifiedInventoryPolicy(value.InventoryPolicies[target])
			if err != nil {
				return err
			}
			p.InventoryPolicies[target] = policy
		}
		if p.Version == 3 {
			if value.Mode != nil || len(value.AutomationPolicies) != 2 {
				return errors.New("incomplete pipeline monitor configuration")
			}
			p.AutomationPolicies = make(map[string]poolAutomationPolicy, 2)
			for _, target := range []string{"sub2api", "cpa"} {
				policy, err := decodePoolAutomationPolicy(value.AutomationPolicies[target])
				if err != nil {
					return err
				}
				p.AutomationPolicies[target] = policy
			}
			p.LegacyConfiguration = bytes.Clone(value.LegacyConfiguration)
		} else if value.AutomationPolicies != nil || len(value.LegacyConfiguration) != 0 {
			return errors.New("version 2 cannot contain pipeline policy fields")
		}
	} else if value.Mode != nil || value.InventoryTarget != nil || value.InventoryTargetRevision != nil || value.InventoryPolicies != nil {
		return errors.New("version 1 cannot contain unified policy fields")
	}
	if p.Version == 1 && (value.AutomationPolicies != nil || len(value.LegacyConfiguration) != 0) {
		return errors.New("version 1 cannot contain pipeline policy fields")
	}
	return nil
}

func (p poolMonitorSettings) clone() poolMonitorSettings {
	p.ExcludedPlanTypes = append([]string{}, p.ExcludedPlanTypes...)
	p.LegacyConfiguration = bytes.Clone(p.LegacyConfiguration)
	if p.AutomationPolicies != nil {
		original := p.AutomationPolicies
		p.AutomationPolicies = make(map[string]poolAutomationPolicy, len(original))
		for target, policy := range original {
			p.AutomationPolicies[target] = policy.clone()
		}
	}
	p.InventoryPolicies = maps.Clone(p.InventoryPolicies)
	return p
}
func (p *poolMonitorSettings) normalize() error {
	if p.Version == 3 {
		return p.normalizePipeline()
	}
	if p.Version != 1 && p.Version != 2 || p.Revision < 0 || p.Revision >= 1<<53-1 || p.Target != "sub2api" && p.Target != "cpa" {
		return errors.New("号池监控配置无效，请重新读取并保存")
	}
	options := cpaMonitorOptions{ExcludedPlanTypes: p.ExcludedPlanTypes, IntervalMinutes: p.IntervalMinutes, CooldownMinutes: p.CooldownMinutes}
	if err := options.normalize(); err != nil {
		return errors.New("巡检间隔须为 1 到 1440 分钟，重登冷却须为 0 到 1440 分钟的整数，0 表示不限制冷却；排除套餐须为有效选项")
	}
	p.ExcludedPlanTypes = options.ExcludedPlanTypes
	if p.Version == 2 {
		if p.Mode != "accounts" && p.Mode != "inventory" || p.InventoryTargetRevision < 0 || p.InventoryTargetRevision >= 1<<53-1 ||
			p.InventoryTarget != "" && p.InventoryTarget != "cpa" && p.InventoryTarget != "sub2api" ||
			p.InventoryTarget == "" && (p.InventoryTargetRevision != 0 || p.Mode == "inventory") || len(p.InventoryPolicies) != 2 {
			return errors.New("监控模式或凭证策略目标无效，请重新读取后保存")
		}
		for _, target := range []string{"sub2api", "cpa"} {
			policy, ok := p.InventoryPolicies[target]
			if !ok || replenish.ValidateUnifiedPolicy(target, policy) != nil {
				return errors.New("凭证策略快照无法确认，请核对后重新保存")
			}
		}
	}
	return nil
}
func (s *Server) poolMonitorFile() string {
	return filepath.Join(s.cfg.OutputRoot, "pool-monitor.json")
}
func (s *Server) readPoolMonitor() ([]byte, error) {
	if s.cfg.OutputRoot == "" {
		return nil, errMonitorInterlock
	}
	path := s.poolMonitorFile()
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errMonitorInterlock
	}
	file, err := os.Open(path)
	if err != nil {
		// Once observed, a vanished file is not a fresh installation.
		return nil, errMonitorInterlock
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil || !os.SameFile(info, current) || privatefile.Verify(file) != nil {
		return nil, errMonitorInterlock
	}
	// Schema 3 may also retain the byte-exact former authority (base64 in
	// JSON), including whitespace. Leave room for that bounded legacy copy.
	data, err := privatefile.ReadSized(file, current.Size(), 256<<10, nil)
	after, statErr := os.Lstat(path)
	if err != nil || statErr != nil || !os.SameFile(current, after) {
		return nil, errMonitorInterlock
	}
	return data, nil
}

// Only exact bytes already checked on load or written by this instance
// can be reused. Checking the revision alone misses same-version edits.
func (s *Server) confirmedPoolMonitorData() ([]byte, error) {
	if s.poolMonitorDigest == nil {
		return nil, errPoolMonitorChanged
	}
	data, err := s.readPoolMonitor()
	if err != nil || sha256.Sum256(data) != *s.poolMonitorDigest {
		return nil, errPoolMonitorChanged
	}
	return data, nil
}

func (s *Server) poolMonitorFileMatches() bool {
	_, err := s.confirmedPoolMonitorData()
	return err == nil
}
func (s *Server) poolMonitorAllows(target string) bool {
	gate := s.poolMonitorGate.Load()
	// A nil gate is only used by standalone integration fixtures. NewServer
	// installs a closed gate before loading either integration or its job policy.
	return gate == nil || !gate.Pipeline && gate.Enabled && gate.Mode != "inventory" && gate.Target == target
}
func (s *Server) initializePoolMonitor() {
	s.poolSnapshot.Store(nil)
	s.poolMonitorError, s.poolMonitorUncertain, s.poolMonitorDigest = "", false, nil
	s.poolMonitorSchemaKnown = false
	p := poolMonitorSettings{Version: 1, Target: "sub2api", ExcludedPlanTypes: []string{}, IntervalMinutes: 5, CooldownMinutes: 5}
	data, err := s.readPoolMonitor()
	if err == nil {
		// A readable but malformed authority still has an identity. Never
		// treat it as a fresh installation or recover from standalone policies.
		digest := sha256.Sum256(data)
		s.poolMonitorDigest = &digest
		err = json.Unmarshal(data, &p)
	}
	if s.cfg.OutputRoot == "" || errors.Is(err, os.ErrNotExist) {
		// Prefer the sole previously enabled integration. If both were enabled,
		// retain Sub2API as the deterministic migration target and stop CPA.
		mc := s.monitor.Configuration()
		p.Enabled, p.ExcludedPlanTypes = mc.Enabled, append([]string{}, mc.ExcludedPlanTypes...)
		p.IntervalMinutes, p.CooldownMinutes = int(monitorPublicMinutes(mc.Interval)), int(monitorPublicCooldownMinutes(mc.Cooldown))
		if s.cpa.MonitorEnabled && !mc.Enabled {
			p.Target, p.Enabled = "cpa", true
			p.ExcludedPlanTypes = append([]string{}, s.cpa.ExcludedPlanTypes...)
			p.IntervalMinutes, p.CooldownMinutes = s.cpa.IntervalMinutes, s.cpa.CooldownMinutes
		}
		// Legacy environment durations allowed seconds, zero cooldown and
		// arbitrarily long timers; the shared editor uses integer minutes.
		p.IntervalMinutes = max(1, min(1440, p.IntervalMinutes))
		p.CooldownMinutes = max(0, min(1440, p.CooldownMinutes))
		err = p.normalize()
		s.poolMonitorSchemaKnown = err == nil
		if err == nil && s.cfg.OutputRoot != "" {
			err = s.writePoolMonitor(context.Background(), p, true)
		}
	} else if err == nil {
		err = p.normalize()
		s.poolMonitorSchemaKnown = err == nil
		if err == nil && p.Version >= 2 {
			// Confirm a visible replacement after a previous process could not
			// confirm directory durability. Never activate it merely on read.
			err = privatefile.SyncDirectory(s.cfg.OutputRoot)
		}
	}
	if err != nil {
		if !s.poolMonitorSchemaKnown {
			version := 1
			if p.Version == 2 || p.Version == 3 {
				version = p.Version
			}
			p = poolMonitorSettings{Version: version, Mode: "accounts", Target: "sub2api", ExcludedPlanTypes: []string{}, IntervalMinutes: 5, CooldownMinutes: 5}
		}
		s.poolMonitorError = "号池监控配置无法确认，自动任务已暂停；请核对 pool-monitor.json 的完整性与权限，必要时恢复完整备份后重启"
		s.poolMonitorUncertain = errors.Is(err, privatefile.ErrDurabilityUncertain)
	}
	s.poolMonitor = p
	if s.poolMonitorSchemaKnown {
		s.inferLegacyMonitorMode()
	}
	s.publishPoolSnapshotLocked()
	_ = s.applyPoolMonitorLocked()
}
func (s *Server) writePoolMonitor(ctx context.Context, p poolMonitorSettings, create bool) error {
	if s.cfg.OutputRoot == "" {
		return errors.New("missing output root")
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	id, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		return errPoolMonitorChanged
	}
	unlock, err := accountlock.Acquire("https://pool-monitor-policy.invalid", id)
	if err != nil {
		return errPoolMonitorChanged
	}
	defer unlock()
	if create {
		if _, err := os.Lstat(s.poolMonitorFile()); !errors.Is(err, os.ErrNotExist) {
			return errPoolMonitorChanged
		}
	} else if !s.poolMonitorFileMatches() {
		return errPoolMonitorChanged
	}
	write := s.poolMonitorWrite
	if write == nil {
		write = privatefile.Write
	}
	err = write(ctx, s.poolMonitorFile(), data)
	if err != nil && !errors.Is(err, privatefile.ErrDurabilityUncertain) {
		return err
	}
	digest := sha256.Sum256(data)
	s.poolMonitorDigest = &digest
	if !s.poolMonitorFileMatches() {
		return privatefile.ErrDurabilityUncertain
	}
	return err
}

// The account directory still displays exclusions per service. Keep each
// service's rules in its own view, even while the other target is selected.
func (p poolMonitorSettings) repairSettings(target string) poolAutomationPolicy {
	if a, ok := p.AutomationPolicies[target]; p.Version == 3 && ok {
		return a
	}
	return poolAutomationPolicy{ExcludedPlanTypes: p.ExcludedPlanTypes, CooldownMinutes: p.CooldownMinutes}
}

// poolMonitorMu serializes policy commits and service connection commits.
// Admission closes before either engine changes, so no intermediate policy
// permits both destinations or a stale automatic upload.
func (s *Server) applyPoolMonitorLocked(wake ...bool) error {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	if s.monitor.Running() || s.monitorCheckActive || s.cpaMonitor.running {
		return errors.New("巡检正在进行，请等待结束后保存配置")
	}
	s.poolMonitorGate.Store(&poolMonitorGate{})
	p := s.poolMonitor
	confirmed := s.poolMonitorError == "" && !s.poolMonitorUncertain
	enabled := p.Version != 3 && p.Enabled && p.Mode != "inventory" && confirmed
	mc := s.monitor.Configuration()
	cfg := s.monitorConfig
	sub2Rules := p.repairSettings("sub2api")
	cfg.ExcludedPlanTypes = append([]string{}, sub2Rules.ExcludedPlanTypes...)
	mc.Enabled = enabled && p.Target == "sub2api" && cfg.BaseURL != "" && cfg.APIKey != "" && !s.monitorUncertain
	mc.ExcludedPlanTypes = append([]string{}, sub2Rules.ExcludedPlanTypes...)
	mc.Cooldown = time.Duration(sub2Rules.CooldownMinutes) * time.Minute
	if p.Version < 3 {
		mc.Interval = monitorDuration("SUB2API_MONITOR_INTERVAL_MS", time.Duration(p.IntervalMinutes)*time.Minute, time.Second)
	}
	mc.CooldownConfigured = true
	if err := s.monitor.ConfigureRuntime(sub2api.New(cfg), mc, s.monitorHooks(cfg)); err != nil {
		return err
	}
	s.monitorConfig = cfg
	cpaRules := p.repairSettings("cpa")
	s.cpa.MonitorEnabled = enabled && p.Target == "cpa"
	s.cpa.ExcludedPlanTypes = append([]string{}, cpaRules.ExcludedPlanTypes...)
	s.cpa.CooldownMinutes = cpaRules.CooldownMinutes
	// Only the v1/v2 schedulers consume the connection's legacy timer. V3
	// intervals can exceed the one-day limit of cpa-settings.json.
	if p.Version < 3 {
		s.cpa.IntervalMinutes = p.IntervalMinutes
	}
	s.monitorNextCheckAt, s.cpaMonitor.nextCheckAt = nil, nil
	gate := &poolMonitorGate{Target: p.Target, Enabled: enabled, Mode: p.Mode, Unified: p.Version >= 2, Pipeline: p.Version == 3}
	if p.Version == 3 {
		gate.Enabled = p.Enabled && confirmed
	}
	if p.Mode == "inventory" {
		gate.Target, gate.Enabled = p.InventoryTarget, confirmed
		if p.Version == 2 {
			policy := p.InventoryPolicies[p.InventoryTarget]
			gate.Enabled = confirmed && (policy.Enabled || policy.CleanupEnabled)
		}
	}
	// Legacy inventory and account policies can select different targets.
	// Apply the connection veto to the engine actually being published.
	if gate.Target == "sub2api" && s.monitorUncertain {
		gate.Enabled = false
	}
	s.poolMonitorGate.Store(gate)
	s.updateAutoRepairPolicy()
	s.updateCPAAutoRepairPolicyLocked()
	s.jobs.InvalidateQueuedAutoRepairs()
	if len(wake) == 0 || wake[0] {
		s.wakePoolMonitorSchedulers()
	}
	return nil
}

func (s *Server) wakePoolMonitorSchedulers() {
	if s.poolPipeline != nil {
		s.poolPipeline.Wake()
	}
	select {
	case s.monitorWake <- struct{}{}:
	default:
	}
	select {
	case s.cpaMonitor.wake <- struct{}{}:
	default:
	}
}
func (s *Server) publicPoolMonitorState() map[string]any {
	s.poolMonitorMu.Lock()
	defer s.poolMonitorMu.Unlock()
	return s.publicPoolMonitorStateLocked()
}
func (s *Server) publicPoolMonitorStateLocked() map[string]any {
	p := s.poolMonitor
	p.ExcludedPlanTypes = append([]string{}, p.ExcludedPlanTypes...)
	state := s.publicMonitorState()
	cpaState := s.publicCPAMonitorState()
	// The selected view reuses cpaState below. Capture its own revision
	// before publishing the independent monitor policy revision on that map.
	cpaRevision := cpaState["revision"]
	sub2Summary, cpaSummary := monitorTargetSummary(state), monitorTargetSummary(cpaState)
	viewTarget := p.Target
	if p.Version < 3 && p.Mode == "inventory" && (p.InventoryTarget == "cpa" || p.InventoryTarget == "sub2api") {
		viewTarget = p.InventoryTarget
	}
	if viewTarget == "cpa" {
		state = cpaState
	}
	state["target"], state["revision"], state["enabled"] = p.Target, p.Revision, p.Enabled
	state["excludedPlanTypes"], state["intervalMinutes"], state["cooldownMinutes"] = p.ExcludedPlanTypes, p.IntervalMinutes, p.CooldownMinutes
	state["cpaRevision"] = cpaRevision
	state["version"], state["mode"] = p.Version, p.Mode
	state["inventoryTarget"], state["inventoryTargetRevision"] = p.InventoryTarget, p.InventoryTargetRevision
	state["targets"] = map[string]any{"sub2api": sub2Summary, "cpa": cpaSummary}
	safety, view := s.monitorViewLocked(context.Background())
	state["safety"] = safety
	if safety.Reason != "" {
		state["nextCheckAt"] = nil
	}
	if _, ok := state["configurationError"]; !ok {
		state["configurationError"] = ""
	}
	if s.poolMonitorError != "" {
		state["configurationError"] = s.poolMonitorError
		state["nextCheckAt"] = nil
	}
	if s.poolMonitorChecking {
		state["running"] = true
	}
	state["uncertain"] = s.poolMonitorUncertain || state["uncertain"] == true
	s.addPipelineEditorStateLocked(state, sub2Summary, cpaSummary, view)
	if s.poolPipeline != nil {
		state["pipeline"] = s.poolPipeline.Status()
	}
	return state
}

func (s *Server) poolMonitorAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/pool-monitor":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, s.publicPoolMonitorState())
		case http.MethodPost:
			s.savePoolMonitor(w, r)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "/api/pool-monitor/check":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.checkPoolMonitor(w, r)
	case "/api/pool-monitor/resolve":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.resolvePoolPipeline(w, r)
	case "/api/pool-monitor/runs/clear":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.clearPoolHistory(w, r)
	case "/api/pool-monitor/runs":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.poolPipelineHistory(w, r)
	default:
		writeError(w, http.StatusNotFound, "unknown pool monitor route")
	}
}
