package sub2api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
)

func TestScopedMonitorCannotReloginFromDisplayName(t *testing.T) {
	for _, excluded := range [][]string{nil, {"unknown"}, {"pro"}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || q.Get("platform") != "openai" || q.Get("type") != "oauth" || q.Get("status") != "error" {
				t.Errorf("unexpected monitor query with exclusions %v: %s %s", excluded, r.Method, r.URL.RequestURI())
				http.Error(w, "unexpected request", http.StatusBadRequest)
				return
			}
			writeUploadFixture(t, w, map[string]any{"code": 0, "data": map[string]any{"items": []any{
				map[string]any{"id": 1, "name": "owner@example.test", "status": "error", "platform": "openai", "type": "oauth", "group_ids": []int{2}, "credentials": map[string]any{"model_mapping": map[string]any{}}},
				map[string]any{"id": 2, "name": "owner@example.test", "status": "error", "platform": "openai", "type": "oauth", "group_ids": []int{5}},
			}, "page": 1, "page_size": 100, "total": 2}})
		}))
		cfg := MonitorConfig{BaseURL: server.URL, Enabled: true, GroupIDs: []int{2}, ExcludedPlanTypes: excluded}
		s := NewMonitorService(New(Config{BaseURL: server.URL, APIKey: testScopedKey}), cfg, MonitorHooks{
			Evaluate: func(context.Context, string, []RemoteAccount) (RepairDecision, error) {
				t.Fatal("redacted name authorized repair evaluation")
				return RepairDecision{}, nil
			},
			StartRepair: func(context.Context, string, []RemoteAccount) error { t.Fatal("started a relogin"); return nil },
		}, "")
		sum, err := s.Check(t.Context(), "timer")
		server.Close()
		if err != nil || sum.Ineligible != 1 || sum.Checked != 2 || sum.OutsideGroups != 1 || sum.Started != 0 || sum.Error != "" || sum.RepairLimitation != ErrScopedRepairIdentity.Error() {
			t.Fatal("redacted scoped state", sum, err)
		}
	}
}

func TestMonitorPlanConfigPersistsAndOwnsSlices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "monitor.json")
	values := []string{" PLUS ", "business", "team", "unknown", "bogus", "", "go", "education"}
	s := NewMonitorService(nil, MonitorConfig{ExcludedPlanTypes: values}, MonitorHooks{}, path)
	values[0] = "free"
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	restored := NewMonitorService(nil, MonitorConfig{}, MonitorHooks{}, path)
	want := []string{"plus", "team", "unknown", "go", "edu"}
	if got := restored.Configuration().ExcludedPlanTypes; !reflect.DeepEqual(got, want) {
		t.Fatalf("restored=%v", got)
	}
	copy := restored.Configuration()
	copy.ExcludedPlanTypes[0] = "free"
	state := restored.PublicState()
	state.ExcludedPlanTypes[0] = "free"
	if !reflect.DeepEqual(restored.Configuration().ExcludedPlanTypes, want) {
		t.Fatal("caller mutated stored exclusions")
	}
	if err := restored.Configure(nil, MonitorConfig{}, MonitorHooks{}); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(restored.PublicState())
	var public map[string]any
	_ = json.Unmarshal(data, &public)
	if got, ok := public["excludedPlanTypes"].([]any); !ok || len(got) != 0 {
		t.Fatal("cleared exclusions must be a JSON array")
	}
}
