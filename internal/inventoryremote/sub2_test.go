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
	if r.URL.Path != "/api/v1/admin/accounts" || r.Method != "GET" || r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "oauth" || r.URL.Query().Has("group_id") || r.URL.Query().Get("page_size") != "100" {
		t.Errorf("unexpected list contract %s %s", r.Method, r.URL.RequestURI())
		w.WriteHeader(400)
		return
	}
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if p < 1 {
		w.WriteHeader(400)
		return
	}
	// The scoped handler applies platform, type and key permissions before Count
	// and pagination. It does not accept a group filter.
	eligible := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if row["type"] == "oauth" && row["platform"] == "openai" {
			eligible = append(eligible, row)
		}
	}
	start, end := min(100*(p-1), len(eligible)), min(100*p, len(eligible))
	items := eligible[start:end]
	sendJSON(w, map[string]any{"code": 0, "data": map[string]any{"items": items, "total": len(eligible), "page": p, "page_size": 100}})
}
func subFixture(t *testing.T, h http.HandlerFunc, groups ...int) Adapter {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != scopedFixtureKey || r.Header.Get("Authorization") != "" {
			t.Error("invalid management authorization")
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	a, e := NewSub2API(sub2api.Config{BaseURL: s.URL, APIKey: scopedFixtureKey}, sub2api.UploadOptions{GroupIDs: groups})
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
	rows[1]["name"], rows[1]["priority"] = "组员 123456 · member2@example.test", 0
	rows[8]["status"], rows[8]["schedulable"] = "disabled", true
	rows[9]["name"] = "Bearer private-account-token"
	rows[10]["name"] = scopedFixtureKey
	// An unexpected full DTO must never enter the public projection or
	// establish health / independent identity through legacy response fields.
	rows[7]["credentials"] = syntheticAccount(8)["credentials"]
	rows[7]["extra"] = map[string]any{"password": "opaque-secret"}
	var calls atomic.Int32
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		subPage(t, w, r, rows)
	}, 1)
	o, e := a.Observe(t.Context())
	if e != nil || !o.Complete || !o.IdentitiesRedacted || len(o.Records) != 102 || calls.Load() != 2 {
		t.Fatal("observation", e, o.Complete, len(o.Records), calls.Load())
	}
	recs := map[string]Record{}
	for _, r := range o.Records {
		recs[r.RemoteID] = r
		if r.QuotaID != "" || r.AccountID != "" || r.UserID != "" || r.Email != "" || r.Generation != "" || r.CleanupProof != "" || r.Short.Status != "unknown" || r.Week.Status != "unknown" {
			t.Fatal("redacted fields credited")
		}
	}
	if recs["1"].InScope || !recs["2"].InScope || recs["2"].State != Unknown || recs["5"].State != Disabled || recs["6"].State != Unknown || recs["7"].State != Unknown || recs["9"].State != Disabled {
		t.Fatal("scope or scheduling classification")
	}
	if got := recs["2"].Account; got == nil || got.Name != rows[1]["name"] || !slices.Equal(got.GroupIDs, []int64{1}) ||
		got.Status != "active" || got.Schedulable == nil || !*got.Schedulable || got.Priority == nil || *got.Priority != 0 ||
		got.Concurrency == nil || *got.Concurrency != 3 || got.LoadFactor != nil {
		t.Fatal("account configuration did not preserve the manager's display name, group, or scheduling settings")
	}
	b, _ := json.Marshal(o)
	for _, secret := range []string{"synthetic-access", "opaque-secret", "private-account-token", "remainingBP", scopedFixtureKey} {
		if strings.Contains(string(b), secret) {
			t.Fatal("sensitive or unknown data projected")
		}
	}
}

