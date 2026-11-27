package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestManualUploadPreservesConfirmedAndUnknownOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                                                    string
		first, second                                           string
		outcome                                                 string
		status, created, updated, failed, unknown, notAttempted int
		ids                                                     []int
	}{
		{"separate-confirmed-grants", "created", "updated", "", 200, 1, 1, 0, 0, 0, []int{11, 12}},
		{"missing-item-receipt", "aggregate", "", "unknown", 502, 0, 0, 0, 1, 1, []int{}},
		{"permission-denied", "refused", "", "failed", 502, 0, 0, 1, 0, 1, []int{}},
		{"confirmed-before-ambiguous", "created", "aggregate", "partial", 502, 1, 0, 0, 1, 0, []int{11}},
		{"confirmed-before-refusal", "updated", "refused", "partial", 502, 0, 1, 1, 0, 0, []int{11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, updatedID atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if serveActiveScopedAccount(w, r, int(updatedID.Load())) {
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
					t.Error("unexpected upload request", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				n := writes.Add(1)
				action := tc.first
				if n == 2 {
					action = tc.second
				}
				switch action {
				case "created", "updated":
					if action == "updated" {
						updatedID.Store(10 + n)
					}
					writeScopedReceipt(w, action, 10+int(n))
				case "aggregate":
					_, _ = w.Write([]byte(`{"code":0,"data":{"created":1,"message":"response-private-canary"}}`))
				case "refused":
					http.Error(w, "response-private-canary", http.StatusForbidden)
				default:
					t.Error("upload continued after unresolved item")
					w.WriteHeader(500)
				}
			}))
			defer remote.Close()
			s, _ := newMonitorTestServer(t)
			accounts := []any{}
			for _, email := range []string{"first@example.test", "second@example.test"} {
				accounts = append(accounts, map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{"email": email, "access_token": "grant-private-canary"}})
			}
			response := frontendRequest(s, http.MethodPost, "/api/sub2api/upload", map[string]any{"config": map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey}, "payload": map[string]any{"accounts": accounts}}, "test")
			var got struct {
				OK, Uncertain               bool
				Outcome                     string
				Selected, Uploaded, Skipped int
				Result                      struct {
					Created, Updated, Success, Failed, Unknown int
					NotAttempted                               int   `json:"not_attempted"`
					AccountIDs                                 []int `json:"account_ids"`
				}
			}
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if response.Code != tc.status || got.OK != (tc.status == 200) || tc.outcome != "" && got.Outcome != tc.outcome || got.Uncertain != (tc.unknown > 0) || got.Selected != 2 || got.Uploaded != 2 || got.Skipped != 0 {
				t.Fatalf("inconsistent upload status: %d %+v", response.Code, got)
			}
			if got.Result.Created != tc.created || got.Result.Updated != tc.updated || got.Result.Success != tc.created+tc.updated || got.Result.Failed != tc.failed || got.Result.Unknown != tc.unknown || got.Result.NotAttempted != tc.notAttempted || writes.Load() != int32(2-tc.notAttempted) || !reflect.DeepEqual(got.Result.AccountIDs, tc.ids) {
				t.Fatal("unconfirmed or skipped item was counted", got.Result, writes.Load())
			}
			if strings.Contains(response.Body.String(), "private-canary") || strings.Contains(response.Body.String(), "@example.test") || strings.Contains(response.Body.String(), fixtureScopedKey) {
				t.Fatal("upload outcome exposed credential material")
			}
		})
	}
}
