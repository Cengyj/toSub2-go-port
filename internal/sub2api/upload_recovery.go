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
	case "schedule_blocked":
		return saved + "任务已取消或账号复核未通过，未开启原账号调度"
	case "schedule_refused":
		return saved + "原账号调度开启失败，请在 Sub2API 核实开关和权限。" + SafeError(e.cause)
	case "schedule_verify":
		return saved + "未能确认原账号已恢复调度，请在 Sub2API 核实账号状态和调度开关"
	default:
		return saved + "原账号的恢复结果待核实，请在 Sub2API 查看当前状态"
	}
}

func (e *UploadRecoveryError) Unwrap() error { return e.cause }

// A refused or blocked switch is a definite failure. Keep the account's
// repair hold, but let the parent finish observing the rest of the pool.
func (e *UploadRecoveryError) RecoveryUnconfirmed() bool {
	return e.stage != "schedule_refused" && e.stage != "schedule_blocked"
}

// TemporaryOAuth401 recognizes a full-access account's temporary OAuth 401 cooldown while
// status is active. Restricted keys omit these fields. Inspect only the
// server's recognized reason formats; unrelated cooldowns should expire normally.
func TemporaryOAuth401(account map[string]any, now time.Time) bool {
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

// Error clearance and the persistent scheduling switch are independent.
// Only the last confirmed response describes the switch after a clear. An
// omitted or malformed field must not inherit the earlier detail's value.
type accountRecovery struct {
	cleared     bool
	schedulable *bool
}

func observedRecovery(row map[string]any, cleared bool) accountRecovery {
	result := accountRecovery{cleared: cleared}
	if on, ok := row["schedulable"].(bool); ok {
		result.schedulable = &on
	}
	return result
}

// Only the validated updated receipt identifies the account. A normal scoped
// clear-error receipt is returned after commit. If it is lost or malformed,
// reconcile the status by ID without sending the import or clear again.
func (c *Client) recoverUpdatedAccount(ctx context.Context, id string) (accountRecovery, error) {
	account, err := c.openAIOAuthDetail(ctx, id)
	if err != nil {
		return accountRecovery{}, &UploadRecoveryError{stage: "lookup", cause: err}
	}
	switch account["status"] {
	case "active":
		if !TemporaryOAuth401(account, time.Now()) {
			return observedRecovery(account, false), nil
		}
	case "inactive", "disabled", "expired":
		return observedRecovery(account, false), nil
	case "error":
	default:
		return accountRecovery{}, &UploadRecoveryError{stage: "status"}
	}

	wasTemporary := account["status"] == "active"
	var raw any
	err = c.request(ctx, http.MethodPost, "api/v1/admin/accounts/"+id+"/clear-error", nil, &raw)
	if err == nil {
		if row, ok := ScopedAccountData(raw, id); ok && row["status"] == "active" && !TemporaryOAuth401(row, time.Now()) {
			return observedRecovery(row, true), nil
		}
		err = ErrMutationOutcomeUnknown
	}
	if !IsMutationOutcomeUnknown(err) {
		return accountRecovery{}, &UploadRecoveryError{stage: "clear", cause: err}
	}
	account, readErr := c.openAIOAuthDetail(ctx, id)
	if readErr == nil {
		switch account["status"] {
		case "active":
			until, visible := account["temp_unschedulable_until"]
			if !TemporaryOAuth401(account, time.Now()) && (!wasTemporary || visible && until == nil) {
				return observedRecovery(account, true), nil
			}
		case "error":
			return accountRecovery{}, &UploadRecoveryError{stage: "still_error", cause: err}
		}
	}
	return accountRecovery{}, &UploadRecoveryError{stage: "verify", cause: errors.Join(err, readErr)}
}
