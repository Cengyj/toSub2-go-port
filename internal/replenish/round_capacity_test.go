package replenish

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestCPARoundReservesSavedButUnlistedCreations(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		count, total               int
		review, external, disabled bool
		sameQuota                  bool
		wantCode                   string
		wantLists, wantProbes      int
	}{
		{name: "total after creation", count: 3, total: 1, wantCode: "total_limit", wantLists: 3},
		{name: "count at review", count: 2, total: 5, review: true, external: true, wantCode: "gap_rechecked", wantLists: 5, wantProbes: 1},
		{name: "count at preflight", count: 2, total: 5, external: true, wantCode: "gap_rechecked", wantLists: 4, wantProbes: 1},
		{name: "total at review", count: 3, total: 2, review: true, external: true, disabled: true, wantCode: "total_limit", wantLists: 5},
		{name: "total at preflight", count: 3, total: 2, external: true, disabled: true, wantCode: "total_limit", wantLists: 4},
		{name: "same quota at review", count: 2, total: 5, review: true, sameQuota: true, wantCode: "saved_waiting_quota_reading", wantLists: 5, wantProbes: 4},
		{name: "same quota at preflight", count: 2, total: 5, sameQuota: true, wantCode: "saved_waiting_quota_reading", wantLists: 4, wantProbes: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			x.add(t, 3, true)
			x.p.TargetCount, x.p.TotalLimit, x.p.RoundLimit = tc.count, tc.total, 3
			x.p.QuotaEnabled = tc.sameQuota
			x.p.PreUploadReview = PreUploadReview{Enabled: tc.review, Count: 1, IntervalSeconds: 1}
			var err error
			x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
			if err != nil {
				t.Fatal(err)
			}

			const credentials = "/v8/management/credentials"
			var lists, afterSave, probes, creates, deletes int
			quotaDate := time.Now().UTC().Format(http.TimeFormat)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET " + credentials:
					lists++
					rows := []map[string]any{}
					if creates > 0 {
						afterSave++
					}
					// The first create remains absent throughout. Only a separate
					// account appears between the post-save read and the next check.
					// The quota owner has the same upstream snapshot throughout.
					// A transient omission right after save briefly leaves the count low.
					if tc.external && afterSave >= 2 || tc.sameQuota && afterSave != 1 {
						rows = append(rows, map[string]any{"name": "unrelated.json", "auth_index": "external",
							"type": "codex", "provider": "codex", "account_type": "oauth", "status": "active",
							"disabled": tc.disabled, "unavailable": false, "email": "external@example.invalid",
							"id_token": map[string]string{"chatgpt_account_id": "external-workspace"}})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": len(rows), "has_more": false, "observed_at": time.Now().UTC(), "files": rows})
				case "POST /v8/management/requests/api-call":
					probes++
					body := `{"user_id":"external-user","account_id":"external-workspace","email":"external@example.invalid","plan_type":"plus","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"limit_window_seconds":18000,"used_percent":90},"secondary_window":{"limit_window_seconds":604800,"used_percent":90}}}`
					_ = json.NewEncoder(w).Encode(map[string]any{"status_code": 200, "body": body, "header": map[string][]string{"Date": {quotaDate}}})
				case "GET " + credentials + "/download":
					w.WriteHeader(http.StatusNotFound)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "file not found"})
				case "POST " + credentials:
					creates++
					_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
				default:
					if r.Method == http.MethodDelete {
						deletes++
					}
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer target.Close()
			x.c.BaseURL = target.URL
			x.c.Adapter, err = remote.NewCPA(cpa.Config{BaseURL: target.URL, APIKey: "fixture-cpa"})
			if err != nil {
				t.Fatal(err)
			}
			run := x.act(t, "execute")
			if creates != 1 || deletes != 0 || lists != tc.wantLists || probes != tc.wantProbes || run.Code != tc.wantCode || run.Accepted != 1 || run.Dispatched != 1 {
				t.Fatalf("creates=%d deletes=%d lists=%d quota reads=%d accepted=%d dispatched=%d code=%s", creates, deletes, lists, probes, run.Accepted, run.Dispatched, run.Code)
			}
		})
	}
}
