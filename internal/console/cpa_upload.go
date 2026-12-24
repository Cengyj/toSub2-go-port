package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/logging"
	"tosub2-go-port/internal/sub2api"
)

var errCPAUploadConfigChanged = errors.New("CPA 连接配置已变化或无法核实，本次未提交。请在服务配置的 CPA 页读取当前配置，核对后重新确认")

// Bind a new command to a single verified connection snapshot. Legacy callers
// omit the public revision and still require matching runtime and disk state.
// No lock is held while preparing jobs, checking quality, or contacting CPA.
func (s *Server) cpaUploadConfig(r *http.Request) (cpa.Config, error) {
	expected, err := uploadRevision(r, cpaRevisionHeader)
	if err != nil {
		return cpa.Config{}, err
	}
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	if (expected != nil && *expected != s.cpa.Revision) || !s.cpaConfiguredLocked() || !s.cpaConnectionConfirmedLocked(r.Context()) {
		return cpa.Config{}, errCPAUploadConfigChanged
	}
	return s.cpaConfigLocked(), nil
}

type cpaPreparedUpload struct {
	id      string
	data    []byte
	account map[string]any
	file    cpa.AuthFile
}

func (s *Server) prepareCPAAccount(ctx context.Context, job *jobs.Job) (cpaPreparedUpload, error) {
	if err := s.jobs.CheckTOTPExportContext(ctx, job.ID); err != nil {
		return cpaPreparedUpload{}, err
	}
	if isActiveStatus(job.Status) || job.Status == jobs.StatusQueued || job.TOTPWorkflowStatus == "running" || job.TOTPWorkflowStatus == "pending" || totpRecoveryBlocked(job) {
		return cpaPreparedUpload{}, errors.New("请等待账号当前流程结束后再推送授权")
	}
	if !job.ResultSaved {
		return cpaPreparedUpload{}, errors.New("选中的账号尚无已保存的授权，请先完成授权")
	}
	data, err := application.ReadCommittedAuthorization(ctx, s.cfg.OutputRoot, job.ID, 16<<20)
	if err != nil {
		return cpaPreparedUpload{}, errors.New("授权文件尚未提交、正在恢复或无法安全读取，已停止 CPA 推送")
	}
	if authmaterial.ContainsLoginSessionJSON(data) {
		return cpaPreparedUpload{}, errors.New("授权文件含已移除的登录会话材料，已停止 CPA 推送")
	}
	var document struct {
		Type     string           `json:"type"`
		Accounts []map[string]any `json:"accounts"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&document) != nil || decoder.Decode(new(any)) != io.EOF || document.Type != "sub2api-data" || len(document.Accounts) != 1 {
		return cpaPreparedUpload{}, errors.New("授权文件格式不正确，已停止 CPA 推送")
	}
	account := document.Accounts[0]
	file, err := cpa.BuildAuthFile(account)
	if err != nil {
		return cpaPreparedUpload{}, err
	}
	if file.Filename != authmaterial.EmailFilename(job.Email) {
		return cpaPreparedUpload{}, errors.New("授权文件与选中账号不一致，已停止 CPA 推送")
	}
	return cpaPreparedUpload{id: job.ID, data: data, account: account, file: file}, nil
}

func (s *Server) uploadCPA(w http.ResponseWriter, r *http.Request) {
	var req accountIDsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	selected, ok := s.resolveGrantSelection(w, req.IDs, req.Accounts)
	if !ok {
		return
	}
	cfg, err := s.cpaUploadConfig(r)
	if err != nil {
		writeUploadInputError(w, err)
		return
	}
	prepared := make([]cpaPreparedUpload, 0, len(selected))
	blocked := func(err error) {
		var gate *sub2api.AuthorizationGateError
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": logging.SafeError(err), "outcome": "blocked", "uncertain": false,
			"qualityBlocked": errors.As(err, &gate), "selected": len(selected), "uploaded": 0, "skipped": len(selected),
			"result": map[string]any{"success": 0, "created": 0, "updated": 0}})
	}
	// Convert the whole selection before any inference or management request.
	// One incompatible, incomplete or unsafe account cannot cause a partly submitted batch.
	filenames := make(map[string]bool, len(selected))
	for _, job := range selected {
		item, err := s.prepareCPAAccount(r.Context(), job)
		if err != nil {
			blocked(err)
			return
		}
		if filenames[item.file.Filename] {
			blocked(errors.New("所选授权包含相同的邮箱文件名，请分别确认要上传的账号"))
			return
		}
		filenames[item.file.Filename] = true
		prepared = append(prepared, item)
	}
	if s.quality == nil {
		blocked(errors.New("账号推送校验服务不可用"))
		return
	}
	ctx, check, release := s.quality.NewUploadSession(r.Context(), req.IDs)
	defer release()
	for index, item := range prepared {
		if !s.jobs.MatchesAccountOperation(selected[index]) {
			blocked(errors.New("账号在推送准备期间已变化，请刷新后重新选择"))
			return
		}
		if err := s.inventory.CheckLegacyUpload(ctx, item.account); err != nil {
			blocked(err)
			return
		}
		if err := check(ctx, item.account); err != nil {
			blocked(err)
			return
		}
		// Admission acquires the account and OS leases. Verify the bytes again
		// after acquiring ownership, even when the optional quality gate is off.
		current, err := application.ReadCommittedAuthorization(ctx, s.cfg.OutputRoot, item.id, 16<<20)
		if err != nil || !bytes.Equal(current, item.data) || !s.jobs.MatchesAccountOperation(selected[index]) {
			blocked(errors.New("授权在推送准备期间已变化，请刷新后重新选择"))
			return
		}
	}
	results := make([]map[string]any, 0, len(prepared))
	confirmed, attempted, failed := 0, 0, false
	uncertain, message := false, ""
	for index, item := range prepared {
		if failed {
			results = append(results, map[string]any{"id": item.id, "outcome": "skipped"})
			continue
		}
		// A newer operation cancels this lease, and external file replacement
		// must not send a stale grant that the preflight did not authorize.
		// Recheck policy before each mutation as it may change during an
		// earlier account's request. The session retains its acquired leases.
		err = application.CheckInventoryOwnership(ctx, s.inventory, "cpa", cfg.BaseURL, sub2api.AccountEmail(item.account), item.file.Filename)
		var finishErr error
		if err == nil {
			var sent bool
			sent, err, finishErr = application.UploadCPAAccount(ctx, s.inventory, cfg, item.account, item.file, func() error {
				if err := check(ctx, item.account); err != nil {
					return err
				}
				current, readErr := application.ReadCommittedAuthorization(ctx, s.cfg.OutputRoot, item.id, 16<<20)
				if readErr != nil || !bytes.Equal(current, item.data) || !s.jobs.MatchesAccountOperation(selected[index]) {
					return errors.New("账号授权已变化或推送已取消，后续账号未发送")
				}
				return s.jobs.CheckTOTPExportContext(ctx, item.id)
			})
			if sent {
				attempted++
			}
		}
		message = logging.SafeError(err)
		if finishErr != nil {
			if err == nil {
				confirmed++
				results = append(results, map[string]any{"id": item.id, "outcome": "succeeded"})
				failed, message = true, "CPA 已确认保存，本地使用记录未能更新"
				continue
			}
			message += "，本地使用记录未能更新"
		}
		if err != nil {
			failed, uncertain = true, cpa.IsMutationOutcomeUnknown(err)
			outcome := "failed"
			if uncertain {
				outcome = "unknown"
			}
			results = append(results, map[string]any{"id": item.id, "outcome": outcome, "error": message})
			continue
		}
		confirmed++
		results = append(results, map[string]any{"id": item.id, "outcome": "succeeded"})
	}
	outcome, status := "succeeded", http.StatusOK
	if failed {
		outcome, status = "failed", http.StatusBadGateway
		if uncertain {
			outcome = "unknown"
		}
		if confirmed > 0 {
			outcome = "partial"
		}
	}
	writeJSON(w, status, map[string]any{"ok": !failed, "target": "cpa", "outcome": outcome, "uncertain": uncertain, "error": message,
		"selected": len(selected), "uploaded": confirmed, "attempted": attempted, "skipped": len(selected) - attempted,
		"result": map[string]any{"success": confirmed, "created": 0, "updated": 0}, "results": results})
}
