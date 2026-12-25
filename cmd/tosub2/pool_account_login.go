package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

// The runner already owns the OS account lease. Reserving an account query
// here would conflict with its own active job; use the established committed
// export reader and the same inventory alias/identity fences directly.
func (r jobOperationRunner) checkPoolAccountLogin(ctx context.Context, job *jobs.Job, operation, method string) error {
	if r.inventory == nil || r.manager == nil || job == nil || operation != "relogin" || method != jobs.AuthorizationMethodChatGPT || job.Automation.ChildID == "" {
		return jobs.ErrAutomaticChildInvalid
	}
	current, ok := r.manager.Get(job.ID)
	if !ok || current.Automation != job.Automation || !current.LastOperationAt.Equal(job.LastOperationAt) || current.OAuthResultID != job.OAuthResultID || current.Email != job.Email {
		return jobs.ErrAutomaticChildChanged
	}
	path := filepath.Join(r.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
	for _, name := range []string{".sub2api-import-oauth.json.refresh-grant-recovery.json", ".sub2api-data.json.refresh-grant-recovery.json"} {
		if _, err := os.Lstat(filepath.Join(r.cfg.OutputRoot, job.ID, name)); !errors.Is(err, os.ErrNotExist) {
			return application.ErrInsightRecoveryPending
		}
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) && !job.ResultSaved {
		if job.Automation.Purpose == jobs.AutomaticPurposeRepair401 {
			return application.ErrInsightGrantUnavailable
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return r.manager.BeginReplenishExport(job, nil)
	} else if err != nil {
		return application.ErrInsightGrantUnavailable
	}
	data, err := application.ReadCommittedAuthorization(ctx, r.cfg.OutputRoot, job.ID, 2<<20)
	if err != nil {
		return err
	}
	var document struct {
		Type     string           `json:"type"`
		Version  int              `json:"version"`
		Accounts []map[string]any `json:"accounts"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&document) != nil || document.Type != "sub2api-data" || document.Version < 0 || document.Version > 1 || len(document.Accounts) != 1 {
		return application.ErrInsightGrantUnavailable
	}
	account := document.Accounts[0]
	creds, _ := account["credentials"].(map[string]any)
	extra, _ := account["extra"].(map[string]any)
	if protocol.ValidateOAuthExportIdentity(creds, extra, job.Email) != nil {
		return application.ErrInsightGrantIdentity
	}
	if method, err := jobs.AuthorizationMethodForClientIdentity(creds, extra); err != nil || method != jobs.AuthorizationMethodChatGPT {
		return application.ErrInsightGrantIdentity
	}
	if job.Automation.Purpose == jobs.AutomaticPurposeRepair401 {
		identity, err := sub2api.RepairIdentity(account)
		if err != nil || identity == "" || identity != current.Input["sub2RepairIdentity"] {
			return application.ErrInsightGrantIdentity
		}
	}
	// A manual transfer may have settled while this child was queued.
	// Only an in-place repair can log in again for a confirmed member.
	check := r.inventory.CheckAutomaticLogin
	if job.Automation.Purpose == jobs.AutomaticPurposeReplenishAccount {
		check = r.inventory.CheckReplenishmentLogin
	}
	if err := check(ctx, account); err != nil {
		return errors.Join(inventory.ErrGrantOwned, err)
	}
	if job.Automation.Purpose == jobs.AutomaticPurposeReplenishAccount {
		if err := ctx.Err(); err != nil {
			return err
		}
		return r.manager.BeginReplenishExport(job, data)
	}
	if job.Automation.Purpose == jobs.AutomaticPurposeRepair401 {
		values := current.Input
		cfg, _, err := sub2api.ParseUploadSettings(values["sub2apiConfig"])
		id, _ := values["sub2RepairID"].(int)
		if err != nil || id <= 0 || len(job.AutoRepairPendingAccountIDs) != 1 || job.AutoRepairPendingAccountIDs[0] != id ||
			job.AutoRepairBackend != sub2api.RepairBackendIdentity(cfg) {
			return jobs.ErrAutomaticChildChanged
		}
		remote, err := sub2api.New(cfg).RepairAccount(ctx, id)
		if err != nil {
			return errors.New("登录前无法核实 Sub2API 原账号，未开始自动重登")
		}
		if !remote.NeedsRelogin || remote.Identity != values["sub2RepairIdentity"] || remote.Revision != values["sub2RepairRevision"] || !sub2api.RepairAccountInScope(remote, cfg.GroupIDs) {
			return jobs.ErrAutomaticChildChanged
		}
		if err := application.CheckInventoryOwnership(ctx, r.inventory, jobs.UploadTargetSub2API, cfg.BaseURL, job.Email, strconv.Itoa(id)); err != nil {
			return err
		}
	}
	return ctx.Err()
}
