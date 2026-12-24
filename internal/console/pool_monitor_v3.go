package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/replenish"
)

// A target has one inspection policy. Login is an optional action on real
// accounts, not an alternative monitor or a property inferred from an email.
type poolAutomationPolicy struct {
	AutoReloginEnabled bool     `json:"autoReloginEnabled"`
	ReloginFirst       bool     `json:"reloginFirst"`
	ExcludedPlanTypes  []string `json:"excludedPlanTypes"`
	CooldownMinutes    int      `json:"cooldownMinutes"`
}

func (p poolAutomationPolicy) clone() poolAutomationPolicy {
	p.ExcludedPlanTypes = append([]string{}, p.ExcludedPlanTypes...)
	return p
}

func (p *poolAutomationPolicy) normalize() error {
	o := cpaMonitorOptions{ExcludedPlanTypes: p.ExcludedPlanTypes, IntervalMinutes: 1, CooldownMinutes: p.CooldownMinutes}
	if err := o.normalize(); err != nil {
		return err
	}
	p.ExcludedPlanTypes = o.ExcludedPlanTypes
	return nil
}

func decodePoolAutomationPolicy(data []byte) (poolAutomationPolicy, error) {
	var raw struct {
		AutoReloginEnabled *bool     `json:"autoReloginEnabled"`
		ReloginFirst       *bool     `json:"reloginFirst"`
		ExcludedPlanTypes  *[]string `json:"excludedPlanTypes"`
		CooldownMinutes    *int      `json:"cooldownMinutes"`
	}
	if err := authmaterial.DecodeMetadata(data, &raw); err != nil {
		return poolAutomationPolicy{}, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&raw); err != nil {
		return poolAutomationPolicy{}, err
	}
	if raw.AutoReloginEnabled == nil || raw.ReloginFirst == nil || raw.ExcludedPlanTypes == nil || raw.CooldownMinutes == nil {
		return poolAutomationPolicy{}, errors.New("自动重登策略不完整")
	}
	p := poolAutomationPolicy{*raw.AutoReloginEnabled, *raw.ReloginFirst, *raw.ExcludedPlanTypes, *raw.CooldownMinutes}
	return p, p.normalize()
}

func (p *poolMonitorSettings) normalizePipeline() error {
	if p.Revision < 0 || p.Revision >= 1<<53-1 || p.Target != "cpa" && p.Target != "sub2api" ||
		p.Mode != "" || p.InventoryTarget != p.Target || p.InventoryTargetRevision < 0 || p.InventoryTargetRevision >= 1<<53-1 ||
		len(p.InventoryPolicies) != 2 || len(p.AutomationPolicies) != 2 {
		return errors.New("统一号池配置不完整，请重新读取后保存")
	}
	for _, target := range []string{"cpa", "sub2api"} {
		a, ok := p.AutomationPolicies[target]
		if !ok || a.normalize() != nil {
			return errors.New("目标重登策略无效")
		}
		p.AutomationPolicies[target] = a
		i, ok := p.InventoryPolicies[target]
		if !ok || replenish.ValidateUnifiedPolicy(target, i) != nil || !completePipelinePolicy(target, i) {
			return errors.New("目标补充策略无效")
		}
	}
	// These historical fields remain an exact selected-target projection, not
	// a second scheduling authority. Older binaries reject schema 3.
	a, i := p.AutomationPolicies[p.Target], p.InventoryPolicies[p.Target]
	if p.IntervalMinutes != i.IntervalMinutes || p.CooldownMinutes != a.CooldownMinutes || !slices.Equal(p.ExcludedPlanTypes, a.ExcludedPlanTypes) {
		return errors.New("统一号池策略投影不一致")
	}
	if len(p.LegacyConfiguration) > 64<<10 || len(p.LegacyConfiguration) != 0 && !json.Valid(p.LegacyConfiguration) {
		return errors.New("历史配置归档无效")
	}
	return nil
}

// The legacy inventory writer fills omitted choices from the previous policy.
// A v3 edit must state these choices explicitly, including inactive options.
func completePipelinePolicy(target string, p replenish.Policy) bool {
	return p.SourceScope != "" && p.AdvanceVersion != 0 && (target != "cpa" || p.CPACleanupMode != "") &&
		(p.SourcePreference == replenish.AccountsFirst || p.SourcePreference == replenish.CredentialsFirst)
}

// The same projection is used for a first migration and later target edits.
func (p *poolMonitorSettings) projectSelectedPolicy() {
	p.InventoryTarget = p.Target
	p.IntervalMinutes = p.InventoryPolicies[p.Target].IntervalMinutes
	p.CooldownMinutes = p.AutomationPolicies[p.Target].CooldownMinutes
	p.ExcludedPlanTypes = append([]string{}, p.AutomationPolicies[p.Target].ExcludedPlanTypes...)
}

