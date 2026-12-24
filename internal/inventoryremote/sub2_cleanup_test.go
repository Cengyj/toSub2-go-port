package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func cleanupErrorRow(status int) map[string]any {
	row := subRow(2)
	row["status"] = "error"
	row["error_message"] = map[int]string{401: "Token revoked (401):", 402: "Payment required (402):", 403: "Access forbidden (403):", 429: "Custom error code 429: "}[status] + " synthetic-account-secret"
	if status == 429 {
		now := time.Now().UTC()
		row["error_message"] = ""
		for key, v := range sub2ExhaustedFields(now.Add(-time.Minute), now.Add(time.Hour), "codex_5h_") {
			row[key] = v
		}
	}
	return row
}

func TestSub2CleanupAccountStatusEvidence(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(time.Minute).Format(time.RFC3339Nano)
	past := now.Add(-time.Minute).Format(time.RFC3339Nano)
	tests := []struct {
		name   string
		status int
		fields map[string]any
	}{
		{"error401", 401, map[string]any{"status": "error", "error_message": "Token revoked (401): synthetic-account-secret"}},
		{"error402", 402, map[string]any{"status": "error", "error_message": "Workspace deactivated (402): synthetic-account-secret"}},
		{"error403", 403, map[string]any{"status": "error", "error_message": "Access forbidden (403): synthetic-account-secret"}},
		{"error429", 429, map[string]any{"status": "error", "error_message": "Custom error code 429: synthetic-account-secret"}},
		{"cooldown401", 401, map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": "OAuth 401: synthetic-account-secret"}},
		{"cooldown403", 403, map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": "OpenAI 403 temporary cooldown (1/3): Access forbidden (403): synthetic-account-secret"}},
		{"active429", 429, map[string]any{"rate_limited_at": past, "rate_limit_reset_at": future}},
		{"opaque error", 0, map[string]any{"status": "error", "error_message": "failed request 401 synthetic-account-secret"}},
		{"ordinary active stale error", 0, map[string]any{"error_message": "Token revoked (401): synthetic-account-secret"}},
		{"expired401", 0, map[string]any{"temp_unschedulable_until": past, "temp_unschedulable_reason": "OAuth 401: synthetic-account-secret"}},
		{"expired429", 0, map[string]any{"rate_limited_at": past, "rate_limit_reset_at": past}},
		{"future429 sample", 0, map[string]any{"rate_limited_at": future, "rate_limit_reset_at": now.Add(2 * time.Minute).Format(time.RFC3339Nano)}},
		{"unsupported generic status field", 0, map[string]any{"status_code": 401}},
		{"reason unrelated", 0, map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": "HTTP429 mentions OAuth 401: synthetic-account-secret"}},
		{"model rule", 0, map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": `{"status_code":403,"scope":"model"}`}},
		{"duplicate rule keys", 0, map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": `{"status_code":500,"status_code":403,"scope":"account"}`}},
	}
	for _, status := range []int{401, 402, 403, 429} {
		tests = append(tests, struct {
			name   string
			status int
			fields map[string]any
		}{
			"account rule" + strconv.Itoa(status), status, map[string]any{"temp_unschedulable_until": future, "temp_unschedulable_reason": `{"status_code":` + strconv.Itoa(status) + `,"scope":"account","error_message":"synthetic-account-secret"}`},
		})
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			row := subRow(2)
			for k, v := range tc.fields {
				row[k] = v
			}
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, []map[string]any{row}) }, 1)
			o, err := a.Observe(t.Context())
			if err != nil || len(o.Records) != 1 {
				t.Fatal(o, err)
			}
			got := o.Records[0]
			if got.UpstreamStatus != tc.status || Sub2CleanupEligible(got, time.Now()) != (tc.status != 0 && tc.status != 429) {
				t.Fatal("wrong cleanup evidence", got)
			}
			if (tc.status == 0 || tc.status == 429) && (got.CleanupProof != "" || !got.ProofAt.IsZero()) {
				t.Fatal("unknown error became proof", got)
			}
			raw, _ := json.Marshal(got)
			if strings.Contains(string(raw), "synthetic-account-secret") {
				t.Fatal("remote text persisted")
			}
		})
	}
}

