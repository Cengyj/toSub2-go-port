package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/jobs"
)

type cpaMonitorSummary struct {
	Checked      int `json:"checked"`
	Started      int `json:"started"`
	ExcludedPlan int `json:"excludedPlan"`
	Busy         int `json:"busy"`
	Cooldown     int `json:"cooldown"`
	Ineligible   int `json:"ineligible"`
	Missing      int `json:"missing"`
	Failed       int `json:"failed"`
}

// Protected by cpaMu. The pool pipeline owns all scheduled and manual checks.
type cpaMonitorRuntime struct {
	closed, uncertain bool
}

var (
	errCPAMonitorDisabled = errors.New("CPA 连接不可用或自动巡检已停止")
	errCPAMonitorChanged  = errors.New("CPA 配置已变化，本次巡检已停止，请查看最新状态")
)

// A credential or scheduling change invalidates queued automatic work. Only
// the digest enters job metadata; the frozen management key remains private.
func cpaAutoRepairBackend(cfg cpa.Config) string {
	data, _ := json.Marshal([]any{cfg.BaseURL, cfg.APIKey, cfg.Priority, cfg.EffectiveWeight()})
	digest := sha256.Sum256(data)
	return "cpa:" + hex.EncodeToString(digest[:])
}

func (s *Server) cpaConfiguredLocked() bool {
	return s.cpa.BaseURL != "" && s.cpa.key != "" && s.cpa.loadError == "" && !s.cpaMonitor.uncertain
}

func (s *Server) cpaConfigLocked() cpa.Config {
	return cpa.Config{BaseURL: s.cpa.BaseURL, APIKey: s.cpa.key, UploadOptions: s.cpa.uploadOptions()}
}

func (s *Server) updateCPAAutoRepairPolicyLocked() {
	if s.jobs == nil {
		return
	}
	var policy jobs.AutoRepairPolicy
	snapshot, gate := s.poolSnapshot.Load(), s.poolMonitorGate.Load()
	if snapshot != nil && snapshot.confirmed && gate != nil && gate.Enabled && gate.Target == "cpa" && !s.cpaMonitor.closed && s.cpaConfiguredLocked() {
		automation := snapshot.settings.AutomationPolicies["cpa"]
		policy.Enabled = automation.AutoReloginEnabled
		policy.ExcludedPlanTypes = automation.ExcludedPlanTypes
		policy.Backend = cpaAutoRepairBackend(s.cpaConfigLocked())
	}
	s.jobs.SetCPAAutoRepairPolicy(policy)
}

func (s *Server) publicCPAMonitorState() map[string]any {
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	persistence, configurationError := "memory_only", s.cpa.loadError
	if s.cpa.persistent {
		persistence = "plaintext"
	}
	if s.cpaMonitor.uncertain {
		configurationError = "CPA 配置持久化未确认，自动修复已暂停；请核对后重新保存"
	}
	return map[string]any{
		"revision": s.cpa.Revision, "configured": s.cpaConfiguredLocked(), "running": false,
		"credentialPersistence": persistence, "configurationError": configurationError, "uncertain": s.cpaMonitor.uncertain,
	}
}

func (s *Server) findCPAMonitorJob(ctx context.Context, remote cpa.RemoteAuthFile) (*jobs.Job, bool) {
	if remote.Email != "" {
		return s.jobs.FindByEmail(remote.Email)
	}
	// CPA may omit email. Match the exact filename derived from
	// a committed local grant, never the display label or a partial substring.
	for _, job := range consoleJobs(s.jobs.List()) {
		if ctx.Err() != nil {
			break
		}
		prepared, err := s.prepareCPAAccount(ctx, job)
		if err != nil {
			continue
		}
		if prepared.file.Filename == remote.Filename || remote.MatchesIdentity(job.Email, prepared.file.AccountID, "") {
			return job, true
		}
	}
	return nil, false
}
