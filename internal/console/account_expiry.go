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
	ExpiresAt *string `json:"expiresAt"`
	TimeZone  string  `json:"timeZone"`
	Account   struct {
		accountIdentityRequest
		ManualExpiresAt *string `json:"manualExpiresAt"`
	} `json:"account"`
}

func (body *accountExpiryRequest) UnmarshalJSON(data []byte) error {
	type plain accountExpiryRequest
	return unmarshalDisplayEdit(data, (*plain)(body))
}

func unmarshalDisplayEdit(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst)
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
	account := body.Account
	if !safePathID(account.ID) || strings.TrimSpace(account.Email) == "" || account.CreatedAt == nil || account.ManualExpiresAt == nil {
		writeError(w, http.StatusBadRequest, "请核对账号身份和原手动到期时间后重新提交")
		return
	}
	previous, err := jobs.NormalizeExpiry(*account.ManualExpiresAt)
	if err != nil || previous == "" && *account.ManualExpiresAt != "" {
		writeError(w, http.StatusBadRequest, "原手动到期时间无效")
		return
	}
	expected := jobs.ManualExpirySelection{
		ID: account.ID, Email: account.Email, CreatedAt: *account.CreatedAt, ManualExpiresAt: previous,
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
	updated, err := s.jobs.SetManualExpiryChecked(r.Context(), id, expires, &expected)
	s.writeAccountDisplayEdit(w, updated, err, "到期时间", jobs.ErrManualExpiryChanged)
}

func (s *Server) writeAccountDisplayEdit(w http.ResponseWriter, updated *jobs.Job, err error, label string, changed error) {
	if err != nil {
		if errors.Is(err, changed) {
			writeJSON(w, http.StatusConflict, map[string]any{"code": "ACCOUNT_SELECTION_CHANGED", "outcome": "failed", "uncertain": false, "error": changed.Error()})
			return
		}
		if errors.Is(err, jobs.ErrAdmissionUncertain) {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": label + "已写入，但未能确认持久保存。请重新读取并核实，避免重复提交", "uncertain": true})
			return
		}
		message := label + "保存失败，请检查本地存储并重试"
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			message = "请求已取消或超时，请重新读取" + label + "后核实"
		}
		writeError(w, http.StatusConflict, message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": s.publicJob(updated)})
}
