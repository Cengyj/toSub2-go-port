package sub2api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/protocol"
)

func scopedResult(action string, id int, message string) map[string]any {
	item := map[string]any{"index": 1, "action": action}
	if id > 0 {
		item["account_id"] = id
	}
	if message != "" {
		item["message"] = message
	}
	res := map[string]any{"total": 1, "created": 0, "updated": 0, "failed": 0, "skipped": 0, "items": []any{item}}
	res[action] = 1
	return map[string]any{"code": 0, "data": res}
}

func TestScopedDispatchSendsOneGrantAndConfirmsEachAction(t *testing.T) {
	first := uploadFixtureAccount("one@example.test", "first-access")
	second := uploadFixtureAccount("two@example.test", "second-access")
	first["name"] = "oauth---one@example.test"
	second["name"] = "previous display name"
	first["concurrency"], first["priority"], first["auto_pause_on_expired"] = 0, 0, false
	first["extra"].(map[string]any)["openai_request_timezone"] = "America/Los_Angeles"
	first["extra"].(map[string]any)["leaked_option"] = "private-extension"
	first["credentials"].(map[string]any)["chatgpt_user_id"] = "first-member"
	first["credentials"].(map[string]any)["expires_at"] = "2035-01-02T08:00:00+08:00"
	first["credentials"].(map[string]any)["base_url"] = "https://untrusted.invalid"
	first["credentials"].(map[string]any)["model_mapping"] = map[string]string{"a": "b"}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts/21" {
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{"id": 21, "platform": "openai", "type": "oauth", "status": "active", "schedulable": true}})
			return
		}
		i := int(calls.Add(1))
		if r.Method != "POST" || r.URL.Path != "/"+scopedImportPath || r.Header.Get("x-api-key") != testScopedKey || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" || r.Header.Get("Idempotency-Key") != "operation-"+strconv.Itoa(i) {
			t.Errorf("unexpected scoped request %s %s", r.Method, r.URL.Path)
		}
		data, err := io.ReadAll(r.Body)
		var body map[string]any
		if err != nil || json.Unmarshal(data, &body) != nil {
			t.Error("invalid body")
			return
		}
		if body["update_existing"] != true || !reflect.DeepEqual(body["group_ids"], []any{}) || body["notes"] != "local-marker" || body["accounts"] != nil {
			t.Errorf("request contains wrong operation or scope")
		}
		for _, omit := range []string{"openai_request_timezone", "leaked_option", "untrusted.invalid", testScopedKey} {
			if strings.Contains(string(data), omit) {
				t.Errorf("unauthorized field escaped")
			}
		}
		var content map[string]any
		if err = json.Unmarshal([]byte(stringValue(body["content"])), &content); err != nil {
			t.Error(err)
			return
		}
		switch i {
		case 1:
			if body["name"] != "one@example.test" {
				t.Error("new account name must be the grant email")
			}
			if content["access_token"] != "first-access" || content["chatgpt_user_id"] != "first-member" || content["expires_at"] != "2035-01-02T00:00:00Z" || body["auto_pause_on_expired"] != false || body["concurrency"] != float64(0) || body["priority"] != float64(0) || !reflect.DeepEqual(body["credential_extras"], map[string]any{"model_mapping": map[string]any{"a": "b"}}) {
				t.Error("lost configured identity or explicit setting")
			}
			writeUploadFixture(t, w, scopedResult("created", 12, ""))
		case 2:
			if body["name"] != "two@example.test" {
				t.Error("updated account name must be the grant email")
			}
			if content["access_token"] != "second-access" {
				t.Error("mismatched credential")
			}
			writeUploadFixture(t, w, scopedResult("updated", 21, ""))
		default:
			t.Error("unexpected additional upload")
		}
	}))
	defer server.Close()
	gates, transfers := 0, 0
	cfg := Config{BaseURL: server.URL, APIKey: testScopedKey, BeforeAuthorizationSync: func(context.Context, map[string]any) error { gates++; return nil },
		StartGrantTransfer: func(context.Context, map[string]any) (func(error) error, error) {
			transfers++
			return func(uploadErr error) error {
				if uploadErr != nil {
					t.Error("accepted item marked as rejected")
				}
				return nil
			}, nil
		},
		ProjectUploadMarker: func(context.Context, map[string]any, string) (string, error) { return "local-marker", nil }}
	raw, err := New(cfg).UploadWithOptions(t.Context(), uploadFixturePayload(first, second), "operation")
	res := PublicUploadResult(raw)
	if err != nil || calls.Load() != 2 || gates != 4 || transfers != 2 || res["created"] != float64(1) || res["updated"] != float64(1) || res["success"] != float64(2) || !reflect.DeepEqual(res["account_ids"], []int64{12, 21}) {
		t.Fatal("scoped result", res, err)
	}
	projected, _ := json.Marshal(res)
	if strings.Contains(string(projected), "access") || strings.Contains(string(projected), "example.test") {
		t.Error("result exposed materials")
	}
}

