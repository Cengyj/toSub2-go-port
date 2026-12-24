package console

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"tosub2-go-port/internal/inventory"
)

// A full read fits within 6,499 bytes of unescaped IDs and separators.
const inventoryStateLimit = 100

func inventoryStateIDs(raw string) []string {
	query, err := url.ParseQuery(raw)
	if err != nil || len(query["ids"]) != 1 || len(query["token"]) > 1 {
		return nil
	}
	for key := range query {
		if key != "ids" && key != "token" {
			return nil
		}
	}
	value := query.Get("ids")
	if len(value) > 65*inventoryStateLimit-1 {
		return nil
	}
	ids := strings.SplitN(value, ",", inventoryStateLimit+1)
	if len(ids) > inventoryStateLimit {
		return nil
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !inventory.ValidItemID(id) || seen[id] {
			return nil
		}
		seen[id] = true
	}
	return ids
}

// Only the fields needed to verify a selection. No material, history,
// remote binding, target settings or inspection records are returned.
type inventoryItemState struct {
	ID                 string                 `json:"id"`
	Revision           int64                  `json:"revision"`
	Generation         int64                  `json:"generation"`
	Email              string                 `json:"email"`
	State              string                 `json:"state"`
	Actions            inventory.LocalActions `json:"actions"`
	Compatible         []string               `json:"compatible"`
	ScopedReferences   bool                   `json:"scopedReferences"`
	UseTargetSettings  bool                   `json:"useTargetSettings"`
	RemovalRequestedAt time.Time              `json:"removalRequestedAt,omitzero"`
	RemovedAt          time.Time              `json:"removedAt,omitzero"`
}

func (s *Server) inventoryItemStates(w http.ResponseWriter, r *http.Request) {
	ids := inventoryStateIDs(r.URL.RawQuery)
	if ids == nil {
		inventoryError(w, inventory.ErrInvalid)
		return
	}
	ctx := r.Context()
	rows := make([]any, len(ids))
	for i, id := range ids {
		if ctx.Err() != nil {
			return
		}
		// Each read is independent. GetState also confirms directory durability
		// for a pending or completed local removal before exposing it.
		item, err := s.inventory.GetState(ctx, id)
		if err != nil {
			code := "inventory_unavailable"
			switch {
			case errors.Is(err, inventory.ErrNotFound):
				code = "inventory_not_found"
			case errors.Is(err, inventory.ErrUncertain):
				code = "inventory_commit_uncertain"
			}
			rows[i] = map[string]string{"id": id, "readError": code}
			continue
		}
		rows[i] = inventoryItemState{
			ID: item.ID, Revision: item.Revision, Generation: item.Generation,
			Email: item.Email, State: item.State, Actions: item.Actions, Compatible: item.Compatible,
			ScopedReferences: item.ScopedReferences, UseTargetSettings: item.UseTargetSettings,
			RemovalRequestedAt: item.RemovalRequestedAt, RemovedAt: item.RemovedAt,
		}
	}
	if ctx.Err() == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": rows})
	}
}