// Reading an old installation does not migrate it or activate paused
// behavior. All dormant values remain in the legacy document; the first
// explicit v3 save archives that exact document alongside the new policy.
func (s *Server) projectPoolPipelineLocked(p *poolMonitorSettings) error {
	if p.Version == 3 {
		return p.normalizePipeline()
	}
	if s.poolMonitor.Version == 1 {
		p.inferLegacyMode(func(target string) bool {
			policy := p.InventoryPolicies[target]
			return policy.Enabled || policy.CleanupEnabled
		})
	}
	p.AutomationPolicies = make(map[string]poolAutomationPolicy, 2)
	for _, target := range []string{"cpa", "sub2api"} {
		a := poolAutomationPolicy{ReloginFirst: true, ExcludedPlanTypes: append([]string{}, p.ExcludedPlanTypes...), CooldownMinutes: p.CooldownMinutes}
		a.AutoReloginEnabled = p.Mode == "accounts" && p.Enabled && target == "cpa"
		p.AutomationPolicies[target] = a
		i := p.InventoryPolicies[target]
		i.SourcePreference = replenish.NormalizeSourcePreference(i.SourcePreference)
		if p.Mode != "inventory" {
			i.Enabled, i.CleanupEnabled = false, false
			// Retain the effective account inspection interval until the user
			// explicitly selects a different one in the unified editor.
			i.IntervalMinutes = p.IntervalMinutes
		}
		p.InventoryPolicies[target] = i
	}
	if p.Mode == "inventory" {
		p.Target = p.InventoryTarget
		i := p.InventoryPolicies[p.Target]
		p.Enabled = i.Enabled || i.CleanupEnabled
	}
	p.Version, p.Mode = 3, ""
	p.projectSelectedPolicy()
	return p.normalizePipeline()
}

// Use the detached policies from the same observation as the safety summary.
// Only v3 has a complete editor snapshot to display on external drift. The
// safety summary blocks saving it. A page never needs the archived bytes.
func (s *Server) pipelineEditorSettingsLocked(view replenish.AutomaticSnapshot) (poolMonitorSettings, error) {
	if !s.poolMonitorSchemaKnown {
		return poolMonitorSettings{}, errPoolMonitorChanged
	}
	p := s.poolMonitor
	p.LegacyConfiguration = nil
	confirmed := view.Unified && view.Selection != nil
	if confirmed {
		p.InventoryPolicies = nil
	}
	p = p.clone()
	switch {
	case p.Version == 1:
		if err := p.attachLegacyInventory(view); err != nil {
			return poolMonitorSettings{}, err
		}
	case confirmed:
		p.InventoryPolicies = view.Policies
	case p.Version != 3:
		return poolMonitorSettings{}, replenish.ErrPolicyUnreadable
	}
	err := s.projectPoolPipelineLocked(&p)
	return p, err
}

func (s *Server) addPipelineEditorStateLocked(state, sub2Summary, cpaSummary map[string]any, view replenish.AutomaticSnapshot) {
	state["editorVersion"] = 3
	p, err := s.pipelineEditorSettingsLocked(view)
	if err != nil {
		state["editorError"] = "完整策略无法读取，原配置保留；请核对配置后重试"
		return
	}
	state["target"], state["enabled"] = p.Target, p.Enabled
	// Display the connection the controller would actually use, including a
	// protected Sub2API configuration independent of the legacy monitor.
	// A runtime-only CPA connection never grants an inventory revision.
	for target, policy := range p.InventoryPolicies {
		configured, revision, repairOnly := s.poolPipelineConnection(target, policy)
		if repairOnly {
			revision = ""
		}
		policy.ConfigRevision = revision
		p.InventoryPolicies[target] = policy
		summary := sub2Summary
		if target == "cpa" {
			summary = cpaSummary
		}
		summary["configured"] = configured
		if target == p.Target {
			// The top-level flag belongs to the applied runtime. Legacy
			// account checks use their own key, even if a different protected
			// upload configuration is present or incomplete.
			if target == "sub2api" && s.poolMonitor.Version < 3 && s.poolMonitor.Mode == "accounts" {
				_, configured = s.legacyPoolMonitorAvailability(target)
			}
			state["configured"] = configured
			// A valid v3 connection can come from independent protected
			// settings. Only suppress a superseded legacy key warning.
			if s.poolMonitor.Version == 3 && target == "sub2api" && configured && state["uncertain"] != true && s.poolMonitorError == "" {
				state["configurationError"] = ""
			}
		}
	}
	state["automationPolicies"], state["inventoryPolicies"] = p.AutomationPolicies, p.InventoryPolicies
	state["migrationRequired"] = s.poolMonitor.Version != 3
	state["repairCapabilities"] = map[string]any{
		"cpa":     map[string]any{"supported": true, "code": poolRepairCapabilityCPA, "reason": "仅处理身份可核实、具备完整登录资料的账号"},
		"sub2api": map[string]any{"supported": true, "code": poolRepairCapabilitySub2, "reason": poolRepairSub2Reason},
	}
}
