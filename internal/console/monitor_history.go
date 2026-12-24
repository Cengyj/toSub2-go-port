package console

import (
	"net/http"
	"net/url"
	"time"

	"tosub2-go-port/internal/inventory"
)

// Return a fixed, non-identifying projection. Do not copy operation IDs,
// request/response contents, arbitrary error text, observations or identities.
type monitorHistoryRow struct {
	At         time.Time `json:"at"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
	Kind       string    `json:"kind"`
	Pending    int       `json:"pending"`
}

func (s *Server) monitorHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	page, size, ok := inventoryPage(q)
	filter, valid := historyActivity(q)
	target := q.Get("target")
	if err != nil || !ok || !valid || (target != "cpa" && target != "sub2api") || len(q["target"]) != 1 ||
		len(q["page"]) != 1 || len(q["pageSize"]) != 1 || len(q) != 3+len(q["activity"]) || q.Get("page") == "" || q.Get("pageSize") == "" {
		inventoryError(w, inventory.ErrInvalid)
		return
	}
	rows, total, err := s.readInventoryHistory(r.Context(), target, "", page, size, filter)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		inventoryError(w, err)
		return
	}
	items := make([]monitorHistoryRow, len(rows))
	for i, row := range rows {
		if row.At.IsZero() || row.Pending < 0 || !row.FinishedAt.IsZero() && row.FinishedAt.Before(row.At) {
			inventoryError(w, inventory.ErrUnavailable)
			return
		}
		kind := "other"
		switch row.Action {
		case "auto-maintain", "automatic", "auto-cleanup":
			kind = "automatic"
		case "observe", "preview", "cleanup-preview":
			kind = "inspection"
		case "cleanup", "execute", "delete-account", "manual-upload":
			kind = "manual"
		}
		items[i] = monitorHistoryRow{At: row.At, FinishedAt: row.FinishedAt, Kind: kind, Pending: row.Pending}
	}
	result := map[string]any{"items": items, "total": total, "target": target, "page": page, "pageSize": size}
	if filter != 0 {
		result["activity"] = q.Get("activity")
	}
	writeInventoryView(w, r, result)
}
