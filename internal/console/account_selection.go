package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"tosub2-go-port/internal/jobs"
)

// Pointers distinguish a missing or null field from an explicitly echoed
// zero time on a paused legacy record. The latter must still match Jobs.
type accountIdentityRequest struct {
	ID        string     `json:"id"`
	Email     string     `json:"email"`
	CreatedAt *time.Time `json:"createdAt"`
}

// A command echoes the identity, operation and eligibility from the selection
// index. They are preconditions, never a substitute for live file and job
// checks. Older ID-only requests omit the field altogether.
type accountCommandSelection []struct {
	accountIdentityRequest
	LastOperationAt *time.Time `json:"lastOperationAt"`
	CanDownload     *bool      `json:"canDownload"`
}

func (selection *accountCommandSelection) UnmarshalJSON(data []byte) error {
	type plain accountCommandSelection
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode((*plain)(selection)); err != nil {
		return err
	}
	if len(*selection) == 0 || len(*selection) > 500 {
		return errors.New("账号确认范围无效")
	}
	seen := make(map[string]bool, len(*selection))
	for _, row := range *selection {
		if !safePathID(row.ID) || seen[row.ID] || strings.TrimSpace(row.Email) == "" ||
			row.CreatedAt == nil || row.LastOperationAt == nil || row.CanDownload == nil {
			return errors.New("账号确认信息不完整")
		}
		seen[row.ID] = true
	}
	return nil
}

func accountOperationTime(j *jobs.Job) time.Time {
	if j.LastOperationAt.IsZero() {
		return j.UpdatedAt
	}
	return j.LastOperationAt
}

func (s *Server) resolvePrivateSelection(w http.ResponseWriter, ids []string, selection accountCommandSelection) ([]*jobs.Job, bool) {
	if selection == nil {
		return s.resolveSelectedJobs(w, ids)
	}
	if len(ids) != len(selection) {
		writeError(w, http.StatusBadRequest, "账号确认范围不完整")
		return nil, false
	}
	for i, row := range selection {
		if ids[i] != row.ID {
			writeError(w, http.StatusBadRequest, "账号确认范围不匹配")
			return nil, false
		}
	}
	selected, ok := s.resolveSelectedJobs(w, ids)
	if !ok {
		return nil, false
	}
	for i, row := range selection {
		j := selected[i]
		if !j.MatchesAccountIdentity(row.ID, row.Email, *row.CreatedAt) ||
			!accountOperationTime(j).Equal(*row.LastOperationAt) || j.ResultSaved != *row.CanDownload {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "ACCOUNT_SELECTION_CHANGED", "outcome": "failed", "uncertain": false,
				"error": "账号身份或授权状态已变化，本次未提交。请刷新后重新选择。"})
			return nil, false
		}
	}
	return selected, true
}

// Reject a mixed private operation before an unsupported grant can be
// silently skipped as an unsaved account, including on legacy ID-only routes.
func (s *Server) resolveGrantSelection(w http.ResponseWriter, ids []string, selection accountCommandSelection) ([]*jobs.Job, bool) {
	selected, ok := s.resolvePrivateSelection(w, ids, selection)
	if !ok {
		return nil, false
	}
	for _, job := range selected {
		if _, err := jobs.NormalizeAuthorizationMethod(job.AuthorizationMethod); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return nil, false
		}
	}
	return selected, true
}

// accountSelection is the opt-in cross-page command index. It deliberately
// carries identity, operation generation, login mode and final capabilities,
// not row diagnostics or workflow presentation. Visible rows keep their full contract.
// Explicit false values are part of this contract and must not be omitted.
type accountSelection struct {
	ID                        string    `json:"id"`
	Email                     string    `json:"email"`
	CreatedAt                 time.Time `json:"createdAt"`
	LastOperationAt           time.Time `json:"lastOperationAt"`
	Attempt                   int       `json:"attempt"`
	AuthorizationMethod       string    `json:"authorizationMethod"`
	LoginMode                 string    `json:"loginMode"`
	Status                    string    `json:"status"`
	OperationStatus           string    `json:"operationStatus"`
	CanResume                 bool      `json:"canResume"`
	CanDownload               bool      `json:"canDownload"`
	CanRegenerate             bool      `json:"canRegenerate"`
	CanRetry                  bool      `json:"canRetry"`
	CanForceRelogin           bool      `json:"canForceRelogin"`
	CanSetupTOTP              bool      `json:"canSetupTotp"`
	CanResetTOTP              bool      `json:"canResetTotp"`
	CanAddPassword            bool      `json:"canAddPassword"`
	CanCompleteTOTP           bool      `json:"canCompleteTotp"`
	TOTPExportBlocked         bool      `json:"totpExportBlocked"`
	TOTPRecoveryPending       bool      `json:"totpRecoveryPending"`
	TOTPCredentialInvalidated bool      `json:"totpCredentialInvalidated"`
	TOTPCompletionPending     bool      `json:"totpCompletionPending"`
	TOTPWorkflowStatus        string    `json:"totpWorkflowStatus"`
}

// accountPresentation is transient. The compact wire type and the full row
// consume the same captured, final display decisions. Neither authorizes work.
type accountPresentation struct {
	selection                                                accountSelection
	state                                                    jobs.TOTPListState
	setupReason, resetReason, completionReason, exportReason string
}

func (s *Server) accountPresentation(j *jobs.Job, state jobs.TOTPListState) accountPresentation {
	mode := j.LoginMode
	if mode == "" {
		mode = "email_otp"
	}
	operationAt := accountOperationTime(j)
	method, methodErr := jobs.NormalizeAuthorizationMethod(j.AuthorizationMethod)
	if methodErr != nil {
		method = jobs.AuthorizationMethodUnsupported
	}
	retry := j.Status == jobs.StatusImported || j.Status == jobs.StatusFailed || j.Status == jobs.StatusCanceled || j.Status == "reauth_required" || j.Status == "resume_available"
	completed := j.Status == jobs.StatusSucceeded
	// The last operation may have failed while a previous result remains saved.
	p := accountPresentation{state: state, selection: accountSelection{
		ID: j.ID, Email: j.Email, CreatedAt: j.CreatedAt, LastOperationAt: operationAt,
		Attempt: j.Attempts, AuthorizationMethod: method, LoginMode: mode, Status: j.Status, OperationStatus: j.OperationStatus,
		CanDownload: j.ResultSaved, CanRetry: retry, CanResume: j.Status == "resume_available",
		CanRegenerate:   (completed || retry && j.Stage == "refresh_output_pending") && j.ResultSaved,
		CanForceRelogin: completed || retry, CanAddPassword: !j.HasPassword && s.canSecurityOperation(j),
		TOTPRecoveryPending: j.TOTPRecoveryPending, TOTPCredentialInvalidated: j.TOTPCredentialInvalidated,
		TOTPWorkflowStatus: j.TOTPWorkflowStatus, TOTPCompletionPending: state.CompletionPending,
	}}
	s.applyTOTPListState(j, &p)
	if methodErr != nil {
		// A fresh login may replace the old grant. Keep any local 2FA
		// completion and its existing barriers intact.
		a := &p.selection
		a.CanDownload, a.CanRetry, a.CanResume, a.CanRegenerate = false, false, false, false
		a.CanAddPassword, a.CanSetupTOTP, a.CanResetTOTP = false, false, false
		if !a.TOTPExportBlocked {
			p.setupReason, p.resetReason = methodErr.Error(), methodErr.Error()
		}
	}
	return p
}
