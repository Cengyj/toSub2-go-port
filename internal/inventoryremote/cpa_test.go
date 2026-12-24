package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
)

func cpaFixture(t *testing.T, h http.HandlerFunc) Adapter {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-cpa-admin" {
			t.Error("management authorization missing")
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	a, e := NewCPA(cpa.Config{BaseURL: s.URL, APIKey: "fixture-cpa-admin"})
	if e != nil {
		t.Fatal(e)
	}
	return a
}
func cpaFile(i int) map[string]any {
	return map[string]any{"name": fmt.Sprintf("another-tool-%d.json", i), "auth_index": fmt.Sprintf("index-%d", i), "id": fmt.Sprintf("private-id-%d", i), "type": "codex", "provider": "codex", "account_type": "oauth", "status": "active", "disabled": false, "unavailable": false, "runtime_only": false, "source": "file", "email": fmt.Sprintf("member%d@example.test", i), "id_token": map[string]any{"chatgpt_account_id": "shared-fixture", "plan_type": "plus"}, "updated_at": time.Now().UTC()}
}
func cpaPage(w http.ResponseWriter, r *http.Request, rows []map[string]any) {
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if p <= 0 || r.URL.Query().Get("page_size") != "100" {
		w.WriteHeader(400)
		return
	}
	start, end := min(100*(p-1), len(rows)), min(100*p, len(rows))
	sendJSON(w, map[string]any{"page": p, "total": len(rows), "page_size": 100, "has_more": end < len(rows), "observed_at": time.Now().UTC(), "files": rows[start:end]})
}
func whamBody(i int) map[string]any {
	return map[string]any{"user_id": fmt.Sprintf("fixture-user-%d", i), "account_id": "shared-fixture", "email": fmt.Sprintf("member%d@example.test", i), "plan_type": "plus", "rate_limit": map[string]any{"allowed": true, "limit_reached": false, "primary_window": map[string]any{"limit_window_seconds": 18000, "used_percent": 20}, "secondary_window": map[string]any{"limit_window_seconds": 604800, "used_percent": 80}}}
}
func forward(w http.ResponseWriter, code int, data any) {
	b, _ := json.Marshal(data)
	sendJSON(w, map[string]any{"status_code": code, "body": string(b), "header": map[string][]string{"X-Test": []string{"private-header"}, "Date": []string{time.Now().UTC().Format(http.TimeFormat)}}})
}
func readForward(t *testing.T, r *http.Request) int {
	t.Helper()
	var body map[string]any
	if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 4 || body["method"] != "GET" || body["url"] != whamUsageURL || len(mapping(body["header"])) != 4 || mapping(body["header"])["Authorization"] != "Bearer $TOKEN$" || mapping(body["header"])["Chatgpt-Account-Id"] != "shared-fixture" {
		t.Errorf("unexpected forwarded call")
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(str(body["auth_index"]), "index-"))
	return n
}

