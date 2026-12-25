package console

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

// The v3 document is the sole authority for both targets. The selected
// values are checked against their target policies before publication.
type poolMonitorSettings struct {
	Version                 int                             `json:"version"`
	Revision                int64                           `json:"revision"`
	Target                  string                          `json:"target"`
	Enabled                 bool                            `json:"enabled"`
	ExcludedPlanTypes       []string                        `json:"excludedPlanTypes"`
	IntervalMinutes         int                             `json:"intervalMinutes"`
	CooldownMinutes         int                             `json:"cooldownMinutes"`
	InventoryTarget         string                          `json:"inventoryTarget"`
	InventoryTargetRevision int64                           `json:"inventoryTargetRevision"`
	InventoryPolicies       map[string]replenish.Policy     `json:"inventoryPolicies"`
	AutomationPolicies      map[string]poolAutomationPolicy `json:"automationPolicies"`
}

var (
	errPoolMonitorInactive = errors.New("所选服务尚未启用或连接不可用，请先保存巡检配置")
	errPoolMonitorBusy     = errors.New("巡检正在进行，请稍后查看结果")
	errPoolMonitorChanged  = errors.New("号池监控文件已变化、无法核实或正在写入，本次未覆盖原文件")
)

type poolMonitorGate struct {
	Target  string
	Enabled bool
}

func newPoolMonitorSettings() poolMonitorSettings {
	p := poolMonitorSettings{
		Version: 3, Target: "sub2api",
		InventoryPolicies:  make(map[string]replenish.Policy, 2),
		AutomationPolicies: make(map[string]poolAutomationPolicy, 2),
	}
	for _, target := range []string{"sub2api", "cpa"} {
		p.InventoryPolicies[target] = replenish.DefaultPolicyForTarget(target)
		p.AutomationPolicies[target] = poolAutomationPolicy{ReloginFirst: true, ExcludedPlanTypes: []string{}, CooldownMinutes: 5}
	}
	p.projectSelectedPolicy()
	return p
}

// Only a missing file may use defaults. Reject partial or mixed schemas
// before interpreting any switch, including fields of the inactive target.
func (p *poolMonitorSettings) UnmarshalJSON(data []byte) error {
	var raw struct {
		Version                 int                        `json:"version"`
		Revision                int64                      `json:"revision"`
		Target                  string                     `json:"target"`
		Enabled                 bool                       `json:"enabled"`
		ExcludedPlanTypes       []string                   `json:"excludedPlanTypes"`
		IntervalMinutes         int                        `json:"intervalMinutes"`
		CooldownMinutes         int                        `json:"cooldownMinutes"`
		InventoryTarget         string                     `json:"inventoryTarget"`
		InventoryTargetRevision int64                      `json:"inventoryTargetRevision"`
		InventoryPolicies       map[string]json.RawMessage `json:"inventoryPolicies"`
		AutomationPolicies      map[string]json.RawMessage `json:"automationPolicies"`
	}
	var fields map[string]json.RawMessage
	if err := authmaterial.DecodeMetadata(data, &raw); err != nil {
		return err
	}
	if raw.Version != 3 || json.Unmarshal(data, &fields) != nil || !completeSettingsFields(fields, reflect.TypeFor[poolMonitorSettings]()) ||
		len(raw.AutomationPolicies) != 2 || len(raw.InventoryPolicies) != 2 {
		return errors.New("需要完整的 v3 号池监控配置")
	}
	parsed := poolMonitorSettings{Version: raw.Version, Revision: raw.Revision, Target: raw.Target, Enabled: raw.Enabled,
		ExcludedPlanTypes: raw.ExcludedPlanTypes, IntervalMinutes: raw.IntervalMinutes, CooldownMinutes: raw.CooldownMinutes,
		InventoryTarget: raw.InventoryTarget, InventoryTargetRevision: raw.InventoryTargetRevision,
		InventoryPolicies: make(map[string]replenish.Policy, 2), AutomationPolicies: make(map[string]poolAutomationPolicy, 2)}
	for _, target := range []string{"sub2api", "cpa"} {
		inventory, err := replenish.DecodePolicy(raw.InventoryPolicies[target])
		if err != nil {
			return err
		}
		automation, err := decodePoolAutomationPolicy(raw.AutomationPolicies[target])
		if err != nil {
			return err
		}
		parsed.InventoryPolicies[target], parsed.AutomationPolicies[target] = inventory, automation
	}
	*p = parsed
	return nil
}

