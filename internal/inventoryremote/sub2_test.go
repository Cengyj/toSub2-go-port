package inventoryremote

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

func syntheticAccount(i int) map[string]any {
	return map[string]any{"platform": "openai", "type": "oauth", "name": fmt.Sprintf("person-%d", i), "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": fmt.Sprintf("member%d@example.test", i),
		"access_token": fmt.Sprintf("synthetic-access-%d", i), "refresh_token": fmt.Sprintf("synthetic-refresh-%d", i),
		"chatgpt_account_id": "shared-fixture", "chatgpt_user_id": fmt.Sprintf("fixture-user-%d", i),
		"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
	}}
}

const scopedFixtureKey = "adm_sc_0123456789abcdef01234567_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func subRow(i int) map[string]any {
	return map[string]any{"id": i, "platform": "openai", "type": "oauth", "name": fmt.Sprintf("member%d@example.test", i),
		"notes": nil, "credentials": map[string]any{"model_mapping": map[string]any{}}, "status": "active", "schedulable": true,
		"concurrency": 3, "priority": 50, "load_factor": nil, "group_ids": []int{1 + i%2}}
}
func sendJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func subPage(t testing.TB, w http.ResponseWriter, r *http.Request, rows []map[string]any) {
	t.Helper()
	if r.URL.Path != "/api/v1/admin/accounts" || r.Method != "GET" || r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "" || r.URL.Query().Get("page_size") != "100" {
		t.Errorf("unexpected list contract %s %s", r.Method, r.URL.RequestURI())
		w.WriteHeader(400)
		return
	}
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if p < 1 {
		w.WriteHeader(400)
		return
	}
	start, end := min(100*(p-1), len(rows)), min(100*p, len(rows))
	items := append([]map[string]any{}, rows[start:end]...)
	sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"items": items, "total": len(rows), "page": p, "page_size": 100}})
}
func subOps(rows []map[string]any, group int) map[string]any {
	accounts, platforms := map[string]any{}, map[string]any{}
	for _, row := range rows {
		if group > 0 && !slices.Contains(row["group_ids"].([]int), group) {
			continue
		}
		id := row["id"].(int)
		accounts[strconv.Itoa(id)] = map[string]any{"account_id": id, "platform": "openai", "status": row["status"], "account_name": row["name"], "is_rate_limited": false, "is_overloaded": false, "has_error": false, "is_available": true}
	}
	if len(accounts) > 0 {
		platforms["openai"] = map[string]any{"platform": "openai", "total_accounts": len(accounts)}
	}
	return map[string]any{"code": 0, "data": map[string]any{"enabled": true, "timestamp": time.Now().UTC(), "platform": platforms, "account": accounts, "group": map[string]any{}}}
}
func subFixture(t *testing.T, h http.HandlerFunc) Adapter {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != scopedFixtureKey || r.Header.Get("Authorization") != "" {
			t.Error("invalid management authorization")
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	a, e := NewSub2API(sub2api.Config{BaseURL: s.URL, APIKey: scopedFixtureKey}, sub2api.UploadOptions{})
	if e != nil {
		t.Fatal(e)
	}
	return a
}

func TestScopedAccountObservation(t *testing.T) {
	rows := make([]map[string]any, 103)
	for i := range rows {
		rows[i] = subRow(i + 1)
	}
	rows[3]["type"] = "apikey"
	rows[4]["schedulable"] = false
	rows[5]["status"] = "error"
	rows[6]["notes"] = "opaque-secret"
	// An unexpected full DTO must never enter the public projection or
	// establish health / independent identity through legacy response fields.
	rows[7]["credentials"] = syntheticAccount(8)["credentials"]
	rows[7]["extra"] = map[string]any{"password": "opaque-secret"}
	var calls atomic.Int32
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			subPage(t, w, r, rows)
		case "/api/v1/admin/ops/account-availability":
			gid, _ := strconv.Atoi(r.URL.Query().Get("group_id"))
			ops := subOps(rows, gid)
			if gid == 0 {
				ops["data"].(map[string]any)["account"].(map[string]any)["7"].(map[string]any)["is_rate_limited"] = true
			}
			sendJSON(w, ops)
		default:
			t.Errorf("unexpected operation %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	o, e := a.Observe(t.Context(), 1)
	if e != nil || !o.Complete || !o.IdentitiesRedacted || len(o.Records) != 102 || calls.Load() != 4 {
		t.Fatal("observation", e, o.Complete, len(o.Records), calls.Load())
	}
	recs := map[string]Record{}
	for _, r := range o.Records {
		recs[r.RemoteID] = r
		if r.QuotaID != "" || r.AccountID != "" || r.UserID != "" || r.Email != "" || r.Generation != "" || r.CleanupProof != "" || r.Short.Status != "unknown" || r.Week.Status != "unknown" {
			t.Fatal("redacted fields credited")
		}
	}
	if recs["1"].InScope || !recs["2"].InScope || recs["2"].State != Unknown || recs["5"].State != Disabled || recs["6"].State != Unknown || recs["7"].State != Limited {
		t.Fatal("scope or scheduling classification")
	}
	b, _ := json.Marshal(o)
	for _, secret := range []string{"synthetic-access", "opaque-secret", "member2@", "remainingBP", scopedFixtureKey} {
		if strings.Contains(string(b), secret) {
			t.Fatal("sensitive or unknown data projected")
		}
	}
}

func TestScopedScopeRequiresIndependentEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"denied", ErrScopedOpsRequired}, {"locked", ErrManagementLocked}, {"disabled", ErrScopedOpsRequired}, {"no_snapshot", ErrIncomplete}, {"stale", ErrIncomplete},
		{"hidden_row", ErrScopeUnconfirmed}, {"hidden_group", ErrScopeUnconfirmed}, {"id_mismatch", ErrIncomplete}, {"wrong_total", ErrIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []map[string]any{subRow(1)}
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Error("attempted modification")
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				if r.URL.Path == "/api/v1/admin/accounts" {
					subPage(t, w, r, rows)
					return
				}
				if r.URL.Path != "/api/v1/admin/ops/account-availability" {
					t.Error("unexpected read")
					w.WriteHeader(http.StatusNotFound)
					return
				}
				gid, _ := strconv.Atoi(r.URL.Query().Get("group_id"))
				proof := append([]map[string]any{}, rows...)
				if tc.name == "hidden_row" || tc.name == "hidden_group" && gid > 0 {
					hidden := subRow(3)
					hidden["group_ids"] = []int{1}
					proof = append(proof, hidden)
				}
				env := subOps(proof, gid)
				data := env["data"].(map[string]any)
				switch tc.name {
				case "denied":
					w.WriteHeader(403)
					return
				case "locked":
					w.WriteHeader(423)
					return
				case "disabled":
					data["enabled"] = false
				case "no_snapshot":
					delete(data, "account")
				case "stale":
					data["timestamp"] = time.Now().Add(-time.Hour)
				case "id_mismatch":
					if gid == 0 {
						data["account"].(map[string]any)["1"].(map[string]any)["account_id"] = 77
					}
				case "wrong_total":
					if gid == 0 {
						data["platform"].(map[string]any)["openai"].(map[string]any)["total_accounts"] = 200
					}
				}
				sendJSON(w, env)
			})
			o, e := a.Observe(t.Context(), 1)
			if o.Complete || len(o.Records) != 1 || !errors.Is(e, tc.want) {
				t.Fatal("unproven range", o.Complete, e)
			}
			if tc.want == ErrScopeUnconfirmed && (o.ScopeMismatch == nil || o.ScopeMismatch.GroupID != 1 || o.ScopeMismatch.RealtimeOnly != 1) {
				t.Fatalf("selected group mismatch: %+v", o.ScopeMismatch)
			}
			d, e := a.Prepare(syntheticAccount(3), "preflight", 1)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = a.Create(t.Context(), d); !errors.Is(e, tc.want) || !errors.Is(e, ErrUnsent) {
				t.Fatal("preflight", e)
			}
		})
	}
}