func TestCPAClassifiesNestedStatusesAndAllSources(t *testing.T) {
	var rows []map[string]any
	for i := 1; i <= 10; i++ {
		rows = append(rows, cpaFile(i))
	}
	rows[0]["weight"] = 0
	rows[3]["disabled"] = true
	rows[7]["quota_probe"] = map[string]any{"url": "https://attacker.invalid"}
	rows[7]["proxy_url"] = "https://attacker.invalid"
	rows[7]["status_message"] = "synthetic-private-diagnostic"
	a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case credentialsPath:
			cpaPage(w, r, rows)
		case "/v0/management/routing/strategy":
			sendJSON(w, map[string]any{"strategy": "round-robin"})
		case cpaUsagePath:
			i := readForward(t, r)
			switch i {
			case 2:
				forward(w, 401, map[string]string{"message": "fixture-sensitive"})
			case 3:
				forward(w, 429, map[string]string{})
			case 4:
				t.Error("disabled queried")
			case 5:
				forward(w, 503, map[string]string{})
			case 6:
				u := whamBody(i)
				u["account_id"] = "wrong"
				forward(w, 200, u)
			case 7:
				u := whamBody(i)
				delete(u["rate_limit"].(map[string]any), "secondary_window")
				u["credits"] = map[string]any{"unlimited": true}
				forward(w, 200, u)
			case 9:
				forward(w, 402, nil)
			case 10:
				forward(w, 403, nil)
			default:
				forward(w, 200, whamBody(i))
			}
		default:
			t.Error("unexpected URL")
			w.WriteHeader(404)
		}
	})
	o, e := a.Observe(t.Context())
	if e != nil || !o.Complete || len(o.Records) != len(rows) {
		t.Fatalf("observation %d %v", len(o.Records), e)
	}
	for i, want := range []string{Normal, Rejected, Limited, Disabled, Failed, Conflict, Normal, Normal, Failed, Rejected} {
		if r := o.Records[i]; r.State != want || r.CleanupProof != "" {
			t.Fatalf("record %d state=%s proof=%s", i, r.State, r.CleanupProof)
		}
	}
	for i, status := range map[int]int{1: 401, 2: 429, 8: 402, 9: 403} {
		r := o.Records[i]
		if r.UpstreamStatus != status || r.Reason != "upstream_"+strconv.Itoa(status) || r.CleanupStatus != "" {
			t.Errorf("ordinary observation of %d returned %d, %q, %q", status, r.UpstreamStatus, r.Reason, r.CleanupStatus)
		}
	}
	if r := o.Records[0]; r.Week.RemainingBP != 2000 || r.Short.RemainingBP != 8000 || r.QuotaID == "" {
		t.Fatal("wrong windows")
	}
	if o.Records[6].Week.Status != "missing" {
		t.Fatal("missing window defaulted")
	}
	b, _ := json.Marshal(o)
	for _, secret := range []string{"fixture-cpa-admin", "fixture-sensitive", "private-id", "synthetic-private", "private-header", "attacker.invalid"} {
		if strings.Contains(string(b), secret) {
			t.Error("remote private content leaked")
		}
	}
}

func TestCPAOuterRejectionStopsWholeObservation(t *testing.T) {
	for _, status := range []int{401, 403, 423} {
		for _, route := range []string{credentialsPath, cpaUsagePath, "/v0/management/routing/strategy", credentialsPath + "/download"} {
			t.Run(fmt.Sprintf("%d%s", status, route), func(t *testing.T) {
				a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == route {
						w.WriteHeader(status)
						return
					}
					row := cpaFile(1)
					if route == "/v0/management/routing/strategy" {
						row["weight"] = 0
					}
					if route == credentialsPath+"/download" {
						binding := bindingPrefix + strings.Repeat("1", 64)
						row["name"], row["note"] = binding+".json", binding
					}
					cpaPage(w, r, []map[string]any{row})
				})
				o, e := a.Observe(t.Context())
				want := ErrManagementUnauthorized
				if status == 403 {
					want = ErrManagementForbidden
				}
				if status == 423 {
					want = ErrManagementLocked
				}
				if !errors.Is(e, want) || o.Complete || len(o.Records) != 0 {
					t.Fatal("management admission failure did not stop complete observation", e)
				}
			})
		}
	}
}

