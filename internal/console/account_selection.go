package console

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strconv"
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

// Legacy clients omit the version. An explicit null, empty value or a
// partially versioned batch must never downgrade the entire confirmation.
type accountOperationVersion string

func (v *accountOperationVersion) UnmarshalJSON(data []byte) error {
	var value string
	if json.Unmarshal(data, &value) != nil || !validAccountRevision(value) {
		return errors.New("账号操作版本无效")
	}
	*v = accountOperationVersion(value)
	return nil
}

func validAccountRevision(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value && !strings.ContainsAny(value, "\r\n\x00")
}

// Running commands follow a single attempt across progress updates. A legacy
// client omits both fields. A partial binding cannot fall back to an ID.
func readRunningAccountHeaders(r *http.Request) (string, time.Time, error) {
	if len(r.Header.Values("X-Account-Version")) != 0 || len(r.Header.Values("X-Account-Cancellation-Version")) != 0 {
		return "", time.Time{}, errors.New("当前任务需要原记录和操作时间，请重新读取")
	}
	records, operations := r.Header.Values("X-Account-Record-Version"), r.Header.Values("X-Account-Operation-At")
	for _, name := range []string{"X-Account-Prompt-Version", "X-Account-Restart-Version"} {
		if values := r.Header.Values(name); len(values) > 0 {
			version, err := strconv.ParseUint(values[0], 10, 64)
			if len(records) != 1 || len(values) != 1 || err != nil || version == 0 || strconv.FormatUint(version, 10) != values[0] {
				return "", time.Time{}, errors.New("等待输入或待重启任务的版本无效，请重新读取")
			}
		}
	}
	if len(records) == 0 && len(operations) == 0 {
		return "", time.Time{}, nil
	}
	if len(records) == 1 && validAccountRevision(records[0]) && len(operations) == 1 {
		if at, err := time.Parse(time.RFC3339Nano, operations[0]); err == nil {
			return records[0], at, nil
		}
	}
	return "", time.Time{}, errors.New("账号记录版本或操作时间不完整，请重新读取")
}

func checkRunningAccount(w http.ResponseWriter, r *http.Request, job *jobs.Job) bool {
	record, at, err := readRunningAccountHeaders(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	if record != "" && (record != job.AccountRecordVersion() || !at.Equal(job.AccountOperationTime())) {
		writeError(w, http.StatusConflict, jobs.ErrAccountActionChanged.Error())
		return false
	}
	return true
}

func hasRunningAccountHeaders(r *http.Request) bool {
	return len(r.Header.Values("X-Account-Record-Version")) != 0 || len(r.Header.Values("X-Account-Operation-At")) != 0 ||
		len(r.Header.Values("X-Account-Prompt-Version")) != 0 || len(r.Header.Values("X-Account-Restart-Version")) != 0
}

func (s *Server) selectedActionJob(w http.ResponseWriter, r *http.Request, id string) (*jobs.Job, bool) {
	versions := r.Header.Values("X-Account-Version")
	if hasRunningAccountHeaders(r) || len(r.Header.Values("X-Account-Cancellation-Version")) != 0 ||
		len(versions) > 1 || len(versions) == 1 && !validAccountRevision(versions[0]) {
		writeError(w, http.StatusBadRequest, "账号操作版本无效，请重新读取")
		return nil, false
	}
	job, ok := s.jobs.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "job not found")
		return nil, false
	}
	if len(versions) == 1 && versions[0] != job.AccountVersion() {
		writeError(w, http.StatusConflict, jobs.ErrAccountActionChanged.Error())
		return nil, false
	}
	return job, true
}

// Resolve and validate the entire confirmed scope before the first write.
// Jobs then rechecks each snapshot under its admission lock.
func checkActionVersions(w http.ResponseWriter, ids []string, selected []*jobs.Job, versions map[string]accountOperationVersion) bool {
	if versions == nil {
		return true
	}
	if len(ids) != len(selected) || len(selected) != len(versions) {
		writeError(w, http.StatusBadRequest, "账号操作版本与选择范围不一致")
		return false
	}
	for _, job := range selected {
		if versions[job.ID] == "" {
			writeError(w, http.StatusBadRequest, "账号操作版本不完整")
			return false
		}
	}
	for _, job := range selected {
		if string(versions[job.ID]) != job.AccountVersion() {
			writeError(w, http.StatusConflict, jobs.ErrAccountActionChanged.Error())
			return false
		}
	}
	return true
}