func TestScopedGroupCanBeObservedWithRestrictedInstanceCoverage(t *testing.T) {
	selected, hidden, apiKey := subRow(2), subRow(1), subRow(4)
	apiKey["type"] = "apikey"
	visible := []map[string]any{selected, apiKey}
	proof := []map[string]any{selected, hidden, apiKey}
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("incomplete instance coverage allowed a write")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			// The non-OAuth account is visible through another group, so the
			// scoped DTO hides its association with the selected group.
			filtered := subRow(4)
			filtered["type"], filtered["group_ids"] = "apikey", []int{3}
			subPage(t, w, r, []map[string]any{visible[0], filtered})
		case "/api/v1/admin/ops/account-availability":
			group, _ := strconv.Atoi(r.URL.Query().Get("group_id"))
			sendJSON(w, subOps(proof, group))
		}
	})
	for _, group := range []int64{0, 1} {
		o, err := a.Observe(t.Context(), group)
		want := ScopeMismatch{Visible: 2, Realtime: 3, RealtimeOnly: 1}
		if len(o.Records) != 1 || !o.Records[0].InScope || o.ScopeMismatch == nil || *o.ScopeMismatch != want {
			t.Fatalf("group %d: unexpected observation %+v", group, o)
		}
		if group == 0 && (o.Complete || !errors.Is(err, ErrScopeUnconfirmed)) || group == 1 && (!o.Complete || err != nil) {
			t.Fatalf("group %d: complete=%t, err=%v", group, o.Complete, err)
		}
	}
	d, err := a.Prepare(syntheticAccount(5), "selected-group", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Create(t.Context(), d); !errors.Is(err, ErrScopedDispatchScope) || !errors.Is(err, ErrUnsent) {
		t.Fatalf("expected a before-send coverage stop, got %v", err)
	}
}
func TestSubQuotaOwnerDoesNotUseGenericOIDCSubject(t *testing.T) {
	a := syntheticAccount(3)
	c := mapping(a["credentials"])
	claims, _ := json.Marshal(map[string]any{"sub": "idp-third-subject", "user_id": "issuer-third-user"})
	c["access_token"] = "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".eA"
	_, user, workspace, valid := identity(a)
	if !valid || user != "fixture-user-3" || workspace != "shared-fixture" {
		t.Fatal("explicit quota user was conflated with identity provider subject")
	}
	delete(c, "chatgpt_user_id")
	_, user, _, valid = identity(a)
	if !valid || user != "" {
		t.Fatal("identity provider subject counted as an independent quota owner")
	}
}