func TestCPACreateRechecksDiskAndSendsOnce(t *testing.T) {
	for _, mode := range []string{"confirmed", "duplicate", "disk_exists", "generic_404", "lost_receipt", "partial", "5xx", "fence"} {
		t.Run(mode, func(t *testing.T) {
			var writes atomic.Int32
			var name, binding string
			a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == credentialsPath && r.Method == "GET":
					rows := []map[string]any{}
					if mode == "duplicate" {
						rows = append(rows, cpaFile(1))
					}
					cpaPage(w, r, rows)
				case r.URL.Path == cpaUsagePath:
					forward(w, 200, whamBody(1))
				case r.URL.Path == credentialsPath+"/download":
					if r.URL.Query().Get("name") != name {
						t.Error("wrong lookup")
					}
					if mode == "disk_exists" {
						sendJSON(w, map[string]string{"type": "codex"})
						return
					}
					w.WriteHeader(404)
					if mode != "generic_404" {
						sendJSON(w, map[string]string{"error": "file not found"})
					}
				case r.Method == "POST" && r.URL.Path == credentialsPath:
					writes.Add(1)
					var m map[string]any
					_ = json.NewDecoder(r.Body).Decode(&m)
					if r.URL.Query().Get("name") != name || m["note"] != binding {
						t.Error("missing unique binding")
					}
					switch mode {
					case "5xx":
						w.WriteHeader(500)
					case "partial":
						w.WriteHeader(207)
						sendJSON(w, map[string]any{"uploaded": 1})
					case "lost_receipt":
						w.WriteHeader(200)
					default:
						sendJSON(w, map[string]string{"status": "ok"})
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			})
			d, e := a.Prepare(syntheticAccount(1), "operation-A")
			if e != nil {
				t.Fatal(e)
			}
			name, binding = d.RemoteID, d.Binding
			if name != "member1@example.test.json" {
				t.Fatalf("unexpected CPA name %q", name)
			}
			ctx := context.Background()
			if mode == "fence" {
				ctx = WithBeforeSend(ctx, func() error { return errors.New("closed") })
			}
			id, e := a.Create(ctx, d)
			want := map[string]error{"duplicate": ErrConflict, "disk_exists": ErrConflict, "generic_404": ErrUnsent, "lost_receipt": ErrOutcomeUnknown, "partial": ErrOutcomeUnknown, "5xx": ErrOutcomeUnknown, "fence": ErrUnsent}[mode]
			count := int32(0)
			if mode == "confirmed" || errors.Is(want, ErrOutcomeUnknown) {
				count = 1
			}
			if !errors.Is(e, want) || writes.Load() != count || (mode == "confirmed" && id != name) {
				t.Fatalf("id=%s writes=%d error=%v", id, writes.Load(), e)
			}
		})
	}
}

