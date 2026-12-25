package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"tosub2-go-port/internal/replenish"
)

func TestInventoryPolicyRequiresCompleteStrategy(t *testing.T) {
	s := newManualInventoryTestServer(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("policy edit contacted the CPA service")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()
	saveCPAFixture(t, s, target.URL)
	p := replenish.DefaultPolicyForTarget("cpa")
	p.Enabled, p.QuotaEnabled = true, true
	p.SourceScope = replenish.SourceProject
	p.PreUploadReview = replenish.PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 10}
	p.ConfigRevision = s.inventoryConnection("cpa").Revision
	p = saveInventoryPolicyV3(t, s, "cpa", false, p)
	before := poolV3FileBytes(t, s.poolMonitorFile())
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	reject := func(t *testing.T, change func(map[string]any)) {
		t.Helper()
		var document map[string]any
		if err := json.Unmarshal(raw, &document); err != nil {
			t.Fatal(err)
		}
		change(document)
		body := pipelinePoolPolicyBody(t, s, "cpa", false)
		body["inventoryPolicy"] = document
		reply := frontendRequest(s, http.MethodPost, "/api/pool-monitor", body, s.token)
		after := poolV3FileBytes(t, s.poolMonitorFile())
		got, err := s.replenish.ExportPolicy("cpa")
		if reply.Code != http.StatusBadRequest || !bytes.Equal(before, after) || err != nil || got != p {
			t.Fatalf("malformed strategy: HTTP %d, changed=%t, error=%v", reply.Code, !bytes.Equal(before, after), err)
		}
	}
	for _, field := range []string{"enabled", "countEnabled", "quotaEnabled", "advanceEnabled", "refreshEnabled", "cleanupEnabled",
		"thresholdPercent", "cooldownMinutes", "sourceScope", "sourcePreference", "advanceVersion", "lifetimeMinutes", "leadMinutes",
		"advancePercent", "cpaCleanupMode", "preUploadReview", "quotaBasis", "revision", "targetCount", "intervalMinutes",
		"roundLimit", "totalLimit", "cleanupLimit"} {
		t.Run("null/"+field, func(t *testing.T) {
			reject(t, func(doc map[string]any) { doc[field] = nil })
		})
		t.Run("missing/"+field, func(t *testing.T) {
			reject(t, func(doc map[string]any) { delete(doc, field) })
		})
	}
	for _, field := range []string{"enabled", "count", "intervalSeconds"} {
		t.Run("missing/preUploadReview/"+field, func(t *testing.T) {
			reject(t, func(doc map[string]any) { delete(doc["preUploadReview"].(map[string]any), field) })
		})
	}
	t.Run("unknown", func(t *testing.T) {
		reject(t, func(doc map[string]any) { doc["futureOptionalSetting"] = false })
	})
	t.Run("obsolete-group-id", func(t *testing.T) {
		reject(t, func(doc map[string]any) { doc["groupId"] = 7 })
	})
	p.ThresholdPercent = 0
	got := saveInventoryPolicyV3(t, s, "cpa", false, p)
	p.Revision++
	if got != p {
		t.Fatal("explicit zero threshold or unrelated policy fields changed")
	}
}
