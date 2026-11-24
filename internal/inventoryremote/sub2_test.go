package inventoryremote

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
func subRow(i int, now time.Time) map[string]any {
	m := syntheticAccount(i)
	m["id"] = i
	m["status"] = "active"
	m["schedulable"] = true
	m["group_ids"] = []int{1 + i%2}
	m["last_used_at"] = now
	stamp := strconv.FormatInt(now.UnixNano(), 10)
	m["extra"] = map[string]any{
		"codex_5h_used_percent": 20, "codex_7d_used_percent": 80,
		"codex_5h_window_minutes": 300, "codex_7d_window_minutes": 10080,
		"codex_usage_field_versions": map[string]any{
			"codex_5h_used_percent": stamp, "codex_7d_used_percent": stamp,
			"codex_5h_window_minutes": stamp, "codex_7d_window_minutes": stamp,
		},
	}
	return m
}
func sendJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
func subPage(t *testing.T, w http.ResponseWriter, r *http.Request, rows []map[string]any) {
	t.Helper()
	if r.URL.Path != "/api/v1/admin/accounts" || r.Method != "GET" || r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("page_size") != "100" {
		t.Errorf("unexpected list contract %s %s", r.Method, r.URL.Path)
		w.WriteHeader(400)
		return
	}
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if p < 1 {
		w.WriteHeader(400)
		return
	}
	start := min(100*(p-1), len(rows))
	end := min(100*p, len(rows))
	sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"items": rows[start:end], "total": len(rows), "pages": max(1, (len(rows)+99)/100), "page": p, "page_size": 100}})
}
func subFixture(t *testing.T, h http.HandlerFunc) Adapter {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "fixture-admin" {
			t.Error("missing management authorization")
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	a, e := NewSub2API(sub2api.Config{BaseURL: s.URL, APIKey: "fixture-admin"}, sub2api.UploadOptions{})
	if e != nil {
		t.Fatal(e)
	}
	return a
}

func TestSubObservationUsesOnlyPassiveWholeList(t *testing.T) {
	now := time.Now().UTC()
	rows := make([]map[string]any, 103)
	for i := range rows {
		rows[i] = subRow(i+1, now)
	}
	rows[2]["extra"].(map[string]any)["codex_5h_used_percent"] = 100
	stamp := rows[3]["extra"].(map[string]any)["codex_usage_field_versions"].(map[string]any)
	stamp["codex_7d_used_percent"] = strconv.FormatInt(now.Add(-time.Hour).UnixNano(), 10)
	stamp["codex_7d_window_minutes"] = stamp["codex_7d_used_percent"]
	delete(rows[4]["extra"].(map[string]any), "codex_7d_used_percent")
	rows[4]["extra"].(map[string]any)["codex_credits_unlimited"] = true
	rows[5]["status"] = "error"
	rows[5]["error_message"] = "fixture-private-upstream-message"
	rows[6]["type"] = "apikey"
	rows[7]["parent_account_id"] = 9
	rows[8]["credentials"].(map[string]any)["client_id"] = protocol.DefaultBPSClientID
	rows[9]["schedulable"] = false
	rows[10]["rate_limit_reset_at"] = now.Add(time.Hour)
	rows[11]["credentials"].(map[string]any)["chatgpt_user_id"] = rows[0]["credentials"].(map[string]any)["chatgpt_user_id"]
	var calls atomic.Int32
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); subPage(t, w, r, rows) })
	o, e := a.Observe(t.Context(), 1)
	if e != nil || !o.Complete || len(o.Records) != 100 || calls.Load() != 2 {
		t.Fatalf("observation count=%d calls=%d err=%v", len(o.Records), calls.Load(), e)
	}
	records := map[string]Record{}
	for _, r := range o.Records {
		records[r.RemoteID] = r
	}
	r := records["1"]
	if r.InScope || r.State != Normal || r.Short.RemainingBP != 8000 || r.Week.RemainingBP != 2000 || !records["2"].InScope {
		t.Fatalf("scope or quota mismatch %+v", r)
	}
	if r.QuotaID == "" || r.QuotaID == records["2"].QuotaID || records["12"].QuotaID != r.QuotaID {
		t.Fatal("user/workspace deduplication")
	}
	if records["3"].Short.Status != "known" || records["3"].Short.RemainingBP != 0 || records["3"].State != Limited || records["4"].Week.Status != "stale" || records["4"].Short.Status != "known" || records["5"].Week.Status != "missing" {
		t.Fatal("window states")
	}
	if records["6"].State != Unknown || records["10"].State != Disabled || records["11"].State != Limited {
		t.Fatal("health classification")
	}
	data, _ := json.Marshal(o)
	for _, secret := range []string{"synthetic-access-", "synthetic-refresh-", "fixture-admin", "fixture-private-upstream-message"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("secret in observation")
		}
	}
	zero, _ := json.Marshal(records["3"].Short)
	missing, _ := json.Marshal(records["5"].Week)
	if !strings.Contains(string(zero), `"remainingBP":0`) || strings.Contains(string(missing), `"remainingBP"`) {
		t.Fatal("ambiguously serialized zero/missing")
	}
}