func TestCPACleanupRequiresCurrentFileGenerationAndRenewalProof(t *testing.T) {
	for _, mode := range []string{
		"confirmed", "legacy_filename", "another_grant", "identity_changed", "once_401", "other_source", "old_event",
		"file_replaced_before_read", "refresh_after_event", "adoption_after_event", "modtime_unconfirmed",
		"refresh_unknown", "quota_only", "in_progress", "manager_denied", "delete_denied", "delete_locked",
		"delete_404", "delete_5xx", "lost_receipt", "absent_generic", "fence",
		"invalid_grant", "invalid_grant_nested", "invalid_grant_mixed", "invalid_grant_unconfirmed_on_recheck",
	} {
		t.Run(mode, func(t *testing.T) {
			var mu sync.Mutex
			var file map[string]any
			var row map[string]any
			var deleted, second bool
			var deletes int
			a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == "GET" && r.URL.Path == credentialsPath:
					items := []map[string]any{}
					if !deleted {
						items = append(items, row)
					}
					if second && mode == "manager_denied" {
						w.WriteHeader(403)
					} else {
						cpaPage(w, r, items)
					}
				case r.Method == "GET" && r.URL.Path == credentialsPath+"/download":
					if deleted {
						w.WriteHeader(404)
						if mode != "absent_generic" {
							sendJSON(w, map[string]string{"error": "file not found"})
						}
						return
					}
					sendJSON(w, file)
				case r.URL.Path == cpaUsagePath:
					if mode == "quota_only" {
						forward(w, 429, nil)
					} else {
						forward(w, 401, nil)
					}
				case r.Method == "DELETE" && r.URL.Path == credentialsPath:
					if r.URL.Query().Get("name") != row["name"] || len(r.URL.Query()) != 1 {
						t.Error("incorrect delete binding")
					}
					deletes++
					if mode == "delete_denied" {
						w.WriteHeader(403)
						return
					}
					if mode == "delete_locked" {
						w.WriteHeader(423)
						return
					}
					deleted = true
					switch mode {
					case "delete_404":
						w.WriteHeader(404)
					case "delete_5xx":
						w.WriteHeader(500)
					case "lost_receipt":
						w.WriteHeader(200)
					default:
						sendJSON(w, map[string]string{"status": "ok"})
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			})
			d, e := a.Prepare(syntheticAccount(1), "bound-op")
			if e != nil {
				t.Fatal(e)
			}
			if mode == "legacy_filename" {
				d.RemoteID = d.Binding + ".json"
			}
			_ = json.Unmarshal(d.body, &file)
			row = cpaFile(1)
			row["name"], row["note"], row["status"], row["requires_sign_in"] = d.RemoteID, d.Binding, "error", true
			stamp := time.Now().UTC().Add(-2 * time.Second)
			row["modtime"] = stamp.Add(-time.Minute)
			row["renewal_event"] = map[string]any{"type": "renewal_sign_in_required", "auth_id": row["id"], "occurred_at": stamp}
			row["refresh_error"] = map[string]string{"code": "refresh_token_invalidated"}
			switch mode {
			case "invalid_grant", "invalid_grant_unconfirmed_on_recheck":
				row["refresh_error"] = map[string]any{"code": "invalid_grant", "http_status": 400, "message": `token refresh failed with status 400: {"error":"invalid_grant","error_description":"Refresh token not found or invalid"}`}
			case "invalid_grant_nested":
				row["refresh_error"] = map[string]any{"code": "invalid_grant", "http_status": 401, "message": `token refresh failed with status 401: {"error":{"code":"invalid_grant"}}`}
			case "invalid_grant_mixed":
				row["refresh_error"] = map[string]any{"code": "invalid_grant", "http_status": 400, "message": `token refresh failed with status 503: {"error":"invalid_grant"}`}
			case "once_401":
				delete(row, "refresh_error")
			case "old_event":
				row["renewal_event"].(map[string]any)["occurred_at"] = stamp.Add(-time.Hour)
			case "file_replaced_before_read":
				row["modtime"] = stamp.Add(time.Second)
			case "refresh_after_event":
				row["last_refresh"] = stamp.Add(time.Second)
			case "adoption_after_event":
				row["adopted_at"] = stamp.Add(time.Second)
			case "modtime_unconfirmed":
				delete(row, "modtime")
			case "other_source":
				row["note"] = "someone-else"
			case "refresh_unknown":
				row["refresh_error"] = map[string]string{"code": "refresh_outcome_unknown"}
			case "in_progress":
				row["status"] = "refreshing"
			}
			o, e := a.Observe(t.Context())
			if e != nil {
				t.Fatal(e)
			}
			r := o.Records[0]
			mu.Lock()
			second = true
			if mode == "another_grant" {
				file["refresh_token"] = "replacement-token"
			}
			if mode == "identity_changed" {
				file["chatgpt_user_id"] = "replacement-user"
			}
			if mode == "invalid_grant_unconfirmed_on_recheck" {
				row["refresh_error"].(map[string]any)["message"] = `token refresh failed with status 400: {"error":"invalid_request","error_description":"Referenced invalid_grant"}`
				if r.CleanupProof != "invalid_grant" {
					t.Error("the original renewal receipt was not recognized")
				}
			}
			mu.Unlock()
			ctx := context.Background()
			if mode == "fence" {
				ctx = WithBeforeSend(ctx, func() error { return errors.New("maintenance") })
			}
			e = a.Delete(ctx, r)
			want := ErrNotOwned
			switch mode {
			case "confirmed", "legacy_filename", "absent_generic", "invalid_grant", "invalid_grant_nested":
				want = nil
			case "delete_5xx", "delete_404", "lost_receipt":
				want = ErrOutcomeUnknown
			case "manager_denied", "delete_denied":
				want = ErrManagementForbidden
			case "delete_locked":
				want = ErrManagementLocked
			case "fence":
				want = ErrUnsent
			}
			if !errors.Is(e, want) {
				t.Fatalf("state=%s proof=%s want %v got %v", r.State, r.CleanupProof, want, e)
			}
			mu.Lock()
			n := deletes
			mu.Unlock()
			sent := want == nil || want == ErrOutcomeUnknown || mode == "delete_denied" || mode == "delete_locked"
			if (sent && n != 1) || (!sent && n != 0) {
				t.Fatalf("delete count=%d expected sent=%t", n, sent)
			}
			if (mode == "manager_denied" || sent) && errors.Is(e, ErrUnsent) == sent {
				t.Fatal("delete transport stage was lost", e)
			}
			if n == 1 {
				abs, err := a.(*cpaTarget).Absent(t.Context(), d.RemoteID)
				if mode == "absent_generic" {
					if abs || err == nil {
						t.Fatal("generic 404 accepted")
					}
				} else if err != nil || abs == (mode == "delete_denied" || mode == "delete_locked") {
					t.Fatal("failed to reconcile deletion")
				}
			}
		})
	}
}

