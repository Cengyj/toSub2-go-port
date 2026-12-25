package console

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"

	"tosub2-go-port/internal/accountplan"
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
	if p.CooldownMinutes < 0 || p.CooldownMinutes > 1440 || len(p.ExcludedPlanTypes) > 32 {
		return errors.New("重登冷却须为 0 到 1440 分钟，排除套餐最多 32 个")
	}
	values := make([]string, 0, len(p.ExcludedPlanTypes))
	for _, value := range p.ExcludedPlanTypes {
		plan := accountplan.Normalize(value)
		if plan == "unknown" && !strings.EqualFold(strings.TrimSpace(value), "unknown") {
			return errors.New("排除套餐包含无法识别的选项")
		}
		if !slices.Contains(values, plan) {
			values = append(values, plan)
		}
	}
	p.ExcludedPlanTypes = values
	return nil
}

func decodePoolAutomationPolicy(data []byte) (poolAutomationPolicy, error) {
	var policy poolAutomationPolicy
	var fields map[string]json.RawMessage
	if authmaterial.DecodeMetadata(data, &policy) != nil || json.Unmarshal(data, &fields) != nil ||
		!completeSettingsFields(fields, reflect.TypeFor[poolAutomationPolicy]()) {
		return poolAutomationPolicy{}, errors.New("自动重登策略不完整")
	}
	return policy, policy.normalize()
}

func (p *poolMonitorSettings) normalize() error {
	if p.Version != 3 || p.Revision < 0 || p.Revision > 1<<53-1 || p.Target != "cpa" && p.Target != "sub2api" ||
		p.InventoryTarget != p.Target || p.InventoryTargetRevision < 0 || p.InventoryTargetRevision > p.Revision ||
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
		if !ok || i.Revision > p.Revision || replenish.ValidateUnifiedPolicy(target, i) != nil || !completePipelinePolicy(target, i) {
			return errors.New("目标补充策略无效")
		}
	}
	a, i := p.AutomationPolicies[p.Target], p.InventoryPolicies[p.Target]
	// Each save increments the document and exactly one target. Only the
	// initial, disabled document may select a policy that was never saved.
	if p.InventoryPolicies["cpa"].Revision+p.InventoryPolicies["sub2api"].Revision != p.Revision ||
		p.Revision == 0 && (p.Enabled || p.Target != "sub2api") || p.Revision > 0 && i.Revision == 0 {
		return errors.New("统一号池配置与目标策略的版本不一致")
	}
	if p.IntervalMinutes != i.IntervalMinutes || p.CooldownMinutes != a.CooldownMinutes || !slices.Equal(p.ExcludedPlanTypes, a.ExcludedPlanTypes) {
		return errors.New("统一号池策略投影不一致")
	}
	return nil
}

func completePipelinePolicy(target string, p replenish.Policy) bool {
	return p.SourceScope != "" && p.AdvanceVersion != 0 && (target != "cpa" || p.CPACleanupMode != "") &&
		(p.SourcePreference == replenish.AccountsFirst || p.SourcePreference == replenish.CredentialsFirst)
}

func (p *poolMonitorSettings) projectSelectedPolicy() {
	p.InventoryTarget = p.Target
	p.IntervalMinutes = p.InventoryPolicies[p.Target].IntervalMinutes
	p.CooldownMinutes = p.AutomationPolicies[p.Target].CooldownMinutes
	p.ExcludedPlanTypes = append([]string{}, p.AutomationPolicies[p.Target].ExcludedPlanTypes...)
}

// An external change blocks saving but the editor can still display its
// last complete, detached snapshot without claiming it is authoritative.
func (s *Server) pipelineEditorSettingsLocked(view replenish.AutomaticSnapshot) (poolMonitorSettings, error) {
	if !s.poolMonitorSchemaKnown {
		return poolMonitorSettings{}, errPoolMonitorChanged
	}
	p := s.poolMonitor.clone()
	if view.Unified && view.Selection != nil {
		p.InventoryPolicies = view.Policies
	}
	return p, p.normalize()
}

func (s *Server) addPipelineEditorStateLocked(state, sub2Summary, cpaSummary map[string]any, view replenish.AutomaticSnapshot) {
	state["editorVersion"] = 3
	p, err := s.pipelineEditorSettingsLocked(view)
	if err != nil {
		state["editorError"] = "完整策略无法读取，原配置保留；请核对配置后重试"
		return
	}
	state["target"], state["enabled"] = p.Target, p.Enabled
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
			state["configured"] = configured
			if target == "sub2api" && configured && state["uncertain"] != true && s.poolMonitorError == "" {
				state["configurationError"] = ""
			}
		}
	}
	state["automationPolicies"], state["inventoryPolicies"] = p.AutomationPolicies, p.InventoryPolicies
	state["repairCapabilities"] = map[string]any{
		"cpa":     map[string]any{"supported": true, "code": poolRepairCapabilityCPA, "reason": "仅处理身份可核实、具备完整登录资料的账号"},
		"sub2api": map[string]any{"supported": true, "code": poolRepairCapabilitySub2, "reason": poolRepairSub2Reason},
	}
}