func TestSubPaginationAndManagerErrorsFenceCreation(t *testing.T) {
	for _, bad := range []string{"duplicate", "missing", "changed", "page", "no_evidence", "manager_401", "manager_403"} {
		t.Run(bad, func(t *testing.T) {
			var mutations atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					mutations.Add(1)
					return
				}
				if bad == "manager_401" || bad == "manager_403" {
					code, _ := strconv.Atoi(strings.TrimPrefix(bad, "manager_"))
					w.WriteHeader(code)
					return
				}
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				total := 101
				items := []map[string]any{}
				for i := 0; i < 100 && (page-1)*100+i < total; i++ {
					items = append(items, subRow((page-1)*100+i+1))
				}
				if page == 2 {
					switch bad {
					case "duplicate":
						items[0]["id"] = 1
					case "missing":
						items = nil
					case "changed":
						total++
					case "page":
						page = 1
					}
				}
				payload := map[string]any{"page": page, "page_size": 100, "total": total, "items": items}
				if bad == "no_evidence" {
					delete(payload, "page")
				}
				sendJSON(w, map[string]any{"code": 0, "data": payload})
			})
			d, e := a.Prepare(syntheticAccount(500), "test-operation", 0)
			if e != nil {
				t.Fatal(e)
			}
			_, e = a.Create(t.Context(), d)
			want := ErrIncomplete
			if strings.HasPrefix(bad, "manager") {
				want = ErrManagementDenied
			}
			if !errors.Is(e, want) || mutations.Load() != 0 {
				t.Fatalf("calls %d error %v", mutations.Load(), e)
			}
		})
	}
}

