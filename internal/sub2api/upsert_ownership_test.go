package sub2api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// The target keeps its primary key after an external rename. The legacy
// mailbox gate passes, while the independent guard can protect this exact ID.
func TestUpsertFencesResolvedRemoteIDAtEveryMutation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		blockAt int
		writes  []string
		updated float64
	}{
		{"lookup", 1, nil, 0}, {"before_update", 2, nil, 0},
		{"before_clear_error", 3, []string{"PUT /api/v1/admin/accounts/12"}, 1},
		{"before_reschedule", 4, []string{"PUT /api/v1/admin/accounts/12", "POST /api/v1/admin/accounts/12/clear-error"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := uploadFixtureAccount("renamed@example.test", "fixture-old")
			row["id"], row["status"] = 12, "error"
			var writes []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					writes = append(writes, r.Method+" "+r.URL.Path)
					writeUploadFixture(t, w, map[string]any{"data": row})
					return
				}
				if r.URL.Path == "/api/v1/admin/accounts" {
					writeUploadFixture(t, w, map[string]any{"data": map[string]any{"items": []any{row}, "pages": 1, "total": 1}})
					return
				}
				if r.URL.Path != "/api/v1/admin/accounts/12" {
					t.Errorf("unexpected read %s", r.URL.Path)
				}
				writeUploadFixture(t, w, map[string]any{"data": row})
			}))
			defer server.Close()
			var calls int
			refusal := errors.New("synthetic bound resource")
			cfg := Config{BaseURL: server.URL, APIKey: "fixture-key", BeforeExistingAccountMutation: func(_ context.Context, id string) error {
				if id != "12" {
					t.Fatal("incorrect resolved resource", id)
				}
				calls++
				if calls == tc.blockAt {
					return refusal
				}
				return nil
			}}
			result, err := New(cfg).Upload(t.Context(), uploadFixturePayload(uploadFixtureAccount("renamed@example.test", "fixture-new")))
			if !errors.Is(err, refusal) || calls != tc.blockAt || !reflect.DeepEqual(tc.writes, writes) {
				t.Fatalf("guard calls=%d writes=%v error=%v", calls, writes, err)
			}
			if result != nil && result.(map[string]any)["updated"] != tc.updated {
				t.Fatal("incorrect partial receipt", result)
			}
		})
	}
}
