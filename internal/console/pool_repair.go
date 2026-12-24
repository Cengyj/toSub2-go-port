package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
)

const (
	poolRepairCapabilityCPA      = "supported"
	poolRepairCapabilitySub2     = "account_evidence_required"
	poolRepairCapabilityDisabled = "disabled"
	poolRepairSub2Reason         = "核实 401 和 OAuth 身份后仅更新原账号。清错后会开启调度，即使此前手动关闭。资料不足的账号跳过。"
)

// A definite rejection is different from an unconfirmed admission receipt.
// The pipeline can close this intent without replaying a possible login.
var errPoolRepairNotAdmitted = errors.New("本次自动修复确认尚未受理")

// Candidates are durable parent intents, not authorization or frozen private
// upload inputs. In particular an email filename must never enter the parent
// journal or its public status. Sub2API stores a numeric resource ID for direct
// revalidation; CPA filenames remain digests. Dispatch verifies the identities
// from a fresh listing and the current committed authorization.
type poolRepairCandidate struct {
	JobID             string `json:"jobId"`
	CandidateRevision string `json:"candidateRevision"`
	RemoteID          string `json:"remoteId"`
	Identity          string `json:"identity"`
}

type poolRepairPlan struct {
	Capability    string                `json:"capability"`
	Candidates    []poolRepairCandidate `json:"candidates"`
	Summary       cpaMonitorSummary     `json:"repairSummary"`
	Skipped401IDs []int64               `json:"-"`
	absence       *inventoryremote.Sub2AbsenceGuard
}

