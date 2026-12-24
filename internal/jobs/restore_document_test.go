package jobs

import (
	"encoding/json"
	"strings"
	"testing"
)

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
