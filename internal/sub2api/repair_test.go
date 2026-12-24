package sub2api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func repairFixture(id int) map[string]any {
	return map[string]any{
		"id": id, "type": "oauth", "platform": "openai", "name": "display@example.invalid",
		"status": "error", "error_message": "Token revoked (401): synthetic-private-detail",
		"created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-02T00:00:00Z",
		"group_ids": []int{3, 2}, "schedulable": false, "current_concurrency": 0,
		"credentials": map[string]any{
			"email": "user@example.invalid", "client_id": protocol.DefaultCodexClientID,
			"chatgpt_account_id": "workspace", "chatgpt_user_id": "member", "plan_type": "plus",
		},
	}
}

func repairLocal() map[string]any {
	local := repairFixture(1)
	creds := local["credentials"].(map[string]any)
	creds["access_token"], creds["refresh_token"] = "synthetic-access", "synthetic-refresh"
	creds["model_mapping"], creds["base_url"] = map[string]any{"model": "model"}, "https://fixture.invalid"
	local["extra"] = map[string]any{"other": "synthetic-setting"}
	return local
}

func TestRepairIdentityAndRevision(t *testing.T) {
	remote, err := InspectRepairAccount(repairFixture(7))
	if err != nil || !remote.NeedsRelogin || remote.Email != "user@example.invalid" || remote.PlanType != "plus" || !slices.Equal(remote.GroupIDs, []int{2, 3}) {
		t.Fatal("full account could not be verified", err)
	}
	public, _ := json.Marshal(remote)
	for _, hidden := range []string{"user@example.invalid", "member", "workspace", "synthetic-private-detail", protocol.DefaultCodexClientID} {
		if strings.Contains(string(public), hidden) {
			t.Fatal("private repair evidence was serialized")
		}
	}
	local := repairLocal()
	local["credentials"] = map[string]any{"access_token": oauthMetadataFixtureJWT(t, map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": "USER@example.invalid",
		"auth": map[string]any{"chatgpt_account_id": "workspace", "chatgpt_user_id": "member"},
	})}
	if id, err := RepairIdentity(local); err != nil || id != remote.Identity {
		t.Fatal("explicit and token-bound identities differ", err)
	}
	local["extra"] = map[string]any{"chatgpt_user_id": "different-member"}
	if _, err := RepairIdentity(local); err == nil {
		t.Fatal("conflicting local claims allowed")
	}
	for _, key := range []string{"client_id", "email", "chatgpt_account_id", "chatgpt_user_id"} {
		row := repairFixture(7)
		credentials := row["credentials"].(map[string]any)
		delete(credentials, key)
		credentials["user_id"] = "member"
		row["name"] = "user@example.invalid"
		if _, err := InspectRepairAccount(row); err == nil {
			t.Fatal("missing grant evidence replaced by display metadata", key)
		}
	}
	for key, value := range map[string]any{
		"group_ids": []int{3, 3}, "parent_account_id": 2, "quota_dimension": "spark",
		"extra": map[string]any{"email": "other@example.invalid"}, "updated_at": "invalid", "id": 1.5,
	} {
		row := repairFixture(7)
		row[key] = value
		if _, err := InspectRepairAccount(row); err == nil {
			t.Fatal("unverifiable remote accepted", key)
		}
	}
	for key, value := range map[string]any{
		"id": 8, "group_ids": []int{3}, "updated_at": "2026-11-02T01:00:00Z",
		"error_message": "Unauthorized (401): another reason", "notes": "new note", "schedulable": true,
	} {
		row := repairFixture(7)
		row[key] = value
		v, err := InspectRepairAccount(row)
		if err != nil || v.Revision == remote.Revision || v.Identity != remote.Identity {
			t.Fatal("change did not invalidate original repair", key)
		}
	}
	cfg := Config{BaseURL: "https://example.invalid", APIKey: testScopedKey}
	ref := RepairBackendIdentity(cfg)
	cfg.APIKey += "different"
	if ref == RepairBackendIdentity(cfg) || strings.Contains(ref, testScopedKey) || !strings.HasPrefix(ref, "sub2api:") {
		t.Fatal("repair connection reference did not bind the key privately")
	}
}

