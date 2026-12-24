package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/replenish"
)

func TestInventoryPolicyRejectsNullWithoutChangingSavedStrategy(t *testing.T) {
	for _, field := range []string{"enabled", "countEnabled", "quotaEnabled", "advanceEnabled", "refreshEnabled", "cleanupEnabled", "thresholdPercent", "cooldownMinutes", "sourceScope", "advancePercent", "preUploadReview"} {
		t.Run(field, func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			saveCPAFixture(t, s, "http://127.0.0.1:43991")
			p := replenish.DefaultPolicy()
			p.Enabled, p.QuotaEnabled = true, true
			p.ConfigRevision = s.inventoryConnection("cpa").Revision
			p, err := s.replenish.Save(t.Context(), "cpa", p)
			if err != nil {
				t.Fatal(err)
			}
			policyPath := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "cpa", "policy.json")
			before, err := os.ReadFile(policyPath)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err := json.Unmarshal(raw, &document); err != nil {
				t.Fatal(err)
			}
			document[field] = nil
			reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/cpa/policy", document, "test")
			after, err := os.ReadFile(policyPath)
			if reply.Code != http.StatusBadRequest || err != nil || !bytes.Equal(before, after) {
				t.Fatalf("null %s must reject before altering strategy: status=%d changed=%t err=%v", field, reply.Code, !bytes.Equal(before, after), err)
			}
		})
	}
}

func TestInventoryPolicyNullValidationPreservesOmittedCompatibilityFields(t *testing.T) {
	s := newManualInventoryTestServer(t)
	saveCPAFixture(t, s, "http://127.0.0.1:43991")
	p := replenish.DefaultPolicy()
	p.SourceScope = replenish.SourceProject
	p.PreUploadReview = replenish.PreUploadReview{Enabled: true, Count: 2, IntervalSeconds: 10}
	p.ConfigRevision = s.inventoryConnection("cpa").Revision
	p, err := s.replenish.Save(t.Context(), "cpa", p)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p)
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"preUploadReview", "sourceScope", "advanceVersion", "advanceEnabled", "lifetimeMinutes", "leadMinutes", "advancePercent", "cpaCleanupMode"} {
		delete(document, field)
	}
	// Unknown optional extension fields keep their established ignored behavior.
	document["futureOptionalSetting"] = nil
	document["thresholdPercent"] = 0
	reply := frontendRequest(s, http.MethodPut, "/api/inventory/targets/cpa/policy", document, "test")
	var got replenish.Policy
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &got) != nil || got.Revision != p.Revision+1 ||
		got.SourceScope != p.SourceScope || got.PreUploadReview != p.PreUploadReview || got.AdvanceVersion != p.AdvanceVersion ||
		got.AdvancePercent != p.AdvancePercent || got.CPACleanupMode != p.CPACleanupMode || got.ThresholdPercent != 0 {
		t.Fatalf("omission or explicit zero compatibility changed: status=%d policy=%+v", reply.Code, got)
	}
}
