package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/sub2api"
)

// Resolve the same saved connection used by inventoryConnection. Caller owns
// monitorMu; no runtime-only or unconfirmed legacy key authorizes v3 work.
func (s *Server) poolSub2ConnectionLocked(ctx context.Context) (sub2api.Config, error) {
	if s.monitorClosed || s.monitorUncertain || s.integrationSettings == nil {
		return sub2api.Config{}, errPoolMonitorInactive
	}
	raw, err := s.integrationSettings.LoadOptional(ctx, settings.Sub2API)
	if err != nil {
		return sub2api.Config{}, err
	}
	if raw != nil {
		cfg, _, err := parseSavedUploadSettings(raw)
		return cfg, err
	}
	if s.monitor == nil || !s.monitorKeyPersistent || s.monitorConfig.BaseURL == "" || s.monitorConfig.APIKey == "" {
		return sub2api.Config{}, errPoolMonitorInactive
	}
	saved := s.monitor.Configuration()
	if saved.CredentialRef == "" || saved.CredentialRef != s.inventorySub2Ref || !s.sub2ConnectionMatchesLocked(saved) {
		return sub2api.Config{}, errPoolMonitorChanged
	}
	return s.monitorConfig, nil
}

func (s *Server) poolRepairSub2Configuration(ctx context.Context, expected poolPipelineConfiguration) (sub2api.Config, error) {
	if ctx.Err() != nil || expected.Target != "sub2api" {
		return sub2api.Config{}, errPoolRepairNotAdmitted
	}
	current, err := s.pipelineConfiguration(ctx)
	if err != nil || !poolRepairSameConfiguration(expected, current) {
		return sub2api.Config{}, errors.Join(errPoolRepairNotAdmitted, errPoolMonitorChanged)
	}
	s.monitorMu.Lock()
	cfg, err := s.poolSub2ConnectionLocked(ctx)
	s.monitorMu.Unlock()
	if err != nil {
		return sub2api.Config{}, errors.Join(errPoolRepairNotAdmitted, err)
	}
	// Verify again after loading the private connection, including changes to
	// independent saved upload settings. The parent holds the policy lease.
	current, err = s.pipelineConfiguration(ctx)
	if err != nil || !poolRepairSameConfiguration(expected, current) {
		return sub2api.Config{}, errors.Join(errPoolRepairNotAdmitted, errPoolMonitorChanged)
	}
	return cfg, nil
}

func (s *Server) planPoolSub2Repairs(ctx context.Context, configuration poolPipelineConfiguration) (poolRepairPlan, error) {
	plan := poolRepairPlan{Capability: poolRepairCapabilitySub2, Candidates: []poolRepairCandidate{}}
	if s.jobs == nil {
		return plan, errPoolRepairNotAdmitted
	}
	cfg, err := s.poolRepairSub2Configuration(ctx, configuration)
	if err != nil {
		return plan, err
	}
	found, err := sub2api.New(cfg).RepairAccounts(ctx, cfg.GroupIDs)
	if err != nil {
		return plan, err
	}
	plan.Summary.Checked, plan.Summary.Ineligible = len(found.Accounts)+found.Missing, found.Missing
	protect := configuration.protectSub2Repairs()
	if protect {
		plan.Skipped401IDs = found.Skipped401IDs
	}
	seen := make(map[string]bool)
	var missing []inventory.Sub2CleanupIdentity
	var revisions map[string]string
	for _, remote := range found.Accounts {
		if err := ctx.Err(); err != nil {
			return plan, err
		}
		if !remote.NeedsRelogin {
			continue
		}
		job, ok := s.jobs.FindByEmail(remote.Email)
		if !ok {
			plan.Summary.Missing++
			if protect && !accountplan.AutomaticRepairExcluded("", []string{remote.PlanType}, configuration.ExcludedPlanTypes) {
				if revisions == nil {
					revisions = make(map[string]string)
				}
				if id, ok := inventoryremote.Sub2CleanupCandidate(remote); ok {
					missing = append(missing, id)
					revisions[id.RemoteID] = remote.Revision
				}
			}
		} else if seen[job.ID] {
			plan.Summary.Busy++
		} else {
			localPlan, reason := s.poolSub2RepairAccount(ctx, configuration, cfg, job, remote)
			switch reason {
			case "":
				seen[job.ID] = true
				plan.Candidates = append(plan.Candidates, newPoolSub2RepairCandidate(configuration, job, remote, localPlan))
				continue // The child intent already records this ID.
			case "busy":
				plan.Summary.Busy++
			case "cooldown":
				plan.Summary.Cooldown++
			case "excluded_plan":
				plan.Summary.ExcludedPlan++
			default:
				plan.Summary.Ineligible++
			}
		}
		if protect {
			plan.Skipped401IDs = append(plan.Skipped401IDs, int64(remote.ID))
		}
	}
	slices.Sort(plan.Skipped401IDs)
	if len(missing) > 0 {
		plan.absence = s.planSub2Absence(ctx, cfg.BaseURL, missing, revisions, configuration.Policy.SourceScope == replenish.SourceAll)
	}
	if _, err := s.poolRepairSub2Configuration(ctx, configuration); err != nil {
		plan.Candidates = []poolRepairCandidate{}
		return plan, err
	}
	return plan, nil
}

