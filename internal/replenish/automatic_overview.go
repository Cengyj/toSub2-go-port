package replenish

// AutomaticSwitches is the public, local-only part of a target's policy.
// In particular no account, connection, observation or delivery material
// needs to be opened to detect incompatible automatic settings.
type AutomaticSwitches struct {
	Readable        bool  `json:"readable"`
	Saved           bool  `json:"saved"`
	Revision        int64 `json:"revision"`
	Enabled         bool  `json:"enabled"`
	CleanupEnabled  bool  `json:"cleanupEnabled"`
	RefreshEnabled  bool  `json:"refreshEnabled"`
	IntervalMinutes int   `json:"intervalMinutes"`
	Busy            bool  `json:"busy"` // Includes manual work on this instance.
}

type AutomaticOverview struct {
	Selection      *AutomaticTarget             `json:"selection"`
	Targets        map[string]AutomaticSwitches `json:"targets"`
	SelectionError error                        `json:"-"`
}

// AutomaticSnapshot pairs the public switches with detached editor values.
// The policies never enter the safety summary or authorize an execution.
type AutomaticSnapshot struct {
	AutomaticOverview
	Policies map[string]Policy `json:"-"`
	Unified  bool              `json:"-"`
}

func (s *Service) AutomaticOverview() AutomaticOverview {
	return s.AutomaticSnapshot().AutomaticOverview
}

// A nil selection means unreadable. An empty standalone selection considers
// both policies. A unified selection always names one target.
func (s *Service) AutomaticSnapshot() (out AutomaticSnapshot) {
	out.Targets = make(map[string]AutomaticSwitches, 2)
	defer func() {
		s.mu.Lock()
		for target, settings := range out.Targets {
			settings.Busy = s.active[target] != ""
			out.Targets[target] = settings
		}
		s.mu.Unlock()
	}()
	if provider := s.deps.UnifiedOverview; provider != nil {
		selected, policies, handled, err := provider()
		out.Unified = true
		if err == nil && (!handled || !selected.validUnified()) {
			err = ErrAutomaticTargetUnreadable
		}
		if err == nil && len(policies) != len(historyTargets) {
			err = ErrPolicyUnreadable
		}
		for _, target := range historyTargets {
			out.Targets[target] = AutomaticSwitches{}
			if err == nil {
				err = ValidateUnifiedPolicy(target, policies[target])
			}
		}
		if err != nil {
			out.SelectionError = err
			return out
		}
		out.Selection = &selected
		out.Policies = make(map[string]Policy, 2)
		for _, target := range historyTargets {
			out.Policies[target] = policies[target]
			out.Targets[target] = automaticSwitches(policies[target], true, true)
		}
		return out
	}
	selected, err := s.AutomaticTarget()
	if err == nil {
		out.Selection = &selected
	} else {
		out.SelectionError = err
	}
	out.Policies = make(map[string]Policy, 2)
	for _, target := range historyTargets {
		p, schema, err := s.readPolicy(target)
		out.Targets[target] = automaticSwitches(p, schema > 0, err == nil)
		if err == nil {
			out.Policies[target] = p
		}
	}
	return out
}

func automaticSwitches(p Policy, saved, readable bool) AutomaticSwitches {
	return AutomaticSwitches{
		Readable: readable, Saved: saved, Revision: p.Revision, Enabled: p.Enabled,
		CleanupEnabled: p.CleanupEnabled, RefreshEnabled: p.RefreshEnabled,
		IntervalMinutes: p.IntervalMinutes,
	}
}

// AutomaticIntent checks only the switches that can independently schedule
// work. A damaged, unselected policy does not invalidate the selected one.
func (o AutomaticOverview) AutomaticIntent() (enabled, known bool) {
	if o.Selection == nil {
		return false, false
	}
	for _, target := range historyTargets {
		if !o.Selection.allows(target) {
			continue
		}
		settings := o.Targets[target]
		if !settings.Readable {
			return false, false
		}
		enabled = enabled || settings.Enabled || settings.CleanupEnabled
	}
	return enabled, true
}