func (p poolMonitorSettings) clone() poolMonitorSettings {
	p.ExcludedPlanTypes = append([]string{}, p.ExcludedPlanTypes...)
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
func (s *Server) initializePoolMonitor() {
	s.poolSnapshot.Store(nil)
	s.poolMonitorError, s.poolMonitorUncertain, s.poolMonitorDigest = "", false, nil
	s.poolMonitorSchemaKnown = false
	p := newPoolMonitorSettings()
	data, err := s.readPoolMonitor()
	if s.cfg.OutputRoot == "" || errors.Is(err, os.ErrNotExist) {
		err = p.normalize()
		s.poolMonitorSchemaKnown = err == nil
		if err == nil && s.cfg.OutputRoot != "" {
			err = s.writePoolMonitor(context.Background(), p, true)
		}
	} else if err == nil {
		digest := sha256.Sum256(data)
		s.poolMonitorDigest = &digest
		if err = json.Unmarshal(data, &p); err == nil {
			err = p.normalize()
		}
		s.poolMonitorSchemaKnown = err == nil
		if err == nil {
			// A replacement by another process may still lack a directory sync.
			err = privatefile.SyncDirectory(s.cfg.OutputRoot)
		}
	}
	if err != nil {
		if !s.poolMonitorSchemaKnown {
			p = newPoolMonitorSettings()
		}
		s.poolMonitorError = "号池监控配置无法确认，自动任务已暂停。请核对 pool-monitor.json 的 v3 格式、完整性和权限"
		s.poolMonitorUncertain = errors.Is(err, privatefile.ErrDurabilityUncertain)
	}
	s.poolMonitor = p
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

// poolMonitorMu serializes policy and connection commits. Close admission
// until both services have the same policy generation.
func (s *Server) applyPoolMonitorLocked(wake ...bool) error {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	s.poolMonitorGate.Store(&poolMonitorGate{})
	p := s.poolMonitor
	cfg := s.monitorConfig
	rules := p.AutomationPolicies["sub2api"]
	cfg.ExcludedPlanTypes = append([]string{}, rules.ExcludedPlanTypes...)
	mc := s.monitor.Configuration()
	mc.Enabled = false
	mc.ExcludedPlanTypes = append([]string{}, rules.ExcludedPlanTypes...)
	mc.Cooldown = time.Duration(rules.CooldownMinutes) * time.Minute
	mc.CooldownConfigured = true
	if err := s.monitor.ConfigureRuntime(sub2api.New(cfg), mc, s.monitorHooks(cfg)); err != nil {
		return err
	}
	s.monitorConfig = cfg
	enabled := s.poolMonitorSchemaKnown && p.Enabled && s.poolMonitorError == "" && !s.poolMonitorUncertain &&
		(p.Target != "sub2api" || !s.monitorUncertain)
	s.poolMonitorGate.Store(&poolMonitorGate{Target: p.Target, Enabled: enabled})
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
	if p.Target == "cpa" {
		state = cpaState
	}
	state["target"], state["revision"], state["enabled"] = p.Target, p.Revision, p.Enabled
	state["excludedPlanTypes"], state["intervalMinutes"], state["cooldownMinutes"] = p.ExcludedPlanTypes, p.IntervalMinutes, p.CooldownMinutes
	state["cpaRevision"] = cpaRevision
	state["version"] = p.Version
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
	state["uncertain"] = s.poolMonitorUncertain || state["uncertain"] == true
	s.addPipelineEditorStateLocked(state, sub2Summary, cpaSummary, view)
	if s.poolPipeline != nil {
		status := s.poolPipeline.Status()
		state["pipeline"], state["running"] = status, status.Active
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
