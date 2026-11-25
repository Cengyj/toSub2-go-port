package sub2api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestOAuthAccountReadersFilterEveryPage(t *testing.T) {
	for _, tc := range []struct {
		reader, status string
		wantIDs        []int
	}{
		{"inventory", "", []int{101, 102, 103}},
		{"all", "", []int{101, 102, 103}},
		{"monitor", "", []int{101, 102, 103}},
		{"monitor-errors", "error", []int{103}},
	} {
		t.Run(tc.reader, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := int(calls.Add(1))
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || q.Get("platform") != "openai" ||
					q.Get("type") != "oauth" || q.Get("status") != tc.status || q.Get("page") != strconv.Itoa(page) ||
					q.Get("page_size") != "100" || q.Has("group_id") || page > 2 {
					t.Errorf("unexpected OAuth request %s %s", r.Method, r.URL.RequestURI())
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				// Simulate an endpoint returning a complete broader list. The
				// first hundred records are visibly excluded, so page two still
				// has to be read using the raw total, even for an error filter.
				items := []map[string]any{}
				for id := (page-1)*100 + 1; id <= min(page*100, 104); id++ {
					row := map[string]any{"id": id, "platform": "openai", "type": "apikey", "status": "error", "group_ids": []int{7}}
					switch id {
					case 101:
						row["type"], row["status"] = "oauth", "active"
					case 102:
						row["type"], row["group_ids"] = "oauth", []int{8}
					case 103:
						row["type"] = "oauth"
					case 104:
						row["platform"], row["type"] = "anthropic", "oauth"
					}
					items = append(items, row)
				}
				writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{"items": items, "total": 104, "page": page, "page_size": 100}})
			}))
			defer server.Close()
			client := New(Config{BaseURL: server.URL, APIKey: testScopedKey})
			var rows []map[string]any
			var err error
			switch tc.reader {
			case "inventory":
				rows, err = client.InventoryOAuthAccounts(t.Context())
			case "all":
				var value any
				value, err = client.Accounts(t.Context())
				rows, _ = value.([]map[string]any)
			case "monitor":
				rows, err = client.OpenAIAccounts(t.Context())
			case "monitor-errors":
				rows, err = client.ErrorAccounts(t.Context(), []int{7})
			}
			var got []int
			for _, row := range rows {
				got = append(got, int(intValue(row["id"])))
			}
			if err != nil || calls.Load() != 2 || !slices.Equal(got, tc.wantIDs) {
				t.Fatalf("got IDs %v over %d pages, err %v", got, calls.Load(), err)
			}
		})
	}
}

func TestOAuthAccountReadersRequireCompleteTypedRows(t *testing.T) {
	for _, bad := range []string{"missing_type", "missing_platform", "non_string_type", "duplicate_foreign_id", "inconsistent_raw_total"} {
		t.Run(bad, func(t *testing.T) {
			oauth := map[string]any{"id": 1, "platform": "openai", "type": "oauth"}
			other := map[string]any{"id": 2, "platform": "openai", "type": "apikey"}
			total := 2
			switch bad {
			case "missing_type":
				delete(other, "type")
			case "missing_platform":
				delete(oauth, "platform")
			case "non_string_type":
				other["type"] = []string{"apikey"}
			case "duplicate_foreign_id":
				other["id"] = 1
			case "inconsistent_raw_total":
				total = 3
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{oauth, other}, "total": total, "page": 1, "page_size": 100}})
			}))
			defer server.Close()
			rows, err := New(Config{BaseURL: server.URL, APIKey: testScopedKey}).InventoryOAuthAccounts(t.Context())
			if err == nil || rows != nil {
				t.Fatal("exposed incomplete OAuth list", rows, err)
			}
		})
	}
}