func TestSub2CleanupDeletesOnlyReconfirmedAccount(t *testing.T) {
	for _, status := range []int{401, 402, 403, 429} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var reads, deletes, guards atomic.Int32
			row := cleanupErrorRow(status)
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					reads.Add(1)
					subPage(t, w, r, []map[string]any{row})
					return
				}
				if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/admin/accounts/2" || guards.Load() != 1 {
					t.Error("wrong deletion request", r.Method, r.URL.Path)
				}
				deletes.Add(1)
				sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 2, "status": "error"}})
			}, 1)
			o, err := a.Observe(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = a.Delete(WithBeforeSend(t.Context(), func() error {
				guards.Add(1)
				if reads.Load() != 2 {
					t.Error("guard ran before readback")
				}
				return nil
			}), o.Records[0])
			if err != nil || deletes.Load() != 1 || reads.Load() != 2 || guards.Load() != 1 {
				t.Fatal("deletion", err, deletes.Load(), reads.Load(), guards.Load())
			}
		})
	}
}

func TestSub2CleanupIgnoresUnrelatedAccountUpdateTime(t *testing.T) {
	row := cleanupErrorRow(401)
	row["created_at"] = time.Now().Add(-time.Hour).Format(time.RFC3339Nano)
	var reads, deletes atomic.Int32
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			// Upstream quota/probe writes also update this timestamp. They
			// do not change the account, scheduling settings or its 401.
			row["updated_at"] = time.Now().Add(time.Duration(reads.Add(1)) * time.Second).Format(time.RFC3339Nano)
			subPage(t, w, r, []map[string]any{row})
			return
		}
		deletes.Add(1)
		sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"id": 2, "status": "error"}})
	}, 1)
	o, err := a.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Delete(t.Context(), o.Records[0]); err != nil || deletes.Load() != 1 || reads.Load() != 2 {
		t.Fatal("unrelated account update blocked confirmed 401 cleanup", err, deletes.Load())
	}
}

func TestSub2CleanupDistinguishesOmittedAndRestrictedFields(t *testing.T) {
	for _, tc := range []struct {
		name, status, want string
		full               bool
	}{
		{"full healthy omits empty diagnostics", "active", "no_match", true},
		{"restricted hides diagnostics", "active", "unavailable", false},
		{"full error without a code", "error", "unavailable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := subRow(2)
			row["status"] = tc.status
			if tc.full {
				row["current_concurrency"] = 0
				row["created_at"] = time.Now().Add(-time.Hour).Format(time.RFC3339)
			}
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, []map[string]any{row}) }, 1)
			o, err := a.Observe(t.Context())
			if err != nil || len(o.Records) != 1 {
				t.Fatal(o, err)
			}
			if got := o.Records[0]; got.CleanupStatus != tc.want || Sub2CleanupEligible(got, time.Now()) {
				t.Fatal("wrong diagnostic availability", got)
			}
		})
	}
}

