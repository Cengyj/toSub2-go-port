package console

import (
	"fmt"
	"strings"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/jobs"
)

// Old consoles may still send the former password toggle. Password login is
// now the protocol default, so neither true nor false can override it. Drop
// the obsolete field before any action reaches the job manager.
func discardLegacyPasswordLogin(action string, values map[string]any) error {
	for key := range values {
		if key != "requirePasswordLogin" && strings.EqualFold(removedAuthenticationInputKeyNormalizer.Replace(key), "requirePasswordLogin") {
			return fmt.Errorf("不支持的旧密码登录字段，请刷新页面")
		}
	}
	raw, present := values["requirePasswordLogin"]
	if !present {
		return nil
	}
	if _, ok := raw.(bool); !ok {
		return fmt.Errorf("requirePasswordLogin 必须是布尔值")
	}
	switch action {
	case "setup-2fa", "relogin", "retry", "regenerate", "reauthorize":
	default:
		return fmt.Errorf("密码登录已是默认流程，当前操作不接受旧密码登录选项")
	}
	delete(values, "requirePasswordLogin")
	return nil
}

func normalizeReloginUpload(action string, values map[string]any) (bool, error) {
	value, present := values["uploadAfterRelogin"]
	if !present {
		return false, nil
	}
	enabled, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("uploadAfterRelogin 必须是布尔值")
	}
	if enabled && action != "relogin" {
		return false, fmt.Errorf("重登后自动上传只能用于重新登录授权")
	}
	if enabled {
		if err := application.ValidateUploadSettings(values); err != nil {
			return false, err
		}
	}
	return enabled, nil
}

func publicReloginUpload(j *jobs.Job, out map[string]any) map[string]any {
	out["uploadTarget"], _ = jobs.NormalizeUploadTarget(j.UploadTarget)
	out["uploadAfterRelogin"] = j.UploadAfterRelogin
	out["reloginAuthorizationSaved"] = j.ReloginAuthorizationSaved
	out["reloginUploadStatus"] = j.ReloginUploadStatus
	out["reloginUploadError"] = j.ReloginUploadError
	return out
}
