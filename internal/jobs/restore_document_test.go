package jobs

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRecoveryNestedIdentityKeys(t *testing.T) {
	const automation = `"automation":{"cycleId":"cycle","childId":"child","purpose":"repair401","policyRevision":0,"target":"cpa","configRevision":"one"}`
	const receipts = `"totp_intent_receipts":{"IntentKey":{"resetIntentId":"reset-intent","operationId":"reset-operation","completed":true}}`
	decode := func(fields string) (*Job, bool) {
		return decodeJobRecord([]byte(`{"id":"active","email":"active@example.test",` + fields + `}`))
	}
	job, ok := decode(automation + "," + receipts + `,"vendor":{"ID":"other"}`)
	if !ok || job.Automation.ChildID != "child" || job.Automation.PolicyRevision != 0 ||
		job.TOTPIntentReceipts["IntentKey"] != (TOTPIntentReceipt{ResetIntentID: "reset-intent", OperationID: "reset-operation", Completed: true}) {
		t.Fatal("current operation or receipt changed")
	}
	for name, fields := range map[string]string{
		"lowercase-i":       `"totp_recovery_pendİng":true`,
		"case-fold":         `"ſtatus":"queued"`,
		"public-attempts":   `"attempts":2`,
		"public-error":      `"error":"synthetic"`,
		"automation-null":   `"automation":null`,
		"automation-empty":  `"automation":{}`,
		"automation-case":   strings.Replace(automation, "childId", "ChildID", 1),
		"automation-alias":  strings.Replace(automation, `"childId":"child"`, `"childId":"child","child_id":"child"`, 1),
		"revision-absent":   strings.Replace(automation, `"policyRevision":0,`, "", 1),
		"revision-null":     strings.Replace(automation, `"policyRevision":0`, `"policyRevision":null`, 1),
		"receipt-empty":     `"totp_intent_receipts":{"IntentKey":{}}`,
		"receipt-null":      `"totp_intent_receipts":{"IntentKey":null}`,
		"receipt-case":      strings.Replace(receipts, "resetIntentId", "ResetIntentID", 1),
		"receipt-operation": strings.Replace(receipts, "operationId", "operation_id", 1),
		"receipt-alias":     strings.Replace(receipts, `"completed":true`, `"completed":true,"Completed":false`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := decode(fields); ok {
				t.Fatal("noncanonical operation metadata accepted")
			}
		})
	}
}

func TestRecoverySubscriptionBindingKeys(t *testing.T) {
	digest := strings.Repeat("a", 64)
	binding := `{"authorizationDigest":"` + digest + `","accountId":"workspace"}`
	for name, raw := range map[string]string{
		"current":      binding,
		"account-case": strings.Replace(binding, "accountId", "AccountID", 1),
		"digest-case":  strings.Replace(binding, "authorizationDigest", "AuthorizationDigest", 1),
		"alias":        strings.Replace(binding, `"accountId":`, `"account_id":"other","accountId":`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			job, ok := decodeJobRecord([]byte(`{"id":"active","email":"active@example.test","plan_type":"pro",
				"subscription_plan_source":"chatgpt_accounts","subscription_plan_checked_at":"2026-11-01T00:00:00Z",
				"subscription_plan_binding":` + raw + `}`))
			if !ok || job.PlanType != "pro" {
				t.Fatal("a binding error discarded display history")
			}
			if name == "current" {
				if !validSubscriptionObservation(job) || job.SubscriptionPlanStale || job.subscriptionPlanDigest != digest || job.subscriptionPlanAccountID != "workspace" {
					t.Fatal("valid binding lost")
				}
			} else if !job.SubscriptionPlanStale || job.subscriptionPlanDigest != "" || job.subscriptionPlanAccountID != "" {
				t.Fatal("invalid binding was trusted")
			}
		})
	}
}

func TestRecoveryDocumentLegacyJSONBoundaries(t *testing.T) {
	// Recovery accepts opaque old metadata beyond the 64-level credential
	// limit, but still rejects ambiguous field names before map decoding.
	for _, tc := range []struct {
		name, extension string
		valid           bool
	}{
		{"deep metadata", strings.Repeat("[", 70) + "0" + strings.Repeat("]", 70), true},
		{"large number", "12345678901234567890e99999", true},
		{"invalid UTF8", "{\"\xff\":\"\xfe\"}", true},
		{"unpaired surrogate", `{"name":"\ud800"}`, true},
		{"case-sensitive extension", `{"vendor":1,"Vendor":2}`, true},
		{"replacement duplicate", "{\"\xff\":0,\"\\ufffd\":1}", false},
		{"escaped duplicate", `[{"vendor":1,"\u0076endor":2}]`, false},
		{"surrogate duplicate", `{"\ud800":0,"\udfff":1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"version":2,"jobs":[],"trash":[],"extension":` + tc.extension + "}")
			var got recoveryDocument
			err := json.Unmarshal(raw, &got)
			if tc.valid {
				if err != nil || string(got["extension"]) != tc.extension {
					t.Fatal("legacy extension rejected or rewritten", err)
				}
			} else if err == nil || err.Error() != "invalid or ambiguous job metadata" || got != nil {
				t.Fatal("ambiguous extension accepted or exposed before recovery")
			}
		})
	}
}