func TestScopedImportUnknownOrRejectedStopsSequence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    any
		unknown bool
	}{
		{"http-401", 401, map[string]any{"message": "secret echo"}, false},
		{"http-403", 403, map[string]any{"message": "secret echo"}, false},
		{"request-timeout", 408, map[string]any{"message": "request timed out"}, true},
		{"idempotency-busy", 409, map[string]any{"reason": "IDEMPOTENCY_IN_PROGRESS"}, true},
		{"unknown-status", 499, map[string]any{"message": "closed"}, true},
		{"http-503", 503, map[string]any{"message": "secret echo"}, true},
		{"item-forbidden", 200, scopedResult("failed", 0, "操作未授权"), false},
		{"commit-unknown", 200, scopedResult("failed", 0, "账户服务暂不可用"), true},
		{"numeric-only", 200, map[string]any{"code": 0, "data": map[string]any{"created": 1}}, true},
		{"missing-resource", 200, scopedResult("created", 0, ""), true},
		{"conflicting-id", 200, scopedResult("failed", 12, "操作未授权"), true},
		{"unexpected-skip", 200, scopedResult("skipped", 0, "同批次重复导入项"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch calls.Add(1) {
				case 1:
					writeUploadFixture(t, w, scopedResult("created", 14, ""))
				case 2:
					w.WriteHeader(tc.status)
					writeUploadFixture(t, w, tc.body)
				default:
					t.Error("mutation replayed after error")
				}
			}))
			defer s.Close()
			payload := uploadFixturePayload(uploadFixtureAccount("one@example.test", "one"), uploadFixtureAccount("two@example.test", "two"), uploadFixtureAccount("three@example.test", "three"))
			var rejected []bool
			cfg := Config{BaseURL: s.URL, APIKey: testScopedKey, StartGrantTransfer: func(context.Context, map[string]any) (func(error) error, error) {
				return func(uploadErr error) error {
					rejected = append(rejected, uploadErr != nil && !IsMutationOutcomeUnknown(uploadErr))
					return nil
				}, nil
			}}
			raw, err := New(cfg).Upload(t.Context(), payload)
			if !reflect.DeepEqual(rejected, []bool{false, !tc.unknown}) {
				t.Errorf("item completion receipts %v", rejected)
			}
			pub := PublicUploadResult(raw)
			if err == nil || IsMutationOutcomeUnknown(err) != tc.unknown || pub["created"] != float64(1) || pub["success"] != float64(1) || pub["not_attempted"] != float64(1) || calls.Load() != 2 {
				t.Fatal("lost per-item outcome", pub, err)
			}
			if (pub["unknown"] == float64(1)) != tc.unknown || strings.Contains(SafeError(err), "secret echo") {
				t.Fatal("incorrect public outcome")
			}
		})
	}
}

func TestScopedImportPreflightAndOwnershipAreCheckedBeforeSend(t *testing.T) {
	for _, test := range []string{"wps-bps", "conflicting-claims", "invalid-expiry", "ownership", "revalidation", "unknown-source-multiplier"} {
		t.Run(test, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				writeUploadFixture(t, w, scopedResult("created", 11, ""))
			}))
			defer server.Close()
			first := uploadFixtureAccount("one@example.test", "one")
			second := uploadFixtureAccount("two@example.test", "two")
			cfg := Config{BaseURL: server.URL, APIKey: testScopedKey}
			switch test {
			case "wps-bps":
				second["credentials"].(map[string]any)["client_id"] = protocol.DefaultBPSClientID
			case "conflicting-claims":
				second["credentials"].(map[string]any)["client_id"] = "client"
				second["extra"].(map[string]any)["client_id"] = "another"
			case "invalid-expiry":
				second["credentials"].(map[string]any)["expires_at"] = "ambiguous-date"
			case "unknown-source-multiplier":
				second["rate_multiplier"] = 2
			case "ownership":
				cfg.BeforeScopedImport = func(context.Context, map[string]any) error { return errors.New("owned") }
			case "revalidation":
				attempts := 0
				cfg.BeforeAuthorizationSync = func(context.Context, map[string]any) error {
					attempts++
					if attempts == 3 {
						return &AuthorizationGateError{Reason: "authorization_changed"}
					}
					return nil
				}
			}
			_, err := New(cfg).Upload(t.Context(), uploadFixturePayload(first, second))
			if err == nil || IsMutationOutcomeUnknown(err) || calls.Load() != 0 {
				t.Fatalf("failed preflight contacted target: %d, %v", calls.Load(), err)
			}
		})
	}
}