func TestRepairAccountsOnlyConfirmed401InScope(t *testing.T) {
	var details atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("x-api-key") != testScopedKey {
			t.Error("unexpected mutation or key")
		}
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			q := r.URL.Query()
			if q.Get("status") != "error" || q.Get("platform") != "openai" || q.Get("type") != "oauth" {
				t.Error("missing OAuth error filter")
			}
			rows := []map[string]any{}
			for i := 1; i <= 12; i++ {
				rows = append(rows, repairFixture(i))
			}
			rows[1]["error_message"] = "Access forbidden (403): 401 mentioned"
			rows[2]["status"], rows[2]["temp_unschedulable_reason"] = "active", "OAuth 401: expired"
			rows[2]["temp_unschedulable_until"] = time.Now().Add(time.Hour).Format(time.RFC3339)
			rows[3]["group_ids"] = []int{5}
			delete(rows[4], "group_ids")
			rows[5]["error_message"] = "arbitrary 401"
			rows[6]["credentials"] = map[string]any{"email": "user@example.invalid", "model_mapping": map[string]string{}}
			delete(rows[6], "updated_at")
			delete(rows[6], "error_message")
			delete(rows[7], "credentials")
			rows[8]["error_message"] = "OAuth 401 (no refresh_token): expired"
			rows[9]["parent_account_id"] = 1
			rows[10]["extra"] = map[string]any{"email": "different@example.invalid"}
			delete(rows[11], "credentials")
			rows[11]["updated_at"] = "2026-11-02T00:01:00Z"
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{"items": rows, "total": len(rows), "page": 1, "page_size": 100}})
		case "/api/v1/admin/accounts/8":
			details.Add(1)
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": repairFixture(8)})
		case "/api/v1/admin/accounts/12":
			details.Add(1)
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": repairFixture(12)})
		default:
			t.Error("unexpected account lookup")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	c := New(Config{BaseURL: server.URL, APIKey: testScopedKey})
	found, err := c.RepairAccounts(t.Context(), []int{2})
	rows := found.Accounts
	if err != nil || found.Missing != 4 || len(rows) != 3 || rows[0].ID != 1 || rows[1].ID != 8 || rows[2].ID != 9 || details.Load() != 2 ||
		!slices.Equal(found.Skipped401IDs, []int64{4, 5, 10, 11, 12}) {
		t.Fatal("wrong error candidates", len(rows), found.Missing, found.Skipped401IDs, err)
	}
	found, err = c.RepairAccounts(t.Context(), nil)
	if err != nil || found.Missing != 0 || len(found.Accounts) != 1 || found.Accounts[0].ID != 5 || details.Load() != 2 ||
		!slices.Equal(found.Skipped401IDs, []int64{1, 4, 8, 9, 10, 11, 12}) {
		t.Fatal("empty selection widened scope", len(found.Accounts), found.Missing, err)
	}
}