func TestSub2CleanupPreflightFencesChangesAndManagerErrors(t *testing.T) {
	for _, name := range []string{"healed", "different error", "replaced", "missing", "moved", "binding changed", "settings changed", "manager401", "manager403", "manager429", "stale selection", "cancelled fence"} {
		t.Run(name, func(t *testing.T) {
			var reads, deletes, guards atomic.Int32
			row := cleanupErrorRow(401)
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					deletes.Add(1)
					t.Error("unexpected delete")
					return
				}
				if reads.Add(1) > 1 {
					switch name {
					case "healed":
						row["status"] = "active"
					case "different error":
						row["error_message"] = "Payment required (402): changed"
					case "replaced":
						row["created_at"] = time.Now().Format(time.RFC3339Nano)
					case "missing":
						subPage(t, w, r, nil)
						return
					case "moved":
						row["group_ids"] = []int{2}
					case "binding changed":
						row["notes"] = bindingPrefix + strings.Repeat("a", 64)
					case "settings changed":
						row["priority"] = 60
					case "manager401":
						w.WriteHeader(401)
						return
					case "manager403":
						w.WriteHeader(403)
						return
					case "manager429":
						w.WriteHeader(429)
						return
					}
				}
				subPage(t, w, r, []map[string]any{row})
			}, 1)
			o, err := a.Observe(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			selected := o.Records[0]
			if name == "stale selection" {
				selected.ProofAt = time.Now().Add(-11 * time.Minute)
			}
			fenceError := errors.New("local gate closed")
			err = a.Delete(WithBeforeSend(t.Context(), func() error { guards.Add(1); return fenceError }), selected)
			if err == nil || !errors.Is(err, ErrUnsent) || deletes.Load() != 0 {
				t.Fatal("preflight allowed send", err, deletes.Load())
			}
			if name == "cancelled fence" {
				if guards.Load() != 1 || !errors.Is(err, fenceError) {
					t.Fatal("missing final fence", err)
				}
			} else if guards.Load() != 0 {
				t.Fatal("send intent before failed preflight")
			}
			if name == "manager401" && !errors.Is(err, ErrManagementUnauthorized) {
				t.Fatal("manager401 misclassified", err)
			}
			if name == "manager403" && !errors.Is(err, ErrManagementForbidden) {
				t.Fatal("manager403 misclassified", err)
			}
		})
	}
}