func TestSub2CandidateEvidenceOnlyVetoesAutomaticCreate(t *testing.T) {
	for _, field := range []string{"credentials", "extra", "row", "member", "contradictory-workspace", "different-client", "child", "display-only"} {
		t.Run(field, func(t *testing.T) {
			row := subRow(1)
			member := map[string]any{"chatgpt_user_id": "fixture-user-1", "account_id": "shared-fixture"}
			want := "identity_conflict"
			switch field {
			case "credentials", "extra":
				row[field] = map[string]any{"email": "MEMBER1@example.test"}
			case "row":
				row["email"] = "member1@example.test"
			case "display-only":
				want = ""
			default:
				row["credentials"] = member
				switch field {
				case "contradictory-workspace":
					member["chatgpt_account_id"] = "different"
					want = ""
				case "different-client":
					member["client_id"] = "different"
					want = ""
				case "child":
					row["parent_account_id"] = 4
					want = ""
				}
			}
			var reads, writes atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads.Add(1)
				subPage(t, w, r, []map[string]any{row})
			}, 7)
			d, err := a.Prepare(syntheticAccount(1), "test-duplicate")
			if err != nil {
				t.Fatal(err)
			}
			obs, err := a.Observe(t.Context())
			if err != nil || len(obs.Records) != 1 {
				t.Fatal("observation", err)
			}
			item := obs.Records[0]
			if item.InScope || item.UserID != "" || item.Email != "" || item.QuotaID != "" || item.AccountID != "" || item.CleanupProof != "" {
				t.Fatal("a collision key established unrelated identity evidence")
			}
			data, err := json.Marshal(item)
			if err != nil || strings.Contains(string(data), d.UserID) || strings.Contains(string(data), quotaID(d.UserID, d.AccountID)) {
				t.Fatal("private collision key in projection")
			}
			x := NewCandidateIndex("sub2api", obs.Records, 1)
			if x.Conflict(d.Email, d.UserID, d.AccountID) != want ||
				CandidateConflict("sub2api", d.Email, d.UserID, d.AccountID, obs.Records) != want {
				t.Fatal("plan and final read disagree")
			}
			if want != "" {
				_, err = a.Create(t.Context(), d)
				if !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrConflict) || reads.Load() != 2 || writes.Load() != 0 {
					t.Fatal("fresh out-of-scope collision did not prevent dispatch", err)
				}
			}
		})
	}
}

func TestScopedInventoryCountsVisibleOAuthAcrossGroups(t *testing.T) {
	rows := []map[string]any{subRow(1), subRow(2), subRow(3), subRow(4), subRow(5), subRow(6)}
	rows[0]["group_ids"], rows[1]["group_ids"], rows[2]["group_ids"] = []int{7, 11}, []int{}, []int{11}
	rows[3]["group_ids"], rows[4]["group_ids"], rows[5]["group_ids"] = []int{7}, []int{9}, []int{7}
	rows[5]["type"] = "apikey"
	rows[0]["notes"] = "edited by the target operator"

	for _, tc := range []struct {
		name   string
		groups []int
		want   []string
	}{
		{"ungrouped", nil, []string{"2"}},
		{"two_groups", []int{7, 11}, []string{"1", "3", "4"}},
		{"one_group", []int{11}, []string{"1", "3"}},
		{"empty_group", []int{42}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				subPage(t, w, r, rows)
			}, tc.groups...)
			o, err := a.Observe(t.Context())
			if err != nil || !o.Complete || len(o.Records) != 5 || reads.Load() != 1 {
				t.Fatalf("records=%d complete=%v reads=%d err=%v", len(o.Records), o.Complete, reads.Load(), err)
			}
			var matched []string
			for _, row := range o.Records {
				if row.RemoteID == "6" || row.State != Unknown || row.Short.Status != "unknown" || row.Week.Status != "unknown" {
					t.Fatalf("remote ID %s: selection or health was misreported", row.RemoteID)
				}
				if row.UnrecognizedNote != (row.RemoteID == "1") {
					t.Fatalf("remote ID %s: failed to distinguish a visible note from omitted notes", row.RemoteID)
				}
				if row.InScope {
					matched = append(matched, row.RemoteID)
				}
			}
			if !slices.Equal(matched, tc.want) {
				t.Fatalf("saved groups %v: got %v, want %v", tc.groups, matched, tc.want)
			}
		})
	}
}