func TestRepairAccountCredentialsOriginalIDAndOutcome(t *testing.T) {
	for _, scenario := range []string{
		"saved", "masked", "matching", "quality", "quality-after-lock", "local", "guard", "cancel", "changed", "recovered", "scope", "lookup-401",
		"outside-groups", "empty-selection", "ungrouped",
		"rejected", "unknown", "wrong-id", "wrong-identity", "wrong-groups", "wrong-access", "wrong-refresh", "wrong-id-token",
		"still-error", "readback", "temporary", "malformed", "cancel-readback", "readback-groups", "readback-token",
	} {
		t.Run(scenario, func(t *testing.T) {
			fixture := func() map[string]any {
				row := repairFixture(7)
				if scenario == "ungrouped" {
					delete(row, "group_ids")
				}
				return row
			}
			expected, err := InspectRepairAccount(fixture())
			if err != nil {
				t.Fatal(err)
			}
			var posts, gets atomic.Int32
			const path = "/api/v1/admin/accounts/7"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				row := fixture()
				creds := row["credentials"].(map[string]any)
				if r.Header.Get("x-api-key") != testScopedKey || r.URL.RawQuery != "" {
					t.Error("unexpected authentication or query")
				}
				switch r.Method + " " + r.URL.Path {
				case "GET " + path:
					if gets.Add(1) == 1 {
						switch scenario {
						case "changed":
							row["updated_at"] = "2026-11-02T00:00:01Z"
						case "recovered":
							row["status"] = "active"
						case "scope":
							row["credentials"] = map[string]any{"model_mapping": map[string]string{}}
						case "lookup-401":
							http.Error(w, "synthetic-private-detail", 401)
							return
						}
					} else {
						row["status"], row["error_message"], row["schedulable"] = "active", "", true
						switch scenario {
						case "still-error":
							row = repairFixture(7)
						case "readback":
							http.Error(w, "synthetic-private-detail", 403)
							return
						case "temporary":
							row["temp_unschedulable_reason"] = "OAuth 401: failed"
							row["temp_unschedulable_until"] = time.Now().Add(time.Hour).Format(time.RFC3339)
						case "malformed":
							row["error_message"] = true
						case "readback-groups":
							row["group_ids"] = []int{2}
						case "readback-token":
							creds["refresh_token"] = "different-refresh"
						}
					}
				case "POST " + path + "/apply-oauth-credentials":
					posts.Add(1)
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["type"] != "oauth" || len(body) != 2 {
						t.Error("unexpected settings in authorization update")
					}
					fields, _ := body["credentials"].(map[string]any)
					if fields["access_token"] != "synthetic-access" || fields["refresh_token"] != "synthetic-refresh" ||
						fields["model_mapping"] != nil || fields["base_url"] != nil || fields["chatgpt_user_id"] != "member" {
						t.Error("wrong authorization fields")
					}
					row["status"], row["error_message"] = "active", ""
					switch scenario {
					case "rejected":
						http.Error(w, "synthetic-private-detail", 403)
						return
					case "unknown":
						http.Error(w, "synthetic-private-detail", 503)
						return
					case "wrong-id":
						row["id"] = 9
					case "wrong-identity":
						creds["chatgpt_user_id"] = "someone-else"
					case "wrong-groups":
						row["group_ids"] = []int{2, 4}
					case "wrong-access":
						creds["access_token"] = "different-access"
					case "wrong-refresh":
						creds["refresh_token"] = "different-refresh"
					case "wrong-id-token":
						creds["id_token"] = "different-id"
					}
				default:
					t.Error("unexpected import, scheduling or retry operation")
					w.WriteHeader(404)
					return
				}
				if scenario == "masked" {
					creds["access_token"], creds["refresh_token"], creds["id_token"] = "head.******.tail", "[REDACTED]", "••••"
				}
				if scenario == "matching" && posts.Load() > 0 {
					creds["access_token"], creds["refresh_token"], creds["id_token"] = "synthetic-access", "synthetic-refresh", "synthetic-id"
					row["group_ids"] = []int{2, 3}
				}
				writeUploadFixture(t, w, map[string]any{"code": 0, "data": row})
			}))
			defer server.Close()
			var completed, locked bool
			var delivery error
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := Config{BaseURL: server.URL, APIKey: testScopedKey, GroupIDs: []int{4, 2}}
			switch scenario {
			case "outside-groups":
				cfg.GroupIDs = []int{4}
			case "empty-selection", "ungrouped":
				cfg.GroupIDs = nil
			}
			cfg.LockScopedImport = func() (func() error, error) {
				locked = true
				return func() error { locked = false; return nil }, nil
			}
			cfg.BeforeAuthorizationSync = func(context.Context, map[string]any) error {
				if scenario == "quality" || locked && scenario == "quality-after-lock" {
					return &AuthorizationGateError{Reason: "failed"}
				}
				return nil
			}
			cfg.StartGrantTransfer = func(context.Context, map[string]any) (func(error) error, error) {
				if !locked {
					t.Error("grant transfer outside target lock")
				}
				return func(outcome error) error {
					completed, delivery = true, outcome
					if scenario == "cancel-readback" {
						cancel()
					}
					return nil
				}, nil
			}
			local := repairLocal()
			local["credentials"].(map[string]any)["id_token"] = "synthetic-id"
			if scenario == "local" {
				local["credentials"].(map[string]any)["chatgpt_user_id"] = "another"
			}
			err = New(cfg).RepairAccountCredentials(ctx, expected, local, func(current RepairAccount) error {
				if scenario == "outside-groups" || scenario == "empty-selection" {
					t.Error("out-of-scope account reached the final upload guard")
				}
				if current.PlanType != "plus" || current.ID != 7 {
					t.Error("guard did not receive current account")
				}
				if scenario == "guard" {
					return errors.New("synthetic-private-detail")
				}
				if scenario == "cancel" {
					cancel()
				}
				return nil
			})
			if locked {
				t.Fatal("target lock was not released")
			}
			if strings.Contains(SafeError(err), "synthetic-private-detail") {
				t.Fatal("private evidence escaped")
			}
			var recovery *UploadRecoveryError
			switch scenario {
			case "quality", "quality-after-lock", "local", "guard", "cancel", "changed", "recovered", "scope", "lookup-401", "outside-groups", "empty-selection":
				if !IsRepairNotSent(err) || IsMutationOutcomeUnknown(err) || posts.Load() != 0 || completed {
					t.Fatal("preflight allowed transfer", err)
				}
				return
			case "rejected":
				if !IsRemoteStatus(err, 403) || IsMutationOutcomeUnknown(err) || delivery == nil || IsRepairNotSent(err) {
					t.Fatal("rejection misclassified", err)
				}
			case "unknown", "wrong-id", "wrong-identity", "wrong-groups", "wrong-access", "wrong-refresh", "wrong-id-token":
				if !errors.Is(err, ErrMutationOutcomeUnknown) || !IsMutationOutcomeUnknown(delivery) || IsRepairNotSent(err) {
					t.Fatal("uncertain send misclassified", err)
				}
			case "readback", "still-error", "temporary", "malformed", "cancel-readback", "readback-groups", "readback-token":
				wantGets := int32(2)
				if scenario == "cancel-readback" {
					wantGets = 1
				}
				if !errors.As(err, &recovery) || IsMutationOutcomeUnknown(err) || IsRepairNotSent(err) || delivery != nil || gets.Load() != wantGets {
					t.Fatal("accepted transfer lost after unclear recovery", err)
				}
			default:
				if err != nil || delivery != nil || gets.Load() != 2 {
					t.Fatal("confirmed update failed", err)
				}
			}
			if !completed || posts.Load() != 1 {
				t.Fatal("missing settlement or repeated repair", posts.Load())
			}
		})
	}
}

