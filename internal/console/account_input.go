package console

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"tosub2-go-port/internal/jobs"
)

// Bind every response to the operation and prompt displayed by the console.
func parseInputExpectation(body map[string]any) (*jobs.InputExpectation, error) {
	raw := body["expectation"]
	fields, ok := raw.(map[string]any)
	if !ok || len(fields) != 2 {
		return nil, errors.New("输入需要完整的操作时间和阶段")
	}
	operation, ok := fields["operationAt"].(string)
	stage, stageOK := fields["stage"].(string)
	at, err := time.Parse(time.RFC3339Nano, operation)
	if !ok || !stageOK || stage == "" || err != nil || at.IsZero() {
		return nil, errors.New("输入的操作时间或阶段无效")
	}
	return &jobs.InputExpectation{OperationAt: at, Stage: stage}, nil
}

func (s *Server) submitAccountInput(w http.ResponseWriter, r *http.Request, id string) {
	var body map[string]any
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := rejectRemovedAuthenticationInputs(body); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	expected, err := parseInputExpectation(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	record, at, err := readRunningAccountHeaders(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !expected.OperationAt.Equal(at) {
		writeError(w, http.StatusBadRequest, "账号记录与输入需要同一操作时间和完整阶段")
		return
	}
	expected.RecordVersion = record
	expected.PromptVersion = r.Header.Get("X-Account-Prompt-Version")

	for field := range body {
		switch field {
		case "action", "value", "expectation":
		default:
			writeError(w, http.StatusBadRequest, "输入请求包含不支持的字段")
			return
		}
	}
	actionName, _ := body["action"].(string)
	if actionName == "" {
		writeError(w, http.StatusBadRequest, "请选择当前等待的输入操作")
		return
	}
	job, exists := s.jobs.Get(id)
	if !exists {
		writeError(w, 404, "job not found")
		return
	}
	value, ok := body["value"].(string)
	if _, supplied := body["value"]; supplied && !ok {
		writeError(w, http.StatusBadRequest, "输入值必须为字符串")
		return
	}
	if actionName != "password" {
		value = strings.TrimSpace(value)
	}
	stage := actionName
	switch actionName {
	case "resend_email":
		stage = "email_otp"
		value = "r"
	case "resend_phone":
		stage = "phone_otp"
		value = "r"
	case "change_phone":
		stage = "phone_otp"
		value = "p"
	}
	switch stage {
	case "email_otp", "phone", "phone_otp", "password", "mfa_otp", "totp_setup_otp":
	default:
		writeError(w, 400, "Unsupported input action")
		return
	}
	if job.Status != stage {
		writeError(w, 409, "任务当前不在对应输入阶段")
		return
	}
	if expected.PromptVersion == "" {
		writeError(w, http.StatusBadRequest, "缺少当前等待输入的版本，请重新读取")
		return
	}
	if stage == "password" && value == "" {
		writeError(w, 400, "密码不能为空")
		return
	}
	if (actionName == "email_otp" || actionName == "mfa_otp" || actionName == "totp_setup_otp") && !regexp.MustCompile(`^[0-9]{6}$`).MatchString(value) {
		writeError(w, 400, "验证码必须为6位数字")
		return
	}
	if actionName == "phone_otp" && !regexp.MustCompile(`^[0-9]{4,8}$`).MatchString(value) {
		writeError(w, 400, "手机验证码必须为4到8位数字")
		return
	}
	if stage == "phone" && !regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`).MatchString(value) {
		writeError(w, 400, "手机号须使用E.164格式")
		return
	}
	var prepare func()
	if stage == "phone" || stage == "phone_otp" {
		// Jobs claims the displayed prompt before calling prepare outside
		// its lock. Never resolve the lease again by ID during that gap.
		s.smsMu.Lock()
		lease := s.smsLeases[id]
		s.smsMu.Unlock()
		prepare = func() {
			if lease == nil {
				return
			}
			if stage == "phone" {
				s.prepareSMSPhoneInput(id, lease, value)
			} else if actionName == "change_phone" {
				s.finishSMS(id, lease, false, "")
			} else {
				s.pauseSMSSubmission(id, lease, value)
			}
		}
	}
	if expected.Stage != stage || !s.jobs.InputForStageWithPreparationExpected(id, *expected, map[string]any{stage: value}, prepare) {
		writeError(w, http.StatusConflict, "操作或输入阶段已变化，请刷新后重试")
		return
	}
	s.writeAcceptedInput(w, id, expected)
}

// Acceptance precedes the optional public snapshot. Do not return a later
// owner's data, or invite a replay if the view changed after submission.
func (s *Server) writeAcceptedInput(w http.ResponseWriter, id string, expected *jobs.InputExpectation) {
	j, _ := s.jobs.Get(id)
	if j != nil && j.AccountRecordVersion() == expected.RecordVersion && j.LastOperationAt.Equal(expected.OperationAt) {
		// publicJob also reads queue and availability state by ID.
		row := s.publicJob(j)
		current, ok := s.jobs.QueryAccount(id)
		if ok && j.MatchesAccountIdentity(current.ID, current.Email, current.CreatedAt) && current.LastOperationAt.Equal(expected.OperationAt) {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": row})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "outcome": "accepted", "job": nil,
		"message": "输入已受理，账号记录或操作已变化，请刷新核对，不要重复提交。"})
}