func TestCPARejectsIncompletePageAndDuplicateAuthIndex(t *testing.T) {
	for _, kind := range []string{"truncated", "stale", "duplicate_index", "duplicate_name", "pagination_removed", "total_changed"} {
		t.Run(kind, func(t *testing.T) {
			a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != credentialsPath {
					t.Error("should have rejected list before probing")
					return
				}
				p, _ := strconv.Atoi(r.URL.Query().Get("page"))
				items := []map[string]any{}
				total := 101
				for i := (p - 1) * 100; i < min(total, p*100); i++ {
					items = append(items, cpaFile(i+1))
				}
				if p == 2 {
					switch kind {
					case "truncated":
						items = nil
					case "total_changed":
						total = 102
					case "duplicate_index":
						items[0]["auth_index"] = "index-1"
					case "duplicate_name":
						items[0]["name"] = "another-tool-1.json"
					}
				}
				m := map[string]any{"files": items, "page": p, "page_size": 100, "has_more": p == 1, "total": total, "observed_at": time.Now().UTC()}
				if kind == "pagination_removed" {
					delete(m, "has_more")
				}
				if kind == "stale" {
					m["observed_at"] = time.Now().UTC().Add(-time.Hour)
				}
				sendJSON(w, m)
			})
			if o, e := a.Observe(t.Context()); !errors.Is(e, ErrIncomplete) || o.Complete {
				t.Fatal("incomplete observation accepted")
			}
		})
	}
}

