package application

import (
	"context"
	"errors"
	"strconv"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/sub2api"
)

func uploadSub2AutoRepair(ctx context.Context, manager *jobs.Manager, job *jobs.Job, repo *inventory.Repository, cfg sub2api.Config, values, account map[string]any) error {
	// The manager checks this runner's operation snapshot under its lock. Bind
	// the actual private connection and original ID before any remote read.
	id, _ := values["sub2RepairID"].(int)
	if id <= 0 || len(job.AutoRepairPendingAccountIDs) != 1 || job.AutoRepairPendingAccountIDs[0] != id ||
		job.AutoRepairBackend != sub2api.RepairBackendIdentity(cfg) {
		return jobs.ErrAutoRepairSuperseded
	}
	localPlan := accountplan.FromAccount(account)
	if err := manager.CheckSub2AutoRepairUpload(job, localPlan, ""); err != nil {
		return err
	}
	identity, _ := values["sub2RepairIdentity"].(string)
	revision, _ := values["sub2RepairRevision"].(string)
	expected := sub2api.RepairAccount{ID: id, Identity: identity, Revision: revision}
	// The client holds the target lock and has re-read the original row.
	// Revalidate mutable local evidence before committing the transfer intent.
	guard := func(remote sub2api.RepairAccount) error {
		if err := CheckInventoryOwnership(ctx, repo, jobs.UploadTargetSub2API, cfg.BaseURL, job.Email, strconv.Itoa(id)); err != nil {
			return manager.PauseSub2AutoRepairUpload(job, err.Error())
		}
		if err := manager.CheckTOTPWorkflowExportContext(ctx, job.ID); err != nil {
			return err
		}
		return manager.CheckSub2AutoRepairUpload(job, localPlan, remote.PlanType)
	}
	trackSub2GrantTransfers(repo, &cfg, true)
	err := sub2api.New(cfg).RepairAccountCredentials(ctx, expected, account, guard)
	if err == nil {
		return nil
	}
	if sub2api.IsRepairNotSent(err) {
		if errors.Is(err, jobs.ErrAutoRepairUploadPaused) || errors.Is(err, jobs.ErrAutoRepairSuperseded) {
			return err
		}
		paused := manager.PauseSub2AutoRepairUpload(job, sub2api.SafeError(err))
		return &workflowUploadError{message: paused.Error(), cause: errors.Join(paused, err)}
	}
	return &workflowUploadError{message: sub2api.SafeError(err), cause: err, uncertain: sub2api.IsMutationOutcomeUnknown(err)}
}