func TestSubRotatedGrantRequiresObservationsOfCurrentGeneration(t *testing.T) {
	now := time.Now().UTC()
	old := now.Add(-2 * time.Minute)
	rotated := now.Add(-time.Minute)
	rows := []map[string]any{subRow(1, old), subRow(2, old), subRow(3, old), subRow(4, old)}
	for _, row := range rows {
		mapping(row["credentials"])["_token_version"] = rotated.UnixMilli()
	}
	rows[1]["last_used_at"] = now // new health only
	versions := mapping(mapping(rows[2]["extra"])["codex_usage_field_versions"])
	versions["codex_7d_used_percent"] = strconv.FormatInt(now.UnixNano(), 10)
	versions["codex_7d_window_minutes"] = versions["codex_7d_used_percent"]
	mapping(rows[3]["credentials"])["_token_version"] = "unconfirmed"
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, rows) })
	o, err := a.Observe(t.Context(), 0)
	if err != nil || !o.Complete || len(o.Records) != 4 {
		t.Fatal("grant version test failed to observe target", err)
	}
	for j, want := range []string{Stale, Normal, Normal, Unknown} {
		r := o.Records[j]
		if r.State != want || r.Short.Status == "known" || (r.Week.Status == "known") != (j == 2) {
			t.Fatal("old usage accepted for a different grant", j, r.State, r.Short, r.Week)
		}
	}
}

func TestSubClassifiesCoalescedWindowAndRedactedEvidence(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)
	rows := make([]map[string]any, 7)
	for i := range rows {
		rows[i] = subRow(i+1, now)
	}
	delete(mapping(rows[0]["extra"]), "codex_7d_window_minutes")
	mapping(rows[1]["extra"])["codex_5h_window_minutes"] = 60
	versions := mapping(mapping(rows[2]["extra"])["codex_usage_field_versions"])
	versions["codex_7d_window_minutes"] = strconv.FormatInt(now.Add(-time.Second).UnixNano(), 10)
	for _, row := range rows[3:5] {
		delete(mapping(row["credentials"]), "access_token")
		delete(mapping(row["credentials"]), "refresh_token")
		row["credentials_status"] = map[string]any{"has_refresh_token": true}
	}
	mapping(rows[4]["credentials_status"])["has_access_token"] = true
	mapping(rows[4]["credentials"])["_token_version"] = now.Add(-time.Second).UnixMilli()
	delete(mapping(rows[5]["credentials"]), "client_id")
	token := func(claim string) string {
		return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claim)) + ".eA"
	}
	mapping(rows[5]["credentials"])["access_token"] = token(`{"azp":"` + protocol.DefaultCodexClientID + `"}`)
	mapping(rows[6]["credentials"])["client_id"] = "different-client"
	mapping(rows[6]["credentials"])["access_token"] = mapping(rows[5]["credentials"])["access_token"]
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, rows) })
	o, err := a.Observe(t.Context(), 0)
	if err != nil || !o.Complete || len(o.Records) != len(rows) {
		t.Fatal("incomplete test observation", err)
	}
	if o.Records[0].Week.Status != "unknown" || o.Records[1].Short.Status != "unknown" || o.Records[2].Week.Status != "unknown" {
		t.Fatal("missing, incorrect or independently versioned duration contributed capacity")
	}
	if o.Records[3].State != Unknown || o.Records[4].State != Normal || o.Records[4].Generation == "" || !o.Records[4].ObservedAt.Equal(now) {
		t.Fatal("redacted grant presence or evidence time was lost")
	}
	if o.Records[5].State != Normal || o.Records[6].State != Conflict {
		t.Fatal("JWT-only client or conflicting client classified incorrectly")
	}
}