func (s *Server) poolSub2RepairAccount(ctx context.Context, configuration poolPipelineConfiguration, cfg sub2api.Config, job *jobs.Job, remote sub2api.RepairAccount) (string, string) {
	if ctx.Err() != nil || job == nil || job.LastOperationAt.IsZero() || !remote.NeedsRelogin || !strings.EqualFold(job.Email, remote.Email) ||
		application.CheckInventoryOwnership(ctx, s.inventory, "sub2api", cfg.BaseURL, job.Email, strconv.Itoa(remote.ID)) != nil {
		return "", "ineligible"
	}
	if accountplan.AutomaticRepairExcluded(job.PlanType, []string{remote.PlanType}, configuration.ExcludedPlanTypes) {
		return "", "excluded_plan"
	}
	if job.Status == jobs.StatusQueued || isActiveStatus(job.Status) || len(job.AutoRepairPendingAccountIDs) > 0 {
		return "", "busy"
	}
	if job.AutoRepairSyncPaused || job.RecoveryPaused || job.SecurityCheckRequired || !job.ResultSaved || !s.accountAutoRepairEligible(ctx, job) {
		return "", "ineligible"
	}
	if configuration.ReloginCooldownMinutes > 0 && job.AutoRepairLastAttemptAt != nil &&
		time.Since(*job.AutoRepairLastAttemptAt) < time.Duration(configuration.ReloginCooldownMinutes)*time.Minute {
		return "", "cooldown"
	}
	if s.jobs.CheckTOTPExportContext(ctx, job.ID) != nil {
		return "", "ineligible"
	}
	data, err := application.ReadCommittedAuthorization(ctx, s.cfg.OutputRoot, job.ID, 16<<20)
	if err != nil || authmaterial.ContainsLoginSessionJSON(data) {
		return "", "ineligible"
	}
	var doc struct {
		Type     string           `json:"type"`
		Accounts []map[string]any `json:"accounts"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if d.Decode(&doc) != nil || d.Decode(new(any)) != io.EOF || doc.Type != "sub2api-data" || len(doc.Accounts) != 1 {
		return "", "ineligible"
	}
	identity, err := sub2api.RepairIdentity(doc.Accounts[0])
	if err != nil || identity != remote.Identity || s.inventory.CheckAutomaticLogin(ctx, doc.Accounts[0]) != nil {
		return "", "ineligible"
	}
	localPlan := accountplan.FromAccount(doc.Accounts[0])
	if accountplan.AutomaticRepairExcluded(job.PlanType, []string{remote.PlanType, localPlan}, configuration.ExcludedPlanTypes) {
		return "", "excluded_plan"
	}
	return localPlan, ""
}

func newPoolSub2RepairCandidate(configuration poolPipelineConfiguration, job *jobs.Job, remote sub2api.RepairAccount, localPlan string) poolRepairCandidate {
	return poolRepairCandidate{
		JobID: job.ID, RemoteID: strconv.Itoa(remote.ID), Identity: remote.Identity,
		CandidateRevision: poolRepairDigest("pool-sub2-candidate-v1", configuration.Revision, configuration.ConfigRevision,
			job.ID, job.LastOperationAt, job.OAuthResultID, job.LastOperationType, job.UpdatedAt, job.PlanType, localPlan, remote.Revision),
	}
}

func (s *Server) dispatchPoolSub2Repair(ctx context.Context, configuration poolPipelineConfiguration, candidate poolRepairCandidate, ref jobs.AutomationRef) (jobs.AutomaticChildState, error) {
	cfg, err := s.poolRepairSub2Configuration(ctx, configuration)
	if err != nil {
		return jobs.AutomaticChildState{}, err
	}
	id, err := strconv.Atoi(candidate.RemoteID)
	if err != nil || id <= 0 || int64(id) >= 1<<53 || strconv.Itoa(id) != candidate.RemoteID {
		return jobs.AutomaticChildState{}, errPoolRepairNotAdmitted
	}
	remote, err := sub2api.New(cfg).RepairAccount(ctx, id)
	if err != nil {
		return jobs.AutomaticChildState{}, errors.Join(errPoolRepairNotAdmitted, err)
	}
	if !sub2api.RepairAccountInScope(remote, cfg.GroupIDs) {
		return jobs.AutomaticChildState{}, errPoolRepairNotAdmitted
	}
	job, ok := s.jobs.Get(candidate.JobID)
	if !ok {
		return jobs.AutomaticChildState{}, errPoolRepairNotAdmitted
	}
	newest, ok := s.jobs.FindByEmail(job.Email)
	if !ok || newest.ID != job.ID {
		return jobs.AutomaticChildState{}, errPoolRepairNotAdmitted
	}
	localPlan, reason := s.poolSub2RepairAccount(ctx, configuration, cfg, job, remote)
	if reason != "" || newPoolSub2RepairCandidate(configuration, job, remote, localPlan) != candidate {
		return jobs.AutomaticChildState{}, errPoolRepairNotAdmitted
	}
	latest, err := s.poolRepairSub2Configuration(ctx, configuration)
	if err != nil {
		return jobs.AutomaticChildState{}, err
	}
	if sub2api.RepairBackendIdentity(cfg) != sub2api.RepairBackendIdentity(latest) || !slices.Equal(cfg.GroupIDs, latest.GroupIDs) {
		return jobs.AutomaticChildState{}, errors.Join(errPoolRepairNotAdmitted, errPoolMonitorChanged)
	}
	cfg = latest
	values := map[string]any{"uploadTarget": jobs.UploadTargetSub2API, "uploadAfterRelogin": true,
		"authorizationMethod": jobs.AuthorizationMethodChatGPT, "sub2RepairID": remote.ID,
		"sub2RepairIdentity": remote.Identity, "sub2RepairRevision": remote.Revision,
		"sub2apiConfig": map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey, "groupIds": cfg.GroupIDs}}
	s.jobs.SetAutoRepairPolicy(jobs.AutoRepairPolicy{Enabled: true, Backend: sub2api.RepairBackendIdentity(cfg),
		ExcludedPlanTypes: configuration.ExcludedPlanTypes})
	state, err := s.jobs.QueueAutomaticChild(ctx, jobs.AutomaticChildRequest{
		Ref: ref, JobID: job.ID, Backend: sub2api.RepairBackendIdentity(cfg), Values: values,
		RemoteAccountIDs: []int{remote.ID}, RemotePlanTypes: []string{remote.PlanType, localPlan},
		ExpectedOperationAt: job.LastOperationAt, ExpectedOAuthResultID: job.OAuthResultID,
	})
	if errors.Is(err, jobs.ErrAutomaticChildNotAdmitted) && !errors.Is(err, jobs.ErrAutomaticChildStorage) {
		return state, errors.Join(errPoolRepairNotAdmitted, err)
	}
	return state, err
}