type panicRepairTransport struct{}

func (panicRepairTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost {
		panic("repair POST")
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestRepairTransferPanicSettlesOnceAsUnknown(t *testing.T) {
	for _, source := range []string{"transport", "retry"} {
		t.Run(source, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet {
					t.Error("unexpected mutation reached fixture")
				}
				writeUploadFixture(t, w, map[string]any{"code": 0, "data": repairFixture(7)})
			}))
			defer server.Close()
			expected, err := InspectRepairAccount(repairFixture(7))
			if err != nil {
				t.Fatal(err)
			}
			var targetLocked bool
			var finished int
			cfg := Config{BaseURL: server.URL, APIKey: testScopedKey, GroupIDs: []int{3}}
			cfg.LockScopedImport = func() (func() error, error) {
				targetLocked = true
				return func() error { targetLocked = false; return nil }, nil
			}
			cfg.StartGrantTransfer = func(context.Context, map[string]any) (func(error) error, error) {
				return func(outcome error) error {
					finished++
					if !targetLocked || !errors.Is(outcome, ErrMutationOutcomeUnknown) {
						t.Error("panic did not retain an unknown transfer under the target lock")
					}
					return nil
				}, nil
			}
			client := New(cfg)
			client.http.Transport = panicRepairTransport{}
			if source == "retry" {
				var dials atomic.Int32
				client.http.Transport = &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					if dials.Add(1) > 1 {
						return nil, transportFixtureTimeout{}
					}
					return (&net.Dialer{}).DialContext(ctx, network, address)
				}}
				client.cfg.OnRetry = func(transport.ReadRetryEvent) { panic("repair POST") }
			}
			func() {
				defer func() {
					if recover() != "repair POST" {
						t.Error("transport panic did not propagate")
					}
				}()
				_ = client.RepairAccountCredentials(t.Context(), expected, repairLocal(), nil)
			}()
			if targetLocked || finished != 1 {
				t.Fatal("panic leaked a target lock or did not settle the grant exactly once", finished)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			unlock, err := lockBackendUpload(ctx, server.URL)
			if err != nil {
				t.Fatal("panic leaked backend lock")
			}
			unlock()
		})
	}
}