func TestSubGroupProofBeforeCreate(t *testing.T) {
	tests := []struct {
		name   string
		apply  func(map[string]any)
		match  bool
		reject bool
	}{
		{"groups_only", func(row map[string]any) {
			delete(row, "group_ids")
			row["groups"] = []any{map[string]int{"id": 2}}
		}, true, false},
		{"ungrouped", func(row map[string]any) { delete(row, "group_ids") }, false, false},
		{"contradictory", func(row map[string]any) { row["groups"] = []any{map[string]int{"id": 3}} }, false, true},
		{"wrong_account", func(row map[string]any) {
			row["account_groups"] = []any{map[string]int{"account_id": 7, "group_id": 2}}
		}, false, true},
		{"malformed_group", func(row map[string]any) { row["groups"] = "2" }, false, true},
		{"duplicate_membership", func(row map[string]any) { row["group_ids"] = []int{2, 2} }, false, true},
		{"ambiguous_parent", func(row map[string]any) { row["parent_account_id"] = "1" }, false, true},
		{"invalid_id_type", func(row map[string]any) { row["id"] = "1" }, false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			row := subRow(1, time.Now())
			tc.apply(row)
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				subPage(t, w, r, []map[string]any{row})
			})
			o, err := a.Observe(t.Context(), 2)
			if tc.reject {
				if o.Complete || !errors.Is(err, ErrIncomplete) {
					t.Fatal("accepted ambiguous scope", err)
				}
				d, err := a.Prepare(syntheticAccount(9), "check-scope", 2)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := a.Create(t.Context(), d); !errors.Is(err, ErrUnsent) {
					t.Fatal("incomplete scope passed preflight", err)
				}
			} else if err != nil || !o.Complete || len(o.Records) != 1 || o.Records[0].InScope != tc.match {
				t.Fatal("incorrect verified membership", err)
			}
		})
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
					items = append(items, subRow((page-1)*100+i+1, time.Now()))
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
				payload := map[string]any{"page": page, "page_size": 100, "total": total, "pages": 2, "items": items}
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

