package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"tosub2-go-port/internal/accountexpiry"
	"tosub2-go-port/internal/jobs"
)

type accountExpiryRequest struct {
	ExpiresAt *string                   `json:"expiresAt"`
	TimeZone  string                    `json:"timeZone"`
	Account   accountExpiryConfirmation `json:"account"`
}

func (body *accountExpiryRequest) UnmarshalJSON(data []byte) error {
	type plain accountExpiryRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*plain)(body))
}

// Keep Account as a value so an explicit null reaches validation. Only an
// omitted account uses the legacy ID-only contract.
type accountExpiryConfirmation struct {
	expected *jobs.ManualExpirySelection
}

func (confirmation *accountExpiryConfirmation) UnmarshalJSON(data []byte) error {
	var account struct {
		accountIdentityRequest
		ManualExpiresAt *string `json:"manualExpiresAt"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&account); err != nil {
		return err
	}
	if !safePathID(account.ID) || strings.TrimSpace(account.Email) == "" || account.CreatedAt == nil || account.ManualExpiresAt == nil {
		return errors.New("账号确认信息不完整")
	}
	previous, err := jobs.NormalizeExpiry(*account.ManualExpiresAt)
	if err != nil || previous == "" && *account.ManualExpiresAt != "" {
		return errors.New("原手动到期时间无效")
	}
	confirmation.expected = &jobs.ManualExpirySelection{
		ID: account.ID, Email: account.Email, CreatedAt: *account.CreatedAt, ManualExpiresAt: previous,
	}
	return nil
}

// setAccountExpiry changes local display metadata without touching credentials,
// authentication, queue membership, or any remote account. Only an explicit
// empty string clears the manual override; missing/null fields are rejected.
func (s *Server) setAccountExpiry(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	var body accountExpiryRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.ExpiresAt == nil {
		writeError(w, http.StatusBadRequest, "请填写到期时间；清除手动设置时请传入空字符串")
		return
	}
	if body.Account.expected == nil {
		if _, exists := s.jobs.Get(id); !exists {
			writeError(w, http.StatusNotFound, "job not found")
			return
		}
	}
	var expires *time.Time
	if *body.ExpiresAt != "" {
		value, err := accountexpiry.ParseManual(*body.ExpiresAt, body.TimeZone, time.Now())
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		expires = &value
	}
	updated, err := s.jobs.SetManualExpiryChecked(r.Context(), id, expires, body.Account.expected)
	if err != nil {
		if errors.Is(err, jobs.ErrManualExpiryChanged) {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "ACCOUNT_SELECTION_CHANGED", "outcome": "failed", "uncertain": false, "error": jobs.ErrManualExpiryChanged.Error()})
			return
		}
		if errors.Is(err, jobs.ErrAdmissionUncertain) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "到期时间已写入，但未能确认持久保存；请重新读取并核实，避免重复提交", "uncertain": true})
			return
		}
		message := "到期时间保存失败，请检查本地存储并重试"
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			message = "请求已取消或超时，请重新读取到期时间后核实"
		}
		writeError(w, http.StatusConflict, message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": s.publicJob(updated)})
}
