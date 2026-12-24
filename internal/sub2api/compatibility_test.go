package sub2api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMonitorPermanentBlockClearsAfterExplicitSuccessfulAuthorization(t *testing.T) {
	for _, action := range []RepairAction{ActionStart, ActionBusy, ActionCooldown, ActionIneligible} {
		t.Run(string(action), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sub2api-monitor.json")
			initial := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, path)
			initial.markPermanent("account@example.com", "permanently unavailable")
			restored := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{Evaluate: func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
				return RepairDecision{Action: action, ClearPermanent: true}, nil
			}}, path)
			if decision := restored.decision(context.Background(), "account@example.com", nil); decision.Action != action {
				t.Fatalf("successful local authorization could not clear old block: %+v", decision)
			}
			again := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, path)
			if _, exists := again.State.Permanent["account@example.com"]; exists {
				t.Fatal("cleared permanent state returned after restart")
			}
		})
	}
}

func TestMonitorPermanentBlockRequiresExplicitValidEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		hook func(context.Context, string, []RemoteAccount) (RepairDecision, error)
	}{
		{"missing-hook", nil},
		{"no-evidence", func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
			return RepairDecision{Action: ActionStart}, nil
		}},
		{"still-blocked", func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
			return RepairDecision{Action: ActionBlocked, ClearPermanent: true}, nil
		}},
		{"missing-job", func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
			return RepairDecision{Action: ActionMissing, ClearPermanent: true}, nil
		}},
		{"unknown-action", func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
			return RepairDecision{Action: "unknown", ClearPermanent: true}, nil
		}},
		{"failed-evaluation", func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
			return RepairDecision{Action: ActionStart, ClearPermanent: true}, errors.New("fixture error")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sub2api-monitor.json")
			initial := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, path)
			initial.markPermanent("account@example.com", "permanently unavailable")
			restored := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{Evaluate: tc.hook}, path)
			if decision := restored.decision(context.Background(), "account@example.com", nil); decision.Action != ActionBlocked {
				t.Fatalf("block bypassed without successful local authorization: %+v", decision)
			}
			again := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, path)
			if _, exists := again.State.Permanent["account@example.com"]; !exists {
				t.Fatal("permanent state disappeared after restart")
			}
		})
	}
}

func TestMonitorUnblockingDoesNotDiscardCooldown(t *testing.T) {
	s := NewMonitorService(nil, MonitorConfig{Cooldown: time.Hour}, MonitorHooks{Evaluate: func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
		return RepairDecision{Action: ActionStart, ClearPermanent: true}, nil
	}}, filepath.Join(t.TempDir(), "sub2api-monitor.json"))
	s.markPermanent("account@example.com", "unavailable")
	s.markCooldown("account@example.com", "recent repair")
	if d := s.decision(context.Background(), "account@example.com", nil); d.Action != ActionCooldown {
		t.Fatalf("unblocking skipped current cooldown: %+v", d)
	}
	if _, exists := s.State.Permanent["account@example.com"]; exists {
		t.Fatal("successful authorization did not clear obsolete block")
	}
}

func TestProxyOptionsPreserveLegacyDefaultsAndRemoveCredentials(t *testing.T) {
	var data any
	if err := json.Unmarshal([]byte(`[{"id":"12","port":"1080","host":"proxy.example","username":"fixture-user","password":"fixture-secret"}]`), &data); err != nil {
		t.Fatal(err)
	}
	got := sanitizeProxies(data)
	if len(got) != 1 || got[0]["name"] != "代理 12" || got[0]["status"] != "active" || got[0]["port"] != int64(1080) {
		t.Fatalf("legacy proxy defaults missing: %v", got)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "fixture") || strings.Contains(string(b), "password") {
		t.Fatal("proxy credentials returned in option list")
	}
}

func TestScopedAccountPublicRequiresMatchingReceiptAndHidesPrivateFields(t *testing.T) {
	const row = `{"id":7,"status":"error","type":"oauth","platform":"openai","name":"ACCOUNT@example.com","notes":"private-note","credentials":{"model_mapping":{"private-model":"private-destination"}},"group_ids":[3]}`
	for _, tc := range []struct {
		name, body string
		success    bool
	}{
		{"scoped", `{"code":0,"data":` + row + `}`, true},
		{"bare-account", row, false},
		{"missing-code", `{"data":` + row + `}`, false},
		{"different-id", `{"code":0,"data":` + strings.Replace(row, `"id":7`, `"id":8`, 1) + `}`, false},
		{"different-type", `{"code":0,"data":` + strings.Replace(row, `"oauth"`, `"apikey"`, 1) + `}`, false},
		{"different-platform", `{"code":0,"data":` + strings.Replace(row, `"openai"`, `"anthropic"`, 1) + `}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, tc.body) }))
			defer server.Close()
			got, err := New(Config{BaseURL: server.URL, APIKey: testScopedKey}).AccountPublic(t.Context(), "7")
			if (err == nil) != tc.success {
				t.Fatal("invalid scoped account receipt handling", got, err)
			}
			if tc.success && !reflect.DeepEqual(got, map[string]any{"id": int64(7), "status": "error", "groupIds": []int{3}}) {
				t.Fatal("public account details contain untrusted or misbound metadata")
			}
		})
	}
}

func TestAccountIdentityPrefersCredentialEmail(t *testing.T) {
	a := map[string]any{"email": "unrelated@example.com", "name": "another@example.com", "credentials": map[string]any{"email": "  ACCOUNT@example.com  "}}
	if AccountEmail(a) != "account@example.com" {
		t.Fatal("public display email displaced credential identity")
	}
}

func TestRemoteIntegerIDsMustBeExactAndSafe(t *testing.T) {
	for _, value := range []any{1.5, math.Inf(1), math.NaN(), float64(1 << 53), int64(1 << 53), -1, "1.5", "9223372036854775808", json.Number("1.5")} {
		if got := intValue(value); got != 0 {
			t.Errorf("unsafe ID %v became %d", value, got)
		}
	}
	for _, value := range []any{1, int64(1), float64(1), " 1 ", json.Number("1")} {
		if intValue(value) != 1 {
			t.Errorf("valid ID %v rejected", value)
		}
	}
}