func TestSub2FullAndScopedDeletionReceipts(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"full", `{"code":0,"data":{"message":"Account deleted successfully"}}`, true},
		{"scoped", `{"code":0,"data":{"id":7,"status":"error"}}`, true},
		{"active", `{"code":0,"message":"success","data":{"id":7,"status":"active","deleted":true}}`, true},
		{"inactive", `{"code":0,"data":{"id":7,"status":"inactive"}}`, true},
		{"disabled", `{"code":0,"data":{"id":7,"status":"disabled"}}`, true},
		{"expired", `{"code":0,"data":{"id":7,"status":"expired"}}`, true},
		{"account error is not a refusal", `{"code":0,"success":true,"error":null,"data":{"id":7,"status":"error","error_message":"synthetic account diagnostic"}}`, true},
		{"settled despite account error", `{"code":0,"status":"success","pending":false,"data":{"id":7,"status":"error","error_message":"failed","pending":false}}`, true},
		{"deleted full", `{"code":0,"status":"deleted","data":{"message":"Account deleted successfully"}}`, true},
		{"completed full", `{"code":0,"status":"completed","data":{"message":"Account deleted successfully"}}`, true},
		{"succeeded scoped", `{"code":0,"status":"succeeded","data":{"id":7,"status":"disabled"}}`, true},
		{"ok scoped", `{"code":0,"status":" OK ","data":{"id":7,"status":"active"}}`, true},
		{"processing scoped", `{"code":0,"status":"processing","data":{"id":7,"status":"active"}}`, false},
		{"queued full", `{"code":0,"status":"queued","data":{"message":"Account deleted successfully"}}`, false},
		{"in progress despite success flag", `{"code":0,"status":"in_progress","success":true,"data":{"id":7,"status":"error"}}`, false},
		{"accepted full", `{"code":0,"status":"accepted","data":{"message":"Account deleted successfully"}}`, false},
		{"null operation status", `{"code":0,"status":null,"data":{"id":7,"status":"disabled"}}`, false},
		{"numeric operation status", `{"code":0,"status":200,"data":{"message":"Account deleted successfully"}}`, false},
		{"empty operation status", `{"code":0,"status":" ","data":{"id":7,"status":"active"}}`, false},
		{"account status in envelope", `{"code":0,"status":"active","data":{"id":7,"status":"active"}}`, false},
		{"pending full", `{"code":0,"pending":true,"data":{"message":"Account deleted successfully"}}`, false},
		{"pending scoped", `{"code":0,"data":{"id":7,"status":"error","pending":true}}`, false},
		{"failed full status", `{"code":0,"status":"failed","data":{"message":"Account deleted successfully"}}`, false},
		{"failed scoped status", `{"code":0,"status":"failed","data":{"id":7,"status":"error"}}`, false},
		{"outer error status", `{"code":0,"status":"error","data":{"id":7,"status":"error"}}`, false},
		{"pending status", `{"code":0,"status":"pending","data":{"id":7,"status":"active"}}`, false},
		{"nested failure flag", `{"code":0,"data":{"id":7,"status":"error","failed":true}}`, false},
		{"outer rejection flag", `{"code":0,"rejected":true,"data":{"id":7,"status":"active"}}`, false},
		{"blank status", `{"code":0,"data":{"id":7,"status":"  "}}`, false},
		{"unrecognized status", `{"code":0,"data":{"id":7,"status":"failed"}}`, false},
		{"unknown delivery", `{"code":0,"outcome":"unknown","data":{"id":7,"status":"active"}}`, false},
		{"contradictory full", `{"code":0,"ok":false,"data":{"message":"Account deleted successfully"}}`, false},
		{"contradictory scoped", `{"code":0,"data":{"id":7,"status":"active","deleted":false}}`, false},
		{"scoped failure", `{"code":0,"data":{"id":7,"status":"active","success":false}}`, false},
		{"explicit error", `{"code":0,"error":"synthetic failure","data":{"id":7,"status":"error"}}`, false},
		{"uncertain", `{"code":0,"data":{"id":7,"status":"error","uncertain":true}}`, false},
		{"invalid flag", `{"code":0,"data":{"id":7,"status":"error","deleted":null}}`, false},
		{"wrong account", `{"code":0,"data":{"id":8,"status":"error"}}`, false},
		{"ambiguous message", `{"code":0,"data":{"message":"ok"}}`, false},
		{"failure code", `{"code":1,"data":{"message":"Account deleted successfully"}}`, false},
		{"conflicting receipt", `{"code":0,"data":{"id":8,"message":"Account deleted successfully"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sends atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/admin/accounts/7" {
					t.Error("unexpected request")
					return
				}
				sends.Add(1)
				_, _ = w.Write([]byte(tc.body))
			})
			deleter := a.(interface {
				DeleteAccount(context.Context, string) error
			})
			err := deleter.DeleteAccount(t.Context(), "7")
			if sends.Load() != 1 || (err == nil) != tc.ok || !tc.ok && (!errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, ErrUnsent) || errors.Is(err, ErrRejected)) {
				t.Fatalf("delete requests=%d, error=%v", sends.Load(), err)
			}
		})
	}
}

func TestSub2CleanupChecksClientOnMaskedRemoteRow(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		row := cleanupErrorRow(401)
		creds := syntheticAccount(2)["credentials"].(map[string]any)
		creds["access_token"] = "head.******.tail"
		if foreign {
			creds["client_id"] = "foreign-client"
		}
		row["credentials"] = creds
		o, err := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, []map[string]any{row}) }, 1).Observe(t.Context())
		if err != nil || len(o.Records) != 1 {
			t.Fatal("failed local observation", err)
		}
		if Sub2CleanupEligible(o.Records[0], time.Now()) == foreign {
			t.Fatalf("masked remote token changed 401 eligibility, foreign=%v", foreign)
		}
	}
}

func TestNoCleanupOnForeignClient(t *testing.T) {
	for _, status := range []int{401, 402, 403, 429} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			row := cleanupErrorRow(status)
			row["credentials"].(map[string]any)["client_id"] = "foreign-client"
			o, err := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, []map[string]any{row}) }, 1).Observe(t.Context())
			if err != nil || len(o.Records) != 1 {
				t.Fatal("failed local observation", err)
			}
			if got := o.Records[0]; Sub2CleanupEligible(got, time.Now()) || got.CleanupProof != "" {
				t.Fatal("unrelated OAuth grant can be deleted")
			}
		})
	}
}
