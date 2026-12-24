package console

import (
	"context"
	"net/http"
	"net/url"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/replenish"
)

// All three history projections accept the same optional discriminator.
// Reject duplicates and malformed escapes rather than silently widening a
// filtered request to the complete history.
func historyActivity(q url.Values) (replenish.RunActivity, bool) {
	if len(q["activity"]) > 1 {
		return 0, false
	}
	switch q.Get("activity") {
	case "":
		return 0, true
	case "any":
		return replenish.ActivityAny, true
	case "cleanup":
		return replenish.ActivityCleanup, true
	case "replenish":
		return replenish.ActivityReplenish, true
	case "relogin":
		return replenish.ActivityRelogin, true
	case "other":
		return replenish.ActivityOther, true
	}
	return 0, false
}

// This GET has no dependency on a scheduler, repository, or write command.
// A canceled read has no persistence outcome to report to the client.
func sendRunHistory(w http.ResponseWriter, r *http.Request, read func(context.Context, string, string, int, int, replenish.RunActivity) ([]replenish.Run, int, error)) {
	ctx := r.Context()
	if ctx.Err() != nil {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	filter, valid := historyActivity(q)
	page, size, ok := inventoryPage(q)
	if err != nil || !ok || !valid {
		inventoryError(w, inventory.ErrInvalid)
		return
	}
	rows, total, err := read(ctx, q.Get("target"), q.Get("operationId"), page, size, filter)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		inventoryError(w, err)
		return
	}
	writeInventoryView(w, r, struct {
		Items    []replenish.Run `json:"items"`
		Total    int             `json:"total"`
		Activity string          `json:"activity,omitempty"`
	}{rows, total, q.Get("activity")})
}
