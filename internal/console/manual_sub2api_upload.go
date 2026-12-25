package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/sub2api"
)

type preparedSub2APIUpload struct {
	job  *jobs.Job
	id   string
	data []byte
}

// Uploads consume only the current committed private grant.
func (s *Server) readCommittedUpload(ctx context.Context, job *jobs.Job) ([]byte, jobExport, error) {
	data, err := application.ReadCommittedAuthorization(ctx, s.cfg.OutputRoot, job.ID, 16<<20)
	if err != nil {
		return nil, jobExport{}, errors.New("授权文件尚未提交、正在恢复或无法安全读取，已停止 Sub2API 上传")
	}
	if authmaterial.ContainsLoginSessionJSON(data) {
		return nil, jobExport{}, errors.New("导入文件含已移除的登录会话材料，已停止上传")
	}
	var doc jobExport
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&doc) != nil || decoder.Decode(new(any)) != io.EOF || doc.Type != "sub2api-data" || len(doc.Accounts) != 1 {
		return nil, jobExport{}, errors.New("选中任务的导入文件格式不正确")
	}
	account, valid := doc.Accounts[0].(map[string]any)
	if !valid || sub2api.AccountEmail(account) != strings.ToLower(strings.TrimSpace(job.Email)) {
		return nil, jobExport{}, errors.New("导入文件与选中账号身份不一致，已停止上传")
	}
	return data, doc, nil
}

// Call only after the upload session owns the account and OS leases, including
// when optional model inference is disabled. Repeated mutation checks retain
// the same captured bytes and cannot silently switch to a newer grant.
func (s *Server) checkPreparedSub2APIUploads(ctx context.Context, prepared []preparedSub2APIUpload) error {
	for _, item := range prepared {
		if err := s.jobs.CheckTOTPExportContext(ctx, item.id); err != nil {
			return err
		}
		current, err := application.ReadCommittedAuthorization(ctx, s.cfg.OutputRoot, item.id, 16<<20)
		if err != nil || !bytes.Equal(current, item.data) {
			return &sub2api.AuthorizationGateError{Reason: "authorization_changed"}
		}
	}
	return nil
}
