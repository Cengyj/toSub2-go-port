package inventoryremote

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
)

// The 2.24.1 scheduler combines performance and AI-operations pauses at
// admission. The admin list's schedulable flag represents only the account
// row. Both control reads below use the saved management connection.
func (s *subTarget) checkRuntimePauses(ctx context.Context, records []Record, indices []int) error {
	if len(indices) == 0 {
		return nil
	}
	policy, err := s.controlData(ctx, http.MethodGet, "/api/v1/admin/ops/ai/policy", nil)
	if err != nil {
		return err
	}
	scopes, ok := policy["accounts"].([]any)
	if !ok {
		return ErrIncomplete
	}
	managed := make(map[int64]bool, len(scopes))
	for _, scope := range scopes {
		id, ok := positiveInt(mapping(scope)["account_id"])
		if !ok || managed[id] {
			return ErrIncomplete
		}
		managed[id] = true
	}
	for batch := range slices.Chunk(indices, 100) {
		ids := make([]int64, len(batch))
		for j, index := range batch {
			ids[j], _ = strconv.ParseInt(records[index].RemoteID, 10, 64)
		}
		body, _ := json.Marshal(map[string][]int64{"account_ids": ids})
		// POST /performance reads current pause metadata and performance
		// display data. The server may populate its own display cache.
		data, err := s.controlData(ctx, http.MethodPost, "/api/v1/admin/accounts/performance", body)
		if err != nil {
			return err
		}
		if len(data) != len(ids) {
			return ErrIncomplete
		}
		for j, index := range batch {
			r := &records[index]
			entry := mapping(data[r.RemoteID])
			id, found := positiveInt(entry["account_id"])
			paused, ok := entry["paused"].(bool)
			if !found || id != ids[j] || !ok {
				return ErrIncomplete
			}
			switch {
			case paused:
				r.State, r.Reason = Disabled, "remote_performance_paused"
			case managed[id]:
				// Outstanding AI-owned pauses prevent target policy scope
				// changes. Only records outside that scope are proven clear;
				// the actions endpoint is capped and cannot prove absence.
				r.State, r.Reason = Unknown, "ai_scheduling_pause_unconfirmed"
			}
		}
	}
	return nil
}

func (s *subTarget) controlData(ctx context.Context, method, path string, body []byte) (map[string]any, error) {
	b, status, err := s.request(ctx, method, path, body, false, 2<<20)
	if err != nil {
		return nil, err
	}
	e, err := object(b)
	data := mapping(e["data"])
	if err != nil || status != http.StatusOK || e["code"] != json.Number("0") || data == nil {
		return nil, ErrIncomplete
	}
	return data, nil
}