func TestRepairTemporary401OnlyVetoesCleanup(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(time.Hour).Format(time.RFC3339Nano)
	past := now.Add(-time.Hour).Format(time.RFC3339Nano)
	rows := []map[string]any{}
	for _, tc := range []struct {
		message, until, reason string
	}{
		{"generic", future, "OAuth 401: synthetic"},
		{"generic", future, "Authentication failed (401): synthetic"},
		{"generic", future, `{"scope":"account","status_code":401}`},
		{"generic", future, ` {"status_code":401}`},
		{"generic", past, "OAuth 401: expired"},
		{"generic", "", "OAuth 401: missing deadline"},
		{"generic", future, `{"scope":"model","status_code":401}`},
		{"generic", future, `{"scope":null,"status_code":401}`},
		{"generic", future, `{"status_code":429,"status_code":401}`},
		{"generic", future, `{"scope":"account","status_code":"401"}`},
		{"generic", future, `{"scope":"account","status_code":429}`},
		{"Custom error code 429: synthetic", future, "OAuth 401: secondary"},
	} {
		row := repairFixture(len(rows) + 1)
		row["error_message"], row["temp_unschedulable_until"], row["temp_unschedulable_reason"] = tc.message, tc.until, tc.reason
		rows = append(rows, row)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
			t.Error("cooldown caused a detail read or mutation")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{"items": rows, "total": len(rows), "page": 1, "page_size": 100}})
	}))
	defer server.Close()
	c := New(Config{BaseURL: server.URL, APIKey: testScopedKey})
	found, err := c.RepairAccounts(t.Context(), []int{2})
	if err != nil || found.Missing != 0 || len(found.Accounts) != 0 || !slices.Equal(found.Skipped401IDs, []int64{1, 2, 3, 4}) {
		t.Fatal("wrong vetoes or cooldown became a relogin", found.Skipped401IDs, len(found.Accounts), found.Missing, err)
	}
}

func TestRepairCooldownVetoExpiresAtDeadline(t *testing.T) {
	deadline := time.Unix(1800000000, 123).UTC()
	row := repairFixture(1)
	row["error_message"] = "generic"
	row["temp_unschedulable_until"] = deadline.Format(time.RFC3339Nano)
	row["temp_unschedulable_reason"] = "OAuth 401: synthetic"
	if code, until := AccountDiagnostic(row, deadline.Add(-time.Nanosecond)); code != 401 || !until.Equal(deadline) {
		t.Fatal("active cooldown did not retain its expiry")
	}
	for _, now := range []time.Time{deadline, deadline.Add(time.Nanosecond)} {
		if code, until := AccountDiagnostic(row, now); code != 0 || !until.IsZero() {
			t.Fatal("expired cooldown became a current account diagnostic")
		}
	}
}

