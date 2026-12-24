package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tosub2-go-port/internal/replenish"
)

func TestRunHistoryHTTPAbandonedRead(t *testing.T) {
	s := localReadConsole(t, 4, 0)
	for _, route := range []string{historyReadPath, "/api/inventory/targets/sub2api"} {
		for _, conditional := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, route, nil)
			if conditional {
				r.Header.Set("X-Inventory-Validate", "1")
			}
			cancel()
			w := httptest.NewRecorder()
			s.inventoryAPI(w, r)
			if w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
				t.Errorf("abandoned %s conditional=%t produced %d bytes, status %d", r.URL.Path, conditional, w.Body.Len(), w.Code)
			}
		}
	}
}

func TestRunHistoryHTTPReadContract(t *testing.T) {
	for _, tc := range []struct {
		name, query, target, id   string
		page, size, status, calls int
		fail                      error
	}{
		{"default", "", "", "", 1, 25, 200, 1, nil},
		{"detail", "?target=cpa&operationId=sample-run&page=2&pageSize=15", "cpa", "sample-run", 2, 15, 200, 1, nil},
		{"high", "?page=1000000&pageSize=100", "", "", 1000000, 100, 200, 1, nil},
		{"low", "?page=0", "", "", 0, 0, 400, 0, nil},
		{"over-limit", "?pageSize=101", "", "", 0, 0, 400, 0, nil},
		{"invalid", "?page=bad", "", "", 0, 0, 400, 0, nil},
		{"policy", "?target=unsupported", "unsupported", "", 1, 25, 400, 1, replenish.ErrPolicy},
		{"storage", "", "", "", 1, 25, 503, 1, replenish.ErrStorage},
		{"cancel-during", "", "", "", 1, 25, 0, 1, context.Canceled},
		{"cancel-before", "", "", "", 0, 0, 0, 0, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.name == "cancel-before" {
				cancel()
			}
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/inventory/runs"+tc.query, nil)
			w := httptest.NewRecorder()
			calls := 0
			sendRunHistory(w, r, func(got context.Context, target, id string, page, size int, filter replenish.RunActivity) ([]replenish.Run, int, error) {
				calls++
				if got != ctx || filter != 0 || target != tc.target || id != tc.id || page != tc.page || size != tc.size {
					t.Fatal("read contract changed")
				}
				if tc.fail == context.Canceled {
					cancel()
				}
				// A partial response and its count must not escape on error.
				if tc.fail != nil {
					return []replenish.Run{{OperationID: "partial"}}, 99, tc.fail
				}
				return []replenish.Run{}, 0, nil
			})
			if calls != tc.calls || tc.status != 0 && w.Code != tc.status || tc.status == 0 && w.Body.Len() != 0 || strings.Contains(w.Body.String(), "partial") {
				t.Fatal("unexpected calls or response", calls, w.Code, w.Body.Len())
			}
			if tc.status == 200 && w.Body.String() != "{\"items\":[],\"total\":0}\n" {
				t.Fatal("empty list wire compatibility")
			}
		})
	}
}
