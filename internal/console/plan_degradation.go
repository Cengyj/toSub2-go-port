package console

import (
	"net/http"
	"strings"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
)

// Both the selected and the desired label must be explicit. A missing value
// cannot be interpreted as a request to clear a label.
type accountPlanDegradationRequest struct {
	PlanDegraded *bool `json:"planDegraded"`
	Account      struct {
		accountIdentityRequest
		PlanDegraded *bool `json:"planDegraded"`
	} `json:"account"`
}

func (body *accountPlanDegradationRequest) UnmarshalJSON(data []byte) error {
	type plain accountPlanDegradationRequest
	return unmarshalDisplayEdit(data, (*plain)(body))
}

func (s *Server) setAccountPlanDegradation(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	var body accountPlanDegradationRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	account := body.Account
	if body.PlanDegraded == nil || !safePathID(account.ID) || strings.TrimSpace(account.Email) == "" || account.CreatedAt == nil || account.PlanDegraded == nil {
		writeError(w, http.StatusBadRequest, "请核对账号身份和修改前后的降智标记")
		return
	}
	expected := jobs.PlanDegradationSelection{
		ID: account.ID, Email: account.Email, CreatedAt: *account.CreatedAt, PlanDegraded: *account.PlanDegraded,
	}
	updated, err := s.jobs.SetPlanDegradedChecked(r.Context(), id, *body.PlanDegraded, expected)
	s.writeAccountDisplayEdit(w, updated, err, "降智标记", jobs.ErrPlanDegradationChanged)
}

type inventoryPlanDegradationRequest struct {
	PlanDegraded *bool `json:"planDegraded"`
	Revision     int64 `json:"revision"`
	Generation   int64 `json:"generation"`
}

func (body *inventoryPlanDegradationRequest) UnmarshalJSON(data []byte) error {
	type plain inventoryPlanDegradationRequest
	return unmarshalDisplayEdit(data, (*plain)(body))
}

func (s *Server) setInventoryPlanDegradation(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	var body inventoryPlanDegradationRequest
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.PlanDegraded == nil || body.Revision < 1 || body.Generation < 1 {
		s.inventoryMetadataError(w, id, inventory.ErrInvalid)
		return
	}
	if s.inventory == nil {
		s.inventoryMetadataError(w, id, inventory.ErrUnavailable)
		return
	}
	updated, err := s.inventory.SetPlanDegraded(r.Context(), id, body.Revision, body.Generation, *body.PlanDegraded)
	if err != nil {
		s.inventoryMetadataError(w, id, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": s.publicCredential(updated)})
}