func TestScopedSingleImportReceipt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		want  error
		posts int
	}{
		{"created", nil, 1}, {"unknown", ErrOutcomeUnknown, 1}, {"updated", ErrOutcomeUnknown, 1}, {"wrong_account", ErrOutcomeUnknown, 1},
		{"rejected", ErrRejected, 1}, {"item_rejected", ErrRejected, 1}, {"commit_uncertain", ErrOutcomeUnknown, 1},
		{"opaque_oauth", ErrScopedIdentity, 0}, {"changed", ErrUnsent, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			rows := []map[string]any{subRow(2)}
			rows[0]["type"] = "apikey"
			if tc.name == "opaque_oauth" {
				rows[0]["type"] = "oauth"
			}
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/admin/accounts":
					subPage(t, w, r, rows)
				case "/api/v1/admin/ops/account-availability":
					sendJSON(w, subOps(rows, 0))
				case "/api/v1/admin/accounts/import/codex-session":
					posts.Add(1)
					var body map[string]any
					if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || body["update_existing"] != false || body["group_ids"] == nil || !bindingPattern.MatchString(str(body["notes"])) {
						t.Error("incorrect create-only payload")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if tc.name == "rejected" {
						w.WriteHeader(400)
						return
					}
					if tc.name == "unknown" {
						w.WriteHeader(502)
						return
					}
					result := map[string]any{"total": 1, "created": 1, "failed": 0, "updated": 0, "skipped": 0, "items": []any{map[string]any{"index": 1, "action": "created", "account_id": 9}}}
					if tc.name == "updated" {
						result["updated"] = 1
					}
					if tc.name == "wrong_account" {
						result["items"] = []any{map[string]any{"index": 2, "action": "created", "account_id": 9}}
					}
					if tc.name == "item_rejected" || tc.name == "commit_uncertain" {
						message := "操作未授权"
						if tc.name == "commit_uncertain" {
							message = "账户服务暂不可用"
						}
						result["created"], result["failed"] = 0, 1
						result["items"] = []any{map[string]any{"index": 1, "action": "failed", "message": message}}
					}
					sendJSON(w, map[string]any{"code": 0, "data": result})
				default:
					t.Errorf("unregistered route %s", r.URL.Path)
				}
			})
			d, e := a.Prepare(syntheticAccount(17), "scope-test", 0)
			if e != nil {
				t.Fatal(e)
			}
			ctx := t.Context()
			if tc.name == "changed" {
				ctx = WithObservationCheck(ctx, func(Observation) error { return errors.New("gap closed") })
			}
			id, e := a.Create(ctx, d)
			if !errors.Is(e, tc.want) || int(posts.Load()) != tc.posts || (e == nil && id != "9") {
				t.Fatal(id, e, posts.Load())
			}
		})
	}
}
func TestScopedKeyAndMappingBoundaries(t *testing.T) {
	for _, key := range []string{"legacy-key", "adm_sc_incomplete", ""} {
		if _, e := NewSub2API(sub2api.Config{BaseURL: "http://localhost:4399", APIKey: key}, sub2api.UploadOptions{}); !errors.Is(e, sub2api.ErrScopedAdminKey) {
			t.Fatal("non-scoped key admitted")
		}
	}
	a := subFixture(t, func(http.ResponseWriter, *http.Request) {
		t.Error("unconfirmed cleanup or unmapped account reached network")
	})
	for _, field := range []string{"proxy_id", "group_ids"} {
		item := syntheticAccount(1)
		if field == "proxy_id" {
			item[field] = json.Number("9")
		} else {
			item[field] = []any{json.Number("2")}
		}
		if _, e := a.Prepare(item, "unmapped", 0); !errors.Is(e, ErrIncompatible) {
			t.Fatal("unresolved source mapping")
		}
	}
	if e := a.Delete(t.Context(), Record{State: Invalid, Binding: bindingPrefix + strings.Repeat("a", 64), RemoteID: "8"}); !errors.Is(e, ErrNotOwned) {
		t.Fatal("unproven delete accepted")
	}
}