func TestRepairRestoresSchedulingOnOriginalAccount(t *testing.T) {
	for _, tc := range []struct {
		name            string
		reads, switches int32
		success         bool
	}{
		{"off", 3, 1, true},
		{"on", 2, 0, true},
		{"missing", 2, 0, false},
		{"null", 2, 0, false},
		{"invalid", 2, 0, false},
		{"disabled", 2, 0, false},
		{"changed-group", 2, 0, false},
		{"policy-revoked", 2, 0, false},
		{"canceled", 2, 0, false},
		{"refused", 2, 1, false},
		{"lost-but-on", 3, 1, true},
		{"lost-still-off", 3, 1, false},
		{"still-off", 3, 1, false},
		{"read-failed", 3, 1, false},
		{"changed-identity", 3, 1, false},
		{"changed-grant", 3, 1, false},
		{"new-error", 3, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/api/v1/admin/accounts/7"
			var reads, grants, switches atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				row := repairFixture(7)
				if grants.Load() > 0 {
					row["status"], row["error_message"] = "active", ""
				}
				switch r.Method + " " + r.URL.Path {
				case "GET " + path:
					switch reads.Add(1) {
					case 2:
						switch tc.name {
						case "on":
							row["schedulable"] = true
						case "missing":
							delete(row, "schedulable")
						case "null":
							row["schedulable"] = nil
						case "invalid":
							row["schedulable"] = "false"
						case "disabled":
							row["status"] = "inactive"
						case "changed-group":
							row["group_ids"] = []int{2}
						}
					case 3:
						row["schedulable"] = true
						switch tc.name {
						case "still-off", "lost-still-off":
							row["schedulable"] = false
						case "read-failed":
							w.WriteHeader(403)
							return
						case "changed-identity":
							row["credentials"].(map[string]any)["chatgpt_user_id"] = "other"
						case "changed-grant":
							row["credentials"].(map[string]any)["refresh_token"] = "different"
						case "new-error":
							row["error_message"] = "new error"
						}
					}
				case "POST " + path + "/apply-oauth-credentials":
					if grants.Add(1) != 1 || reads.Load() != 1 {
						t.Error("unexpected grant write")
					}
					row["status"], row["error_message"] = "active", ""
				case "POST " + path + "/schedulable":
					var body map[string]any
					if switches.Add(1) != 1 || grants.Load() != 1 || reads.Load() != 2 || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["schedulable"] != true {
						t.Error("unexpected scheduling write")
					}
					switch tc.name {
					case "refused":
						http.Error(w, "private-detail", 403)
						return
					case "lost-but-on", "lost-still-off":
						http.Error(w, "private-detail", 503)
						return
					}
					row["schedulable"] = true
				default:
					t.Error("unexpected operation")
					w.WriteHeader(404)
					return
				}
				writeUploadFixture(t, w, map[string]any{"code": 0, "data": row})
			}))
			defer srv.Close()
			expected, err := InspectRepairAccount(repairFixture(7))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := New(Config{BaseURL: srv.URL, APIKey: testScopedKey, GroupIDs: []int{2}})
			err = client.RepairAccountCredentials(ctx, expected, repairLocal(), func(account RepairAccount) error {
				if grants.Load() > 0 {
					if account.NeedsRelogin || account.ID != 7 {
						t.Error("guard used stale account")
					}
					switch tc.name {
					case "policy-revoked":
						return errors.New("private-detail")
					case "canceled":
						cancel()
					}
				}
				return nil
			})
			if grants.Load() != 1 || reads.Load() != tc.reads || switches.Load() != tc.switches || (err == nil) != tc.success {
				t.Fatalf("reads=%d grants=%d switches=%d err=%v", reads.Load(), grants.Load(), switches.Load(), err)
			}
			var recovery *UploadRecoveryError
			if err != nil && (!errors.As(err, &recovery) || IsRepairNotSent(err) || IsMutationOutcomeUnknown(err) || strings.Contains(SafeError(err), "private-detail")) {
				t.Fatal("lost confirmed grant or leaked response")
			}
		})
	}
}