func TestScopedImportValidatesExplicitLoadAndBillingFields(t *testing.T) {
	for _, test := range []struct {
		field   string
		value   any
		wantErr error
	}{
		{"load_factor", 0, errScopedLoadFactor},
		{"load_factor", json.Number("1"), nil},
		{"load_factor", json.Number("10000"), nil},
		{"load_factor", json.Number("10001"), errScopedLoadFactor},
		{"load_factor", "1", errScopedLoadFactor},
		{"rate_multiplier", json.Number("1.00"), nil},
		{"rate_multiplier", json.Number("1e0"), nil},
		{"rate_multiplier", json.Number("1.0000000000000000001"), errScopedBillingRate},
		{"rate_multiplier", json.Number("0"), errScopedBillingRate},
		{"rate_multiplier", "1", errScopedBillingRate},
	} {
		t.Run(fmt.Sprintf("%s-%v-%T", test.field, test.value, test.value), func(t *testing.T) {
			row := uploadFixtureAccount("one@example.test", "one")
			row[test.field] = test.value
			body, err := BuildScopedCodexImport(row, false)
			if !errors.Is(err, test.wantErr) || err == nil && body[test.field] == nil {
				t.Fatal("wrong explicit field conversion", err)
			}
		})
	}
	input := map[string]any{"baseUrl": "https://sub2.example.test", "adminApiKey": testScopedKey, "loadFactor": "0"}
	if _, _, err := ParseUploadSettings(input); !errors.Is(err, errScopedLoadFactor) {
		t.Fatal("zero load factor accepted in browser settings", err)
	}
}

func TestScopedReceiptRejectsConflictingCountsAndDuplicateFields(t *testing.T) {
	seed := scopedResult("updated", 22, "")
	for _, test := range []string{"top-code", "nonnumeric-id", "negative-id", "fractional-id", "extra-count", "different-index", "multi-item", "duplicate-json", "trailing-json", "bare-ok"} {
		t.Run(test, func(t *testing.T) {
			encoded, _ := json.Marshal(seed)
			var envelope map[string]any
			_ = decodeJSONNumbers(encoded, &envelope)
			data := envelope["data"].(map[string]any)
			item := data["items"].([]any)[0].(map[string]any)
			switch test {
			case "top-code":
				envelope["code"] = 3
			case "nonnumeric-id":
				item["account_id"] = "22"
			case "negative-id":
				item["account_id"] = -1
			case "fractional-id":
				item["account_id"] = json.Number("22.000000000000001")
			case "extra-count":
				data["created"] = 1
			case "different-index":
				item["index"] = 2
			case "multi-item":
				data["items"] = []any{item, item}
			case "bare-ok":
				envelope = map[string]any{"ok": true}
			}
			raw, _ := json.Marshal(envelope)
			if test == "duplicate-json" {
				raw = []byte(strings.Replace(string(raw), "\"action\":\"updated\"", "\"action\":\"updated\",\"action\":\"updated\"", 1))
			}
			if test == "trailing-json" {
				raw = append(raw, []byte(" null")...)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(raw) }))
			defer server.Close()
			res, err := New(Config{BaseURL: server.URL, APIKey: testScopedKey}).Upload(t.Context(), uploadFixturePayload(uploadFixtureAccount("one@example.test", "one")))
			if !IsMutationOutcomeUnknown(err) || PublicUploadResult(res)["unknown"] != float64(1) {
				t.Fatal("ambiguous receipt accepted", err)
			}
		})
	}
}

func TestScopedProxySelectorLoadsEveryPageAndRedactsSecrets(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := int(calls.Add(1))
		if r.URL.Path != "/api/v1/admin/proxies" || r.Header.Get("x-api-key") != testScopedKey || r.URL.Query().Get("page") != strconv.Itoa(p) || r.URL.Query().Get("page_size") != "100" {
			t.Error("unexpected proxy selector path")
		}
		items := []any{}
		for id := (p-1)*100 + 1; id <= min(102, p*100); id++ {
			items = append(items, map[string]any{"id": id, "name": fmt.Sprintf("proxy %d", id), "protocol": "http", "host": "local.invalid", "port": 8433, "status": "active", "password": "synthetic-private"})
		}
		writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{"items": items, "page": p, "page_size": 100, "total": 102, "pages": 2}})
	}))
	defer s.Close()
	v, err := New(Config{BaseURL: s.URL, APIKey: testScopedKey}).Proxies(t.Context())
	if err != nil || calls.Load() != 2 || len(v.([]map[string]any)) != 102 {
		t.Fatal("incomplete proxy list", err)
	}
	projection, _ := json.Marshal(v)
	if strings.Contains(string(projection), "synthetic-private") || strings.Contains(string(projection), "password") {
		t.Fatal("private proxy field exposed")
	}
}

func FuzzScopedImportReceipt(f *testing.F) {
	for _, act := range []string{"created", "updated", "failed"} {
		v, _ := json.Marshal(scopedResult(act, 18, ""))
		f.Add(string(v))
	}
	f.Add(`{"data":{"created":1,"items":[{}]}}`)
	f.Fuzz(func(t *testing.T, input string) {
		var v any
		if decodeJSONNumbers([]byte(input), &v) != nil {
			return
		}
		action, id, err := ParseScopedImportReceipt(v)
		if err == nil && (id <= 0 || action != "updated" && action != "created") {
			t.Fatal("unproven grant write returned success")
		}
	})
}
