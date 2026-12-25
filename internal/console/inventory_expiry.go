package console

import (
	"net/http"
	"time"

	"tosub2-go-port/internal/accountexpiry"
	"tosub2-go-port/internal/inventory"
)

type inventoryExpiryRequest struct {
	Revision   *int64  `json:"revision"`
	Generation *int64  `json:"generation"`
	ExpiresAt  *string `json:"expiresAt"`
	TimeZone   string  `json:"timeZone"`
}

func (body *inventoryExpiryRequest) UnmarshalJSON(data []byte) error {
	type plain inventoryExpiryRequest
	return unmarshalDisplayEdit(data, (*plain)(body))
}

func (s *Server) setInventoryExpiry(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	var request inventoryExpiryRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Revision == nil || request.Generation == nil || *request.Revision < 1 || *request.Generation < 1 || request.ExpiresAt == nil {
		s.inventoryMetadataError(w, id, inventory.ErrInvalid)
		return
	}
	if s.inventory == nil {
		s.inventoryMetadataError(w, id, inventory.ErrUnavailable)
		return
	}
	var expires *time.Time
	if *request.ExpiresAt != "" {
		value, err := accountexpiry.ParseManual(*request.ExpiresAt, request.TimeZone, time.Now())
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		expires = &value
	}
	updated, err := s.inventory.SetManualExpiry(r.Context(), id, *request.Revision, *request.Generation, expires)
	if err != nil {
		s.inventoryMetadataError(w, id, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": s.publicCredential(updated)})
}
