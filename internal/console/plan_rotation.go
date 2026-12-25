package console

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"tosub2-go-port/internal/accountexpiry"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
)

// Rotation is a local reminder. Its only connection to expiration is the
// accepted date syntax, including timezone and daylight-saving checks.
type rotationInput struct {
	RotationAt *string         `json:"rotationAt"`
	TimeZone   json.RawMessage `json:"timeZone"`
}

// Go's RFC3339 fallback parser accepts offsets such as +24:00 and +08:60.
// Check both the submitted instant and the original selection before either
// can be normalized to a different date or time.
var rotationOffset = regexp.MustCompile(`[+-]([0-9]{2}):([0-9]{2})$`)

func validRotationOffset(value string) bool {
	parts := rotationOffset.FindStringSubmatch(strings.TrimSpace(value))
	return parts == nil || parts[1] <= "23" && parts[2] <= "59"
}

func (input rotationInput) parse(w http.ResponseWriter) (*time.Time, bool) {
	if input.RotationAt == nil {
		writeError(w, http.StatusBadRequest, "请填写轮转时间，切换为长效时请传入空字符串")
		return nil, false
	}
	var zone string
	if input.TimeZone != nil && (string(input.TimeZone) == "null" || json.Unmarshal(input.TimeZone, &zone) != nil) {
		writeError(w, http.StatusBadRequest, "轮转时间的时区无效")
		return nil, false
	}
	if *input.RotationAt == "" {
		return nil, true
	}
	if !validRotationOffset(*input.RotationAt) {
		writeError(w, http.StatusBadRequest, "轮转时间的时区偏移无效")
		return nil, false
	}
	value, err := accountexpiry.ParseManual(*input.RotationAt, zone, time.Now())
	if err != nil {
		writeError(w, http.StatusBadRequest, strings.ReplaceAll(err.Error(), "到期时间", "轮转时间"))
		return nil, false
	}
	return &value, true
}

type accountRotationRequest struct {
	rotationInput
	Account struct {
		accountIdentityRequest
		RotationAt *string `json:"rotationAt"`
	} `json:"account"`
}

func (body *accountRotationRequest) UnmarshalJSON(data []byte) error {
	type plain accountRotationRequest
	return unmarshalDisplayEdit(data, (*plain)(body))
}

func (s *Server) setAccountRotation(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	var body accountRotationRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	account := body.Account
	if !safePathID(account.ID) || strings.TrimSpace(account.Email) == "" || account.CreatedAt == nil || account.RotationAt == nil {
		writeError(w, http.StatusBadRequest, "请核对账号身份和原轮转时间后重新提交")
		return
	}
	previous, err := jobs.NormalizeExpiry(*account.RotationAt)
	if err != nil || !validRotationOffset(*account.RotationAt) || previous == "" && *account.RotationAt != "" {
		writeError(w, http.StatusBadRequest, "原轮转时间无效")
		return
	}
	rotation, ok := body.parse(w)
	if !ok {
		return
	}
	expected := jobs.RotationSelection{
		ID: account.ID, Email: account.Email, CreatedAt: *account.CreatedAt, RotationAt: previous,
	}
	updated, err := s.jobs.SetRotationChecked(r.Context(), id, rotation, expected)
	s.writeAccountDisplayEdit(w, updated, err, "轮转时间", jobs.ErrRotationChanged)
}

type inventoryRotationRequest struct {
	rotationInput
	Revision   int64 `json:"revision"`
	Generation int64 `json:"generation"`
}

func (body *inventoryRotationRequest) UnmarshalJSON(data []byte) error {
	type plain inventoryRotationRequest
	return unmarshalDisplayEdit(data, (*plain)(body))
}

func (s *Server) setInventoryRotation(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	var body inventoryRotationRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Revision < 1 || body.Generation < 1 {
		s.inventoryMetadataError(w, id, inventory.ErrInvalid)
		return
	}
	if s.inventory == nil {
		s.inventoryMetadataError(w, id, inventory.ErrUnavailable)
		return
	}
	rotation, ok := body.parse(w)
	if !ok {
		return
	}
	updated, err := s.inventory.SetRotation(r.Context(), id, body.Revision, body.Generation, rotation)
	if err != nil {
		s.inventoryMetadataError(w, id, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": s.publicCredential(updated)})
}