func TestCPAInvalidGrantIgnoresInconclusiveRefreshDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  any
		message string
	}{
		{"missing status", nil, `token refresh failed with status 400: {"error":"invalid_grant"}`},
		{"unexpected status", json.Number("429"), `token refresh failed with status 429: {"error":"invalid_grant"}`},
		{"mismatched status", json.Number("400"), `token refresh failed with status 503: {"error":"invalid_grant"}`},
		{"diagnostic mention", json.Number("400"), `token refresh failed with status 400: {"error":"invalid_request","error_description":"invalid_grant"}`},
		{"conditional text", json.Number("401"), `If token refresh failed with status 401: {"error":"invalid_grant"}`},
		{"truncated response", json.Number("400"), `token refresh failed with status 400: {"error":"invalid_grant"`},
		{"ambiguous response", json.Number("400"), `token refresh failed with status 400: {"error":"invalid_client","error":"invalid_grant"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if confirmedCPAInvalidGrant(map[string]any{"code": "invalid_grant", "http_status": tc.status, "message": tc.message}) {
				t.Error("inconclusive refresh reply was accepted as terminal proof")
			}
		})
	}
}

func TestDecimalWindowAndResetBoundary(t *testing.T) {
	now := time.Now()
	for val, want := range map[string]int{"0": 10000, "100": 0, "79.9999": 2000, "79.995": 2001, "79.996": 2000, "20": 8000, "1e2": 0} {
		if got, ok := remainingBP(json.Number(val)); !ok || got != want {
			t.Errorf("%s -> %d", val, got)
		}
	}
	for _, v := range []any{json.Number("-1"), json.Number("100.01"), "unlimited", nil} {
		if _, ok := remainingBP(v); ok {
			t.Fatalf("invalid window %v", v)
		}
	}
	if w := boundedWindow(json.Number("0"), now, now, now, "fixture"); w.Status != "stale" {
		t.Fatal("reset boundary")
	}
}

func TestCPAWindowExpiresAtTheEarlierReset(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, test := range []struct {
		name     string
		abs      any
		relative any
		status   string
	}{
		{"relative_zero", nil, 0, "stale"},
		{"elapsed_absolute", now.Add(-time.Hour).Unix(), 200, "stale"},
		{"invalid_absolute", "not-a-time", 200, "unknown"},
		{"invalid_relative", now.Add(time.Minute).Unix(), "100", "unknown"},
		{"valid", now.Add(time.Hour).Unix(), 60, "known"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := whamBody(1)
			short := mapping(mapping(m["rate_limit"])["primary_window"])
			if test.abs != nil {
				short["reset_at"] = test.abs
			}
			short["reset_after_seconds"] = test.relative
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			r := Record{AccountID: "shared-fixture", Source: "fixture_wham"}
			r.Short, r.Week = emptyWindows("missing", r.Source)
			applyWham(&r, raw, now)
			if r.Short.Status != test.status || r.Week.Status != "known" {
				t.Fatal("unverified reset changed measured capacity", r.Short, r.Week)
			}
			if test.name == "valid" && !r.Short.ValidUntil.Equal(now.Add(time.Minute)) {
				t.Fatal("earlier reset did not end validity")
			}
		})
	}
}

func TestForwardAgeCannotRefreshHealthOrAuthoriseDelete(t *testing.T) {
	for _, mode := range []string{"aged", "stale_date", "invalid_date", "latest", "missing_date"} {
		t.Run(mode, func(t *testing.T) {
			var inner map[string]any
			now := time.Now().UTC().Truncate(time.Second)
			inner = map[string]any{"Date": []any{now.Format(http.TimeFormat)}}
			switch mode {
			case "aged":
				inner["Age"] = []any{"3600"}
			case "stale_date":
				inner["Date"] = []any{now.Add(-time.Hour).Format(http.TimeFormat)}
			case "invalid_date":
				inner["Date"] = []any{"not a date"}
			case "missing_date":
				delete(inner, "Date")
			}
			stamp, direct := forwardTime(inner, now)
			if (mode == "latest") != direct {
				t.Fatal("terminal provenance")
			}
			if want := mode == "latest"; provedTime(stamp, now) != want {
				t.Fatal("observation freshness")
			}
			if mode == "aged" {
				a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == credentialsPath {
						cpaPage(w, r, []map[string]any{cpaFile(1)})
						return
					}
					value, _ := json.Marshal(whamBody(1))
					sendJSON(w, map[string]any{"header": inner, "body": string(value), "status_code": 200})
				})
				o, e := a.Observe(t.Context())
				if e != nil || len(o.Records) != 1 || o.Records[0].State != Stale {
					t.Fatal("old response labelled healthy")
				}
				b, _ := json.Marshal(o.Records[0].Week)
				if strings.Contains(string(b), "remainingBP") {
					t.Fatal("unmeasured stale value reported as zero")
				}
			}
		})
	}
}

func TestNoUsageProbeOnForeignClient(t *testing.T) {
	for _, location := range []string{"client", "id-token"} {
		t.Run(location, func(t *testing.T) {
			row := cpaFile(1)
			if location == "client" {
				row["client_id"] = "foreign-client"
			} else {
				row["id_token"].(map[string]any)["aud"] = "foreign-client"
			}
			a := cpaFixture(t, func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != credentialsPath {
					t.Error("foreign authorization probed")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				cpaPage(w, req, []map[string]any{row})
			})
			o, err := a.Observe(t.Context())
			if err != nil || len(o.Records) != 1 || o.Records[0].Reason != "oauth_scope_unconfirmed" {
				t.Fatal("unrelated grant not isolated", err)
			}
		})
	}
}