func (s *Server) submitSelectedAction(r *http.Request, selected *jobs.Job, operation string, values map[string]any) (*jobs.Job, error) {
	var release func()
	if operation == "setup-2fa" || operation == "reset-2fa" || operation == "add-password" {
		// Capture the exact lease. A later lease for the same ID must not be
		// released if the worker changes before its cancellation is processed.
		release = s.selectedSMSRelease(selected.ID)
	}
	return s.jobs.SubmitSelectedAction(r.Context(), selected, operation, values, release)
}

func (s *Server) cancelAllSelected(w http.ResponseWriter, r *http.Request) {
	const header = "X-Account-Cancellation-Version"
	values := r.Header.Values(header)
	if len(values) > 1 || len(values) == 1 && !validAccountRevision(values[0]) ||
		len(r.Header.Values("X-Account-Version")) > 0 || hasRunningAccountHeaders(r) {
		writeError(w, http.StatusBadRequest, "停止范围不完整，请重新读取")
		return
	}
	s.smsMu.Lock()
	leases := maps.Clone(s.smsLeases)
	s.smsMu.Unlock()
	ids, err := s.jobs.CancelAllSelected(r.Header.Get(header))
	if errors.Is(err, jobs.ErrAccountActionChanged) {
		writeError(w, http.StatusConflict, "排队或运行中的任务已变化，请重新读取后确认停止范围")
		return
	}
	for _, id := range ids {
		if l := leases[id]; l != nil {
			s.finishSMS(id, l, false, "")
		}
	}
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "canceled": len(ids), "uncertain": errors.Is(err, jobs.ErrCancellationPersistence), "error": err.Error()})
		return
	}
	reply := map[string]any{"canceled": len(ids)}
	if len(values) == 1 {
		reply["cancellationVersion"] = values[0]
	}
	writeJSON(w, http.StatusOK, reply)
}

// A command echoes the identity, operation and eligibility from the selection
// index. They are preconditions, never a substitute for live file and job
// checks. Older ID-only requests omit the field altogether.
type accountCommandSelection []struct {
	accountIdentityRequest
	AccountVersion  accountOperationVersion `json:"accountVersion,omitempty"`
	LastOperationAt *time.Time              `json:"lastOperationAt"`
	CanDownload     *bool                   `json:"canDownload"`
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
	versioned := (*selection)[0].AccountVersion != ""
	for _, row := range *selection {
		if !safePathID(row.ID) || seen[row.ID] || strings.TrimSpace(row.Email) == "" ||
			row.CreatedAt == nil || row.LastOperationAt == nil || row.CanDownload == nil ||
			(row.AccountVersion != "") != versioned {
			return errors.New("账号确认信息不完整")
		}
		seen[row.ID] = true
	}
	return nil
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
			row.AccountVersion != "" && string(row.AccountVersion) != j.AccountVersion() ||
			!j.AccountOperationTime().Equal(*row.LastOperationAt) || j.ResultSaved != *row.CanDownload {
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
	AccountVersion            string    `json:"accountVersion"`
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
	operationAt := j.AccountOperationTime()
	method, methodErr := jobs.NormalizeAuthorizationMethod(j.AuthorizationMethod)
	if methodErr != nil {
		method = jobs.AuthorizationMethodUnsupported
	}
	retry := j.Status == jobs.StatusImported || j.Status == jobs.StatusFailed || j.Status == jobs.StatusCanceled || j.Status == "reauth_required" || j.Status == "resume_available"
	completed := j.Status == jobs.StatusSucceeded
	// The last operation may have failed while a previous result remains saved.
	p := accountPresentation{state: state, selection: accountSelection{
		ID: j.ID, AccountVersion: j.AccountVersion(), Email: j.Email, CreatedAt: j.CreatedAt, LastOperationAt: operationAt,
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
