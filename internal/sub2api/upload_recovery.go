package sub2api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
)

// UploadRecoveryError follows a confirmed credential update. The import
// receipt remains authoritative even when the status operation fails.
type UploadRecoveryError struct {
	stage string
	cause error
}

func (e *UploadRecoveryError) Error() string {
	const saved = "凭证已更新，"
	switch e.stage {
	case "lookup":
		return saved + "未能核实原账号状态，请检查该账号的 accounts.read 权限。" + SafeError(e.cause)
	case "status":
		return saved + "原账号状态无法识别，请在 Sub2API 核实"
	case "clear":
		return saved + "原账号错误状态未恢复，请检查该账号的 accounts.recover 权限。" + SafeError(e.cause)
	case "still_error":
		return saved + "Sub2API 复查时原账号仍为错误状态"
	default:
		return saved + "原账号的恢复结果待核实，请在 Sub2API 查看当前状态"
	}
}

func (e *UploadRecoveryError) Unwrap() error { return e.cause }

// A full-access account DTO also exposes temporary OAuth 401 cooldowns while
// status is active. Restricted keys omit these fields. Inspect only the
// server's recognized reason formats; unrelated cooldowns should expire normally.
func temporaryOAuth401(account map[string]any, now time.Time) bool {
	until, err := time.Parse(time.RFC3339, stringValue(account["temp_unschedulable_until"]))
	if err != nil || !until.After(now) {
		return false
	}
	reason, _ := account["temp_unschedulable_reason"].(string)
	if strings.HasPrefix(reason, "OAuth 401:") || strings.HasPrefix(reason, "Authentication failed (401):") {
		return true
	}
	var rule struct {
		StatusCode int    `json:"status_code"`
		Scope      string `json:"scope"`
	}
	return strings.HasPrefix(reason, "{") && decodeJSONNumbers([]byte(reason), &rule) == nil &&
		rule.StatusCode == http.StatusUnauthorized && (rule.Scope == "" || rule.Scope == "account")
}

// Only the validated updated receipt identifies the account. A normal scoped
// clear-error receipt is returned after commit. If it is lost or malformed,
// reconcile the status by ID without sending the import or clear again.
func (c *Client) recoverUpdatedAccount(ctx context.Context, id string) (bool, error) {
	account, err := c.openAIOAuthDetail(ctx, id)
	if err != nil {
		return false, &UploadRecoveryError{stage: "lookup", cause: err}
	}
	switch account["status"] {
	case "active":
		if !temporaryOAuth401(account, time.Now()) {
			return false, nil
		}
	case "inactive", "disabled", "expired":
		return false, nil
	case "error":
	default:
		return false, &UploadRecoveryError{stage: "status"}
	}

	wasTemporary := account["status"] == "active"
	var raw any
	err = c.request(ctx, http.MethodPost, "api/v1/admin/accounts/"+id+"/clear-error", nil, &raw)
	if err == nil {
		if row, ok := ScopedAccountData(raw, id); ok && row["status"] == "active" && !temporaryOAuth401(row, time.Now()) {
			return true, nil
		}
		err = ErrMutationOutcomeUnknown
	}
	if !IsMutationOutcomeUnknown(err) {
		return false, &UploadRecoveryError{stage: "clear", cause: err}
	}
	account, readErr := c.openAIOAuthDetail(ctx, id)
	if readErr == nil {
		switch account["status"] {
		case "active":
			until, visible := account["temp_unschedulable_until"]
			if !temporaryOAuth401(account, time.Now()) && (!wasTemporary || visible && until == nil) {
				return true, nil
			}
		case "error":
			return false, &UploadRecoveryError{stage: "still_error", cause: err}
		}
	}
	return false, &UploadRecoveryError{stage: "verify", cause: errors.Join(err, readErr)}
}
