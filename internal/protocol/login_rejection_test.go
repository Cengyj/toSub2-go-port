package protocol

import "testing"

func TestExplicitLoginRejectionRequiresStructuredEvidence(t *testing.T) {
	const password = "/api/accounts/password/verify"
	for _, tc := range []struct {
		name, path, body string
		status           int
		want             bool
	}{
		{"nested", password, `{"error":{"code":"account_deactivated"}}`, 403, true},
		{"direct", password, `{"code":"invalid_password"}`, 400, true},
		{"wrong-step", "/api/accounts/workspace/select", `{"code":"account_disabled"}`, 403, false},
		{"mfa", "/api/accounts/mfa/verify", `{"code":"invalid_password"}`, 400, false},
		{"hint", password, `{"error":{"code":"policy_unknown","message":"Try again if your account is disabled"}}`, 403, false},
		{"substring", password, `{"code":"possibly_account_disabled"}`, 403, false},
		{"plain", password, "account_disabled", 403, false},
		{"conflicting", password, `{"code":"unknown","error":{"code":"account_deleted"}}`, 403, false},
		{"duplicate", password, `{"code":"unknown","code":"account_deleted"}`, 403, false},
		{"rate-limit", password, `{"error":{"code":"account_disabled"}}`, 429, false},
		{"gateway", password, `{"code":"account_disabled"}`, 502, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := newHTTPError(tc.status, []byte(tc.body))
			if err.LoginRejected || err.explicitLoginRejection(tc.path) != tc.want {
				t.Fatal("unexpected rejection classification", err.Code)
			}
		})
	}
}
