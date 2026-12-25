package console

import (
	"errors"
	"net/http"
	"strconv"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/sub2api"
)

const (
	cpaRevisionHeader  = "X-CPA-Revision"
	sub2RevisionHeader = "X-Sub2API-Revision"
)

// Each account command identifies exactly one saved connection generation.
func uploadRevision(r *http.Request, name string) (int64, error) {
	values := r.Header.Values(name)
	if len(values) != 1 {
		return 0, errors.New("请使用当前页面已核实的上传配置版本")
	}
	v, err := strconv.ParseUint(values[0], 10, 53)
	if err != nil || v == 0 {
		return 0, errors.New("上传配置版本必须是正整数")
	}
	return int64(v), nil
}

// Sub2API commands already carry a private snapshot. Bind it to the browser's
// verified settings before any job, probe or remote request. This lease only
// covers admission. In-flight work retains its own copy without blocking saves.
func (s *Server) checkSub2UploadRevision(r *http.Request, cfg sub2api.Config, options sub2api.UploadOptions) error {
	revision, err := uploadRevision(r, sub2RevisionHeader)
	if err != nil {
		return err
	}
	snapshot, release, err := s.integrationSettings.HoldRevision(r.Context(), settings.Sub2API, revision)
	if err != nil {
		return err
	}
	defer release()
	saved, expected, err := parseSavedUploadSettings(snapshot.Config)
	if err != nil || !sameSub2Settings(saved, expected, cfg, options) {
		return settings.ErrConflict
	}
	return nil
}

func (s *Server) prepareUploadInputs(r *http.Request, values map[string]any) error {
	target, err := jobs.UploadTargetForValues(values)
	if err != nil {
		return err
	}
	uploadRelogin, _ := values["uploadAfterRelogin"].(bool)
	uploadTOTP, _ := values["uploadAfterTotp"].(bool)
	if !uploadRelogin && !uploadTOTP {
		return nil
	}
	if _, explicit := values["cpaConfig"]; explicit {
		return errors.New("请使用已保存的 CPA 配置和当前版本")
	}
	if target == jobs.UploadTargetSub2API {
		cfg, options, err := sub2api.ParseUploadSettings(values["sub2apiConfig"])
		if err != nil {
			return err
		}
		return s.checkSub2UploadRevision(r, cfg, options)
	}
	cfg, err := s.cpaUploadConfig(r)
	if err != nil {
		return err
	}
	values["cpaConfig"] = map[string]any{"baseUrl": cfg.BaseURL, "adminApiKey": cfg.APIKey, "priority": cfg.Priority, "weight": cfg.EffectiveWeight()}
	return nil
}

func writeUploadInputError(w http.ResponseWriter, err error) {
	if errors.Is(err, errCPAUploadConfigChanged) {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "code": "CPA_UPLOAD_CONFIG_CHANGED", "outcome": "failed", "uncertain": false, "error": err.Error()})
		return
	}
	// Settings durability can be unknown, but no upload was submitted here.
	var message string
	switch {
	case errors.Is(err, settings.ErrConflict):
		message = "Sub2API 配置已变化或与所选连接不符，本次未提交。请在服务配置中核对最新版本后重新确认"
	case errors.Is(err, settings.ErrBusy):
		message = "Sub2API 配置正在更新，本次未提交。请稍后再确认"
	case errors.Is(err, settings.ErrUnavailable), errors.Is(err, settings.ErrUncertain):
		message = "Sub2API 保存的配置无法核实，本次未提交。请先在服务配置中核对保存结果"
	default:
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	status, receipt := integrationSettingsError(err)
	receipt["error"], receipt["outcome"], receipt["uncertain"] = message, "failed", false
	writeJSON(w, status, receipt)
}