func TestSubCreationVerifiesItemAndBoundaries(t *testing.T) {
	for _, mode := range []string{"created", "existing_other_group", "unknown_5xx", "batch_count", "different_id", "rejected", "fence"} {
		t.Run(mode, func(t *testing.T) {
			var mutations atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					rows := []map[string]any{}
					if mode == "existing_other_group" {
						row := subRow(4, time.Now())
						row["group_ids"] = []int{9}
						rows = append(rows, row)
					}
					subPage(t, w, r, rows)
					return
				}
				if r.Method != "POST" || r.URL.Path != "/api/v1/admin/accounts" {
					t.Fatalf("unexpected mutation %s %s", r.Method, r.URL.Path)
				}
				mutations.Add(1)
				var row map[string]any
				dec := json.NewDecoder(r.Body)
				dec.UseNumber()
				if dec.Decode(&row) != nil {
					t.Fatal("bad dispatch")
				}
				if row["upstream_billing_probe_enabled"] != false || row["auto_pause_on_expired"] != false || row["rate_multiplier"] != json.Number("0") || mapping(row["extra"])["openai_long_context_billing_enabled"] != false || str(mapping(row["extra"])["codex_5h_used_percent"]) != "" || mapping(row["credentials"])["base_url"] != nil || mapping(row["credentials"])["api_key"] != nil {
					t.Fatal("dispatch projection")
				}
				if len(row["group_ids"].([]any)) != 1 || row["group_ids"].([]any)[0] != json.Number("2") {
					t.Fatal("target group mapping")
				}
				switch mode {
				case "unknown_5xx":
					w.WriteHeader(503)
				case "batch_count":
					sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"created": 1}})
				case "rejected":
					w.WriteHeader(409)
				default:
					row["id"] = 17
					if mode == "different_id" {
						mapping(row["credentials"])["chatgpt_user_id"] = "other"
					}
					sendJSON(w, map[string]any{"code": 0, "data": row})
				}
			})
			m := syntheticAccount(4)
			m["extra"] = map[string]any{"openai_long_context_billing_enabled": false, "codex_5h_used_percent": "fabricated"}
			m["group_ids"] = []any{json.Number("91")}
			m["rate_multiplier"] = 0
			m["auto_pause_on_expired"] = false
			mapping(m["credentials"])["base_url"] = "https://untrusted.invalid"
			mapping(m["credentials"])["api_key"] = "untrusted"
			d, e := a.Prepare(m, "synthetic-operation", 2)
			if e != nil {
				t.Fatal(e)
			}
			ctx := context.Background()
			if mode == "fence" {
				ctx = WithBeforeSend(ctx, func() error { return errors.New("changed") })
			}
			rid, e := a.Create(ctx, d)
			want := map[string]error{"existing_other_group": ErrConflict, "unknown_5xx": ErrOutcomeUnknown, "different_id": ErrOutcomeUnknown, "batch_count": ErrOutcomeUnknown, "rejected": ErrRejected, "fence": ErrUnsent}[mode]
			calls := int32(1)
			if mode == "fence" || mode == "existing_other_group" {
				calls = 0
			}
			if !errors.Is(e, want) || mutations.Load() != calls || (mode == "created" && rid != "17") {
				t.Fatalf("remoteId=%s calls=%d error=%v", rid, mutations.Load(), e)
			}
		})
	}
}

func TestSubUnmappedReferencesAndCleanupCapability(t *testing.T) {
	a := subFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unconfirmed cleanup reached network") })
	for _, k := range []string{"proxy_key", "group_ids"} {
		m := syntheticAccount(1)
		m[k] = "original-target"
		if _, e := a.Prepare(m, "op", 0); !errors.Is(e, ErrIncompatible) {
			t.Fatal("expected explicit mapping")
		}
	}
	if e := a.Delete(t.Context(), Record{State: Invalid, Binding: "unverified"}); !errors.Is(e, ErrNotOwned) {
		t.Fatal(e)
	}
}

func TestScopedManagementKeyAndFinalObservationFence(t *testing.T) {
	a, e := NewSub2API(sub2api.Config{BaseURL: "http://127.0.0.1:1", APIKey: "adm_sc_synthetic-scope"}, sub2api.UploadOptions{})
	if e != nil {
		t.Fatal(e)
	}
	if o, e := a.Observe(t.Context(), 1); o.Complete || !errors.Is(e, ErrScopeUnconfirmed) {
		t.Fatal("scoped key cannot prove all-instance duplicate coverage")
	}
	var writes atomic.Int32
	adapter := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes.Add(1)
			return
		}
		subPage(t, w, r, []map[string]any{subRow(9, time.Now())})
	})
	d, e := adapter.Prepare(syntheticAccount(7), "new", 0)
	if e != nil {
		t.Fatal(e)
	}
	gap := errors.New("gap closed")
	ctx := WithObservationCheck(t.Context(), func(o Observation) error {
		if !o.Complete || len(o.Records) != 1 || o.Records[0].State != Normal {
			t.Fatal("final observation missing")
		}
		return gap
	})
	if _, e = adapter.Create(ctx, d); !errors.Is(e, ErrUnsent) || !errors.Is(e, gap) || writes.Load() != 0 {
		t.Fatal("stale demand triggered mutation")
	}
}