func poolRepairDigest(values ...any) string {
	data, _ := json.Marshal(values)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func poolRepairSameConfiguration(expected, current poolPipelineConfiguration) bool {
	return expected.Version == 3 && current.Version == expected.Version &&
		expected.Enabled && current.Enabled && expected.AutoReloginEnabled == current.AutoReloginEnabled && expected.RepairOnly == current.RepairOnly &&
		expected.Revision == current.Revision && expected.Target == current.Target &&
		expected.ConfigRevision != "" && expected.ConfigRevision == current.ConfigRevision &&
		expected.ReloginCooldownMinutes == current.ReloginCooldownMinutes &&
		slices.Equal(expected.ExcludedPlanTypes, current.ExcludedPlanTypes)
}

// Confirm the authority before reading any connection key. Keep all config
// locks out of QueueAutomaticChild: its guard independently acquires the
// shared policy lease and checks the already-persisted parent child intent.
func (s *Server) poolRepairCPAConfiguration(ctx context.Context, expected poolPipelineConfiguration) (cpa.Config, error) {
	if ctx.Err() != nil || expected.Target != "cpa" {
		return cpa.Config{}, errPoolRepairNotAdmitted
	}
	current, err := s.pipelineConfiguration(ctx)
	if err != nil || !poolRepairSameConfiguration(expected, current) {
		return cpa.Config{}, errors.Join(errPoolRepairNotAdmitted, errPoolMonitorChanged)
	}
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	if !s.cpaConfiguredLocked() || s.cpaMonitor.closed || !s.cpaConnectionConfirmedLocked(ctx) {
		return cpa.Config{}, errors.Join(errPoolRepairNotAdmitted, errCPAMonitorDisabled)
	}
	cfg := s.cpaConfigLocked()
	// Protected and runtime-only repair configurations have distinct epochs.
	// Capture the matching private key and revision in one critical section.
	if s.poolRepairConnectionRevisionLocked() != expected.ConfigRevision {
		return cpa.Config{}, errors.Join(errPoolRepairNotAdmitted, errCPAMonitorChanged)
	}
	return cfg, nil
}

// planPoolRepairs only discovers. The parent first durably records each
// descriptor, then calls dispatchPoolRepair with its immutable child ref.
// Pure credential inventory never creates a login Job in this path.
func (s *Server) planPoolRepairs(ctx context.Context, configuration poolPipelineConfiguration) (poolRepairPlan, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	plan := poolRepairPlan{Capability: poolRepairCapabilityDisabled, Candidates: []poolRepairCandidate{}}
	if !configuration.Enabled || !configuration.AutoReloginEnabled {
		return plan, nil
	}
	if configuration.Target == "sub2api" {
		return s.planPoolSub2Repairs(ctx, configuration)
	}
	if s.jobs == nil {
		return plan, errPoolRepairNotAdmitted
	}
	cfg, err := s.poolRepairCPAConfiguration(ctx, configuration)
	if err != nil {
		return plan, err
	}
	plan.Capability = poolRepairCapabilityCPA
	files, err := cpa.New(cfg).ListAuthFiles(ctx)
	if err != nil {
		return plan, err
	}
	return s.poolRepairPlanForFiles(ctx, configuration, cfg, files)
}

// Runtime-only CPA repair retains the old read/repair capability without
// granting inventory a recoverable writer connection. This fresh observation
// also runs with the independent login switch off, and never queues a child.
func (s *Server) observePoolRepairOnly(ctx context.Context, configuration poolPipelineConfiguration) (cpaMonitorSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !configuration.RepairOnly || s.jobs == nil {
		return cpaMonitorSummary{}, errPoolRepairNotAdmitted
	}
	cfg, err := s.poolRepairCPAConfiguration(ctx, configuration)
	if err != nil {
		return cpaMonitorSummary{}, err
	}
	files, err := cpa.New(cfg).ListAuthFiles(ctx)
	if err != nil {
		return cpaMonitorSummary{}, err
	}
	plan, err := s.poolRepairPlanForFiles(ctx, configuration, cfg, files)
	return plan.Summary, err
}

func (s *Server) poolRepairPlanForFiles(ctx context.Context, configuration poolPipelineConfiguration, cfg cpa.Config, files []cpa.RemoteAuthFile) (poolRepairPlan, error) {
	plan := poolRepairPlan{Capability: poolRepairCapabilityCPA, Candidates: []poolRepairCandidate{}}
	seen := make(map[string]bool)
	for _, remote := range files {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		plan.Summary.Checked++
		if !remote.NeedsRelogin {
			continue
		}
		job, ok := s.findCPAMonitorJob(ctx, remote)
		if !ok {
			plan.Summary.Missing++
			continue
		}
		if seen[job.ID] {
			plan.Summary.Busy++
			continue
		}
		prepared, reason := s.poolCPARepairAccount(ctx, configuration, cfg, job, remote)
		if reason != "" {
			switch reason {
			case "busy":
				plan.Summary.Busy++
			case "cooldown":
				plan.Summary.Cooldown++
			case "excluded_plan":
				plan.Summary.ExcludedPlan++
			default:
				plan.Summary.Ineligible++
			}
			continue
		}
		// Mark only verified matches. An obsolete workspace with the same
		// email must not hide the real, independently matching remote file.
		seen[job.ID] = true
		plan.Candidates = append(plan.Candidates, newPoolCPARepairCandidate(configuration, job, remote, prepared))
	}
	if _, err := s.poolRepairCPAConfiguration(ctx, configuration); err != nil {
		plan.Candidates = []poolRepairCandidate{}
		return plan, err
	}
	return plan, nil
}

// Older v3 records kept the enqueue time even after a slow repair. Only
// use FinishedAt when it still belongs to that automatic repair, never a
// later manual action on the same reusable job.
func (cfg poolPipelineConfiguration) repairCoolingDown(job *jobs.Job, now time.Time) bool {
	if cfg.ReloginCooldownMinutes <= 0 || job.AutoRepairLastAttemptAt == nil {
		return false
	}
	at := *job.AutoRepairLastAttemptAt
	if job.Automation.Purpose == jobs.AutomaticPurposeRepair401 && job.LastOperationType == "automatic_relogin" &&
		job.FinishedAt != nil && job.FinishedAt.After(at) {
		at = *job.FinishedAt
	}
	return now.Before(at.Add(time.Duration(cfg.ReloginCooldownMinutes) * time.Minute))
}

func (s *Server) poolCPARepairAccount(ctx context.Context, configuration poolPipelineConfiguration, cfg cpa.Config, job *jobs.Job, remote cpa.RemoteAuthFile) (cpaPreparedUpload, string) {
	if ctx.Err() != nil || job == nil || job.LastOperationAt.IsZero() || !remote.NeedsRelogin ||
		application.CheckInventoryOwnership(ctx, s.inventory, "cpa", cfg.BaseURL, job.Email, remote.Filename) != nil {
		return cpaPreparedUpload{}, "ineligible"
	}
	if accountplan.AutomaticRepairExcluded(job.PlanType, []string{remote.PlanType}, configuration.ExcludedPlanTypes) {
		return cpaPreparedUpload{}, "excluded_plan"
	}
	if job.Status == jobs.StatusQueued || isActiveStatus(job.Status) || len(job.AutoRepairPendingAccountIDs) > 0 {
		return cpaPreparedUpload{}, "busy"
	}
	if job.AutoRepairSyncPaused || job.RecoveryPaused || job.SecurityCheckRequired {
		return cpaPreparedUpload{}, "ineligible"
	}
	if configuration.repairCoolingDown(job, time.Now()) {
		return cpaPreparedUpload{}, "cooldown"
	}
	if !s.accountAutoRepairEligible(ctx, job) {
		return cpaPreparedUpload{}, "ineligible"
	}
	prepared, err := s.prepareCPAAccount(ctx, job)
	if err != nil {
		return cpaPreparedUpload{}, "ineligible"
	}
	matches, err := application.MatchCPARepair(ctx, s.inventory, cfg.BaseURL, prepared.account, remote, job.Email, prepared.file.AccountID)
	if err != nil || !matches {
		return cpaPreparedUpload{}, "ineligible"
	}
	if accountplan.AutomaticRepairExcluded(job.PlanType, []string{remote.PlanType, accountplan.FromAccount(prepared.account)}, configuration.ExcludedPlanTypes) {
		return cpaPreparedUpload{}, "excluded_plan"
	}
	return prepared, ""
}

func newPoolCPARepairCandidate(configuration poolPipelineConfiguration, job *jobs.Job, remote cpa.RemoteAuthFile, prepared cpaPreparedUpload) poolRepairCandidate {
	identity := poolRepairDigest("pool-cpa-identity-v1", strings.ToLower(strings.TrimSpace(job.Email)), prepared.file.AccountID)
	remoteID := poolRepairDigest("pool-cpa-file-v1", remote.Filename)
	return poolRepairCandidate{
		JobID: job.ID, RemoteID: remoteID, Identity: identity,
		CandidateRevision: poolRepairDigest("pool-cpa-candidate-v1", configuration.Revision, configuration.ConfigRevision,
			job.ID, job.LastOperationAt, job.OAuthResultID, job.LastOperationType, job.UpdatedAt, job.PlanType,
			accountplan.FromAccount(prepared.account), identity, remoteID, remote.Note, remote.Email, remote.AccountID, remote.PlanType),
	}
}

func (s *Server) dispatchPoolRepair(ctx context.Context, configuration poolPipelineConfiguration, candidate poolRepairCandidate, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.jobs == nil || !configuration.AutoReloginEnabled || (configuration.Target != "cpa" && configuration.Target != "sub2api") || ref.Purpose != jobs.AutomaticPurposeRepair401 ||
		ref.Target != configuration.Target || ref.PolicyRevision != configuration.Revision || ref.ConfigRevision != configuration.ConfigRevision ||
		candidate.JobID == "" || candidate.CandidateRevision == "" || candidate.RemoteID == "" || candidate.Identity == "" {
		return jobs.AutomaticChildState{}, errPoolRepairNotAdmitted
	}
	// A repeated call, including one after a crash or a policy change, reads
	// the original independent receipt. It never repeats discovery or login.
	if state, err := s.jobs.AutomaticChild(ctx, ref); err == nil {
		if state.JobID != candidate.JobID {
			return jobs.AutomaticChildState{}, jobs.ErrAutomaticChildChanged
		}
		return state, nil
	} else if !errors.Is(err, jobs.ErrAutomaticChildNotFound) {
		return jobs.AutomaticChildState{}, err
	}
	if configuration.Target == "sub2api" {
		return s.dispatchPoolSub2Repair(ctx, configuration, candidate, ref)
	}
	cfg, err := s.poolRepairCPAConfiguration(ctx, configuration)
	if err != nil {
		return jobs.AutomaticChildState{}, err
	}
	files, err := cpa.New(cfg).ListAuthFiles(ctx)
	if err != nil {
		return jobs.AutomaticChildState{}, errors.Join(errPoolRepairNotAdmitted, err)
	}
	for _, remote := range files {
		if poolRepairDigest("pool-cpa-file-v1", remote.Filename) != candidate.RemoteID {
			continue
		}
		job, ok := s.jobs.Get(candidate.JobID)
		if !ok {
			break
		}
		// A later account import for this email supersedes an old Job even
		// when the old committed authorization still exists on disk.
		newest, ok := s.jobs.FindByEmail(job.Email)
		if !ok || newest.ID != job.ID {
			break
		}
		prepared, reason := s.poolCPARepairAccount(ctx, configuration, cfg, job, remote)
		if reason != "" || newPoolCPARepairCandidate(configuration, job, remote, prepared) != candidate {
			break
		}
		if _, err := s.poolRepairCPAConfiguration(ctx, configuration); err != nil {
			return jobs.AutomaticChildState{}, err
		}
		values := map[string]any{"uploadTarget": jobs.UploadTargetCPA, "uploadAfterRelogin": true,
			"authorizationMethod": jobs.AuthorizationMethodChatGPT, "cpaRepairAccountId": prepared.file.AccountID, "cpaRepairFilename": remote.Filename,
			"cpaConfig": map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey, "priority": cfg.Priority, "weight": cfg.EffectiveWeight()}}
		state, err := s.jobs.QueueAutomaticChild(ctx, jobs.AutomaticChildRequest{
			Ref: ref, JobID: job.ID, Backend: cpaAutoRepairBackend(cfg), Values: values,
			RemotePlanTypes:     []string{remote.PlanType, accountplan.FromAccount(prepared.account)},
			ExpectedOperationAt: job.LastOperationAt, ExpectedOAuthResultID: job.OAuthResultID,
		})
		if errors.Is(err, jobs.ErrAutomaticChildNotAdmitted) && !errors.Is(err, jobs.ErrAutomaticChildStorage) {
			return state, errors.Join(errPoolRepairNotAdmitted, err)
		}
		return state, err
	}
	return jobs.AutomaticChildState{}, errPoolRepairNotAdmitted
}
