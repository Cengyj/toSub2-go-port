package sub2api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"tosub2-go-port/internal/protocol"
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
	case "identity":
		return saved + "无法确认仍为同一账号，已停止恢复调度，请在 Sub2API 核实原账号"
	case "schedule_blocked":
		return saved + "错误已清除。任务已取消或账号归属、策略复核未通过，未开启原账号调度"
	case "schedule_refused":
		return saved + "错误已清除，原账号调度开启失败，请在 Sub2API 核实开关和权限。" + SafeError(e.cause)
	case "schedule_off":
		return saved + "错误已清除，复查时调用开关仍关闭，请在 Sub2API 核实调度权限"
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
	return !e.UploadSchedulingFailed()
}

func (e *UploadRecoveryError) UploadSchedulingFailed() bool {
	return e.stage == "schedule_refused" || e.stage == "schedule_blocked"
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
func (c *Client) recoverUpdatedAccount(ctx context.Context, id string, local oauthUploadAccount) (accountRecovery, error) {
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
	// Capture the diagnosis before clear-error erases it. A paused switch,
	// a temporary cooldown and an admin HTTP 401 are not account errors.
	restoreSchedule := c.cfg.BeforeReloginSchedule != nil && account["status"] == "error" && AccountError401(stringValue(account["error_message"]))
	binding := reloginBinding{local: local}
	if restoreSchedule && !binding.matches(account) {
		return accountRecovery{}, &UploadRecoveryError{stage: "identity"}
	}
	var raw any
	err = c.request(ctx, http.MethodPost, "api/v1/admin/accounts/"+id+"/clear-error", nil, &raw)
	if err == nil && !restoreSchedule {
		if row, ok := ScopedAccountData(raw, id); ok && row["status"] == "active" && !TemporaryOAuth401(row, time.Now()) {
			return observedRecovery(row, true), nil
		}
		err = ErrMutationOutcomeUnknown
	}
	if err != nil && !IsMutationOutcomeUnknown(err) {
		return accountRecovery{}, &UploadRecoveryError{stage: "clear", cause: err}
	}
	// A clear receipt can omit the switch or still carry its old value. Use
	// one fresh detail for both reconciliation and the scheduling decision.
	row, readErr := c.openAIOAuthDetail(ctx, id)
	if readErr == nil {
		switch row["status"] {
		case "active":
			if restoreSchedule {
				return c.restoreReloginSchedule(ctx, id, &binding, row)
			}
			until, visible := row["temp_unschedulable_until"]
			if !TemporaryOAuth401(row, time.Now()) && (!wasTemporary || visible && until == nil) {
				return observedRecovery(row, true), nil
			}
		case "error":
			return accountRecovery{}, &UploadRecoveryError{stage: "still_error", cause: err}
		}
	}
	return accountRecovery{}, &UploadRecoveryError{stage: "verify", cause: errors.Join(err, readErr)}
}

// The scoped importer has already selected an ID. A restricted detail may
// omit identity fields, but any visible evidence must agree with the upload
// and remain consistent on later reads, even without a full repair DTO.
type reloginBinding struct {
	local     oauthUploadAccount
	observed  bool
	visible   uploadIdentity
	createdAt string
	groups    []int
}

func (b *reloginBinding) matches(row map[string]any) bool {
	fields, _ := b.local.account["credentials"].(map[string]any)
	localExtra, _ := b.local.account["extra"].(map[string]any)
	creds, ok := row["credentials"].(map[string]any)
	extra, extraOK := row["extra"].(map[string]any)
	if !repairPrimaryRow(row) || !ok && row["credentials"] != nil || !extraOK && row["extra"] != nil || !matchingVisibleGrant(creds, fields) {
		return false
	}
	email, text := row["email"].(string)
	email = strings.TrimSpace(email)
	if !text && row["email"] != nil || email != "" && !strings.EqualFold(email, b.local.email) {
		return false
	}
	claims, err := protocol.InspectCodexExport(RemoteCredentialEvidence(creds), extra, b.local.email)
	if err != nil {
		return false
	}
	visible := uploadIdentity{
		email:     strings.ToLower(cmp.Or(stringValue(creds["email"]), stringValue(extra["email"]), claims.Metadata.Email, email)),
		client:    cmp.Or(stringValue(creds["client_id"]), stringValue(extra["client_id"])),
		workspace: cmp.Or(oauthAccountID(creds, extra), claims.Metadata.ChatGPTAccountID),
		user:      cmp.Or(stringValue(creds["chatgpt_user_id"]), stringValue(extra["chatgpt_user_id"]), claims.Metadata.ChatGPTUserID),
	}
	workspace := oauthAccountID(fields, localExtra)
	member := cmp.Or(stringValue(fields["chatgpt_user_id"]), stringValue(localExtra["chatgpt_user_id"]))
	if visible.workspace != "" && workspace != "" && visible.workspace != workspace || visible.user != "" && member != "" && visible.user != member {
		return false
	}
	created := stringValue(row["created_at"])
	var groups []int
	if _, present := row["group_ids"]; present {
		groups, err = repairGroups(row)
		if err != nil {
			return false
		}
	}
	if b.observed {
		return b.visible == visible && b.createdAt == created && slices.Equal(b.groups, groups)
	}
	b.observed, b.visible, b.createdAt, b.groups = true, visible, created, groups
	return true
}

func (c *Client) restoreReloginSchedule(ctx context.Context, id string, binding *reloginBinding, row map[string]any) (accountRecovery, error) {
	stillRecovered := func(detail map[string]any) bool {
		return detail["status"] == "active" && stringValue(detail["error_message"]) == "" &&
			!TemporaryOAuth401(detail, time.Now()) && binding.matches(detail)
	}
	if !stillRecovered(row) {
		return accountRecovery{}, &UploadRecoveryError{stage: "verify"}
	}
	guard := func() error { return c.cfg.BeforeReloginSchedule(ctx, id) }
	if err := c.ensureScheduling(ctx, id, row, guard, stillRecovered); err != nil {
		return accountRecovery{}, err
	}
	on := true
	return accountRecovery{cleared: true, schedulable: &on}, nil
}

// Both relogin workflows hold the target lock and have verified a cleared
// account. Each retains its own ownership guard and identity checks.
func (c *Client) ensureScheduling(ctx context.Context, id string, row map[string]any, guard func() error, stillRecovered func(map[string]any) bool) error {
	on, known := row["schedulable"].(bool)
	if !known {
		return &UploadRecoveryError{stage: "schedule_verify"}
	}
	if on {
		return nil
	}
	if err := guard(); err != nil {
		return &UploadRecoveryError{stage: "schedule_blocked"}
	}
	if err := ctx.Err(); err != nil {
		return &UploadRecoveryError{stage: "schedule_blocked", cause: err}
	}
	// Only a fresh read can confirm the switch. Reconcile a lost POST
	// response the same way, without replaying either write.
	err := c.request(ctx, http.MethodPost, "api/v1/admin/accounts/"+id+"/schedulable", map[string]bool{"schedulable": true}, nil)
	if err != nil && !IsMutationOutcomeUnknown(err) {
		return &UploadRecoveryError{stage: "schedule_refused", cause: err}
	}
	row, readErr := c.openAIOAuthDetail(ctx, id)
	if readErr == nil && stillRecovered(row) {
		switch row["schedulable"] {
		case true:
			return nil
		case false:
			return &UploadRecoveryError{stage: "schedule_off", cause: err}
		}
	}
	return &UploadRecoveryError{stage: "schedule_verify", cause: errors.Join(err, readErr)}
}