func TestScopedInventoryIgnoresForeignRowsInMixedResponse(t *testing.T) {
	oauth := subRow(7)
	oauth["group_ids"] = []int{7}
	apiKey := subRow(8)
	apiKey["type"] = "apikey"
	delete(apiKey, "group_ids")
	otherProvider := subRow(9)
	otherProvider["platform"] = "anthropic"
	a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || q.Get("type") != "oauth" || q.Get("platform") != "openai" {
			t.Errorf("unexpected inventory request: %s %s", r.Method, r.URL.RequestURI())
		}
		sendJSON(w, map[string]any{"code": 0, "data": map[string]any{
			"items": []any{apiKey, oauth, otherProvider}, "total": 3, "page": 1, "page_size": 100,
		}})
	}, 7)
	o, err := a.Observe(t.Context())
	if err != nil || !o.Complete || len(o.Records) != 1 || o.Records[0].RemoteID != "7" || !o.Records[0].InScope {
		t.Fatalf("mixed response: count=%d complete=%v err=%v", len(o.Records), o.Complete, err)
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
	for _, bad := range []string{"duplicate", "missing", "changed", "page", "no_evidence", "missing_type", "missing_platform", "group_missing", "group_invalid", "group_duplicate", "manager_401", "manager_403", "manager_423"} {
		t.Run(bad, func(t *testing.T) {
			var mutations atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					mutations.Add(1)
					return
				}
				if strings.HasPrefix(bad, "manager_") {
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
					case "missing_type":
						delete(items[0], "type")
					case "missing_platform":
						delete(items[0], "platform")
					case "group_missing":
						delete(items[0], "group_ids")
					case "group_invalid":
						items[0]["group_ids"] = []any{0}
					case "group_duplicate":
						items[0]["group_ids"] = []int{7, 7}
					}
				}
				payload := map[string]any{"page": page, "page_size": 100, "total": total, "items": items}
				if bad == "no_evidence" {
					delete(payload, "page")
				}
				sendJSON(w, map[string]any{"code": 0, "data": payload})
			})
			d, e := a.Prepare(syntheticAccount(500), "test-operation")
			if e != nil {
				t.Fatal(e)
			}
			_, e = a.Create(t.Context(), d)
			want := ErrIncomplete
			if bad == "manager_423" {
				want = ErrManagementLocked
			} else if bad == "manager_401" {
				want = ErrManagementUnauthorized
			} else if bad == "manager_403" {
				want = ErrManagementForbidden
			}
			if !errors.Is(e, ErrUnsent) || !errors.Is(e, want) || mutations.Load() != 0 {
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
		{"opaque_oauth", nil, 1}, {"changed", ErrUnsent, 0},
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
			d, e := a.Prepare(syntheticAccount(17), "scope-test")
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
		if _, e := a.Prepare(item, "unmapped"); !errors.Is(e, ErrIncompatible) {
			t.Fatal("unresolved source mapping")
		}
	}
	if e := a.Delete(t.Context(), Record{State: Invalid, Binding: bindingPrefix + strings.Repeat("a", 64), RemoteID: "8"}); !errors.Is(e, ErrNotOwned) {
		t.Fatal("unproven delete accepted")
	}
}

func TestSub2TemporaryOAuth401ProvidesSelectedCleanupEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		expired      bool
		state        string
	}{
		{"current OAuth 401", "OAuth 401: synthetic-sensitive-text", false, Rejected},
		{"account HTTP rule", `{"status_code":401,"scope":"account"}`, false, Rejected},
		{"expired cooldown", "OAuth 401: synthetic-sensitive-text", true, Unknown},
		{"unrelated cooldown", "HTTP 429 mentions OAuth 401: synthetic-sensitive-text", false, Unknown},
		{"ordinary error message is not evidence", "", false, Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := subRow(2)
			until := time.Now().Add(time.Minute)
			if tc.expired {
				until = time.Now().Add(-time.Minute)
			}
			row["temp_unschedulable_until"], row["temp_unschedulable_reason"] = until.Format(time.RFC3339), tc.reason
			row["error_message"] = "401 synthetic-sensitive-text"
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) { subPage(t, w, r, []map[string]any{row}) }, 1)
			o, err := a.Observe(t.Context())
			if err != nil || len(o.Records) != 1 {
				t.Fatal(o, err)
			}
			got := o.Records[0]
			if got.State != tc.state || Sub2CleanupEligible(got, time.Now()) != (tc.state == Rejected) || (tc.state == Rejected && got.UpstreamStatus != 401) {
				t.Fatal("wrong temporary rejection classification", got)
			}
			body, _ := json.Marshal(o)
			if strings.Contains(string(body), "synthetic-sensitive-text") {
				t.Fatal("remote diagnostic text leaked")
			}
		})
	}
}