func TestSubRuntimeControlsFenceScheduling(t *testing.T) {
	for _, mode := range []string{"observed", "policy_denied", "performance_denied", "partial", "wrong_account", "malformed_policy"} {
		t.Run(mode, func(t *testing.T) {
			rows := make([]map[string]any, 105)
			for i := range rows {
				rows[i] = subRow(i+1, time.Now())
				rows[i]["group_rate_multiplier"] = 1
			}
			var batches atomic.Int32
			var writes atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/admin/accounts" && r.Method == http.MethodGet:
					subPage(t, w, r, rows)
				case r.URL.Path == "/api/v1/admin/ops/ai/policy" && r.Method == http.MethodGet:
					if mode == "policy_denied" {
						w.WriteHeader(403)
						return
					}
					var scopes any = []map[string]int{{"account_id": 1}}
					if mode == "malformed_policy" {
						scopes = nil
					}
					sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"accounts": scopes}})
				case r.URL.Path == "/api/v1/admin/accounts/performance" && r.Method == http.MethodPost:
					batches.Add(1)
					if mode == "performance_denied" {
						w.WriteHeader(401)
						return
					}
					var q struct {
						IDs []int `json:"account_ids"`
					}
					if json.NewDecoder(r.Body).Decode(&q) != nil || len(q.IDs) < 1 || len(q.IDs) > 100 {
						t.Error("bad performance request")
					}
					data := make(map[string]any, len(q.IDs))
					for _, id := range q.IDs {
						if mode == "partial" && id == 2 {
							continue
						}
						key := strconv.Itoa(id)
						if mode == "wrong_account" && id == 2 {
							id = 1
						}
						data[key] = map[string]any{"account_id": id, "paused": id == 2}
					}
					sendJSON(w, map[string]any{"code": 0, "data": data})
				default:
					writes.Add(1)
					w.WriteHeader(404)
				}
			})
			o, err := a.Observe(t.Context(), 0)
			if mode == "observed" {
				if err != nil || !o.Complete || len(o.Records) != len(rows) || batches.Load() != 2 ||
					o.Records[0].State != Unknown || o.Records[1].State != Disabled || o.Records[2].State != Normal {
					t.Fatal("runtime pause or bounded performance reads lost", err)
				}
			} else {
				want := ErrIncomplete
				if strings.HasSuffix(mode, "_denied") {
					want = ErrManagementDenied
				}
				if !errors.Is(err, want) || o.Complete {
					t.Fatal("incomplete or denied runtime checks accepted", err)
				}
				d, err := a.Prepare(syntheticAccount(200), "new-account", 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = a.Create(t.Context(), d); !errors.Is(err, ErrUnsent) || !errors.Is(err, want) {
					t.Fatal("incomplete runtime controls allowed dispatch", err)
				}
			}
			if writes.Load() != 0 {
				t.Fatal("observation performed an unapproved request")
			}
		})
	}
}

func TestSubRecordedCredential401AndMalformedSchedule(t *testing.T) {
	now := time.Now().UTC()
	updates := []func(m map[string]any){
		func(m map[string]any) {
			m["temp_unschedulable_until"] = now.Add(time.Minute)
			m["temp_unschedulable_reason"] = "OAuth 401: synthetic-private-explanation"
		},
		func(m map[string]any) { m["rate_limit_reset_at"] = "not a time" },
		func(m map[string]any) { m["extra"].(map[string]any)["openai_connections_managed"] = true },
	}
	rows := make([]map[string]any, len(updates))
	for i, update := range updates {
		rows[i] = subRow(i+1, now)
		update(rows[i])
	}
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, rows) })
	o, e := a.Observe(t.Context(), 0)
	if e != nil || len(o.Records) != 3 {
		t.Fatal("incomplete test observation")
	}
	for i, want := range []string{Rejected, Unknown, Unknown} {
		if o.Records[i].State != want || o.Records[i].CleanupProof != "" {
			t.Fatal("misclassified health/cleanup")
		}
	}
	result, _ := json.Marshal(o)
	if strings.Contains(string(result), "synthetic-private-explanation") {
		t.Fatal("upstream text leaked")
	}
}
