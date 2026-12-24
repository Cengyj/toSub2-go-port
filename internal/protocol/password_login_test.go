package protocol

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/transport"
)

func TestPasswordLoginStopsBeforeUnconfirmedPages(t *testing.T) {
	for _, tc := range []struct {
		name, location, want string
		status               int
	}{
		{"email-first", "https://auth.example/email-verification?state=private-state", "PASSWORD_LOGIN_UNAVAILABLE", 200},
		{"untrusted-email", "https://other.example/email-verification", "EMAIL_VERIFICATION_STEP_UNKNOWN", 200},
		{"untrusted-password", "https://other.example/log-in/password", "PASSWORD_LOGIN_UNAVAILABLE", 200},
		{"empty-password-page", "https://auth.example/log-in/password", "PASSWORD_LOGIN_UNAVAILABLE", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecoveryHarness(t)
			f := h.flow
			f.Options.Password = "saved-synthetic-password"
			started, announced := 0, 0
			f.Options.BeforeEmailOTP = func(context.Context) error { return nil }
			f.Options.EmailOTPRequested = func(time.Time) { t.Fatal("announced an email challenge") }
			f.Options.Input = func(context.Context, string, string) (string, error) {
				t.Fatal("unexpected input")
				return "", context.Canceled
			}
			f.Options.PasswordVerified = func(context.Context, string) error { t.Fatal("unexpected password commit"); return nil }
			f.Options.Event = func(stage, status, prompt string) {
				if stage == "login" && strings.Contains(prompt, "密码登录") {
					announced++
				}
				if stage == "email_otp_requested" || stage == "email_otp" || stage == "auth_expired" || strings.Contains(prompt, "private-") {
					t.Fatalf("unexpected event: %s", stage)
				}
			}
			h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
				if pathOf(r.URL) == "/authorize" {
					started++
					return fixtureRedirect(tc.location), nil, true
				}
				if started > 0 && r.URL == tc.location {
					return response(tc.status, "fixture"), nil, true
				}
				if tc.name == "email-first" && pathOf(r.URL) == "/api/accounts/client_auth_session_dump" && r.Method == http.MethodGet {
					return fixtureJSON(map[string]any{"client_auth_session": map[string]any{
						"session_id": "fixture-session", "email": f.Options.Email,
						"email_verification_mode": "passwordless_login",
					}}), nil, true
				}
				if started > 0 {
					t.Fatal("unexpected follow-up after provider chose a different first step")
				}
				return nil, nil, false
			}
			_, err := f.Run(t.Context())
			var receipt *authenticationReceiptError
			if !errors.As(err, &receipt) || receipt.code != tc.want || strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), f.Options.Password) || started != 1 || announced != 1 || h.oauthRequests != 0 || h.tokenRequests != 0 {
				t.Fatalf("unexpected result: starts=%d announcements=%d err=%v", started, announced, err)
			}
			if tc.name == "email-first" && (!strings.Contains(receipt.message, "邮箱验证页") || !strings.Contains(receipt.message, "未提交密码")) {
				t.Fatal("no explanation for the selected mode")
			}
		})
	}
}

func TestPasswordLoginRetainsAdditionalVerification(t *testing.T) {
	for _, additional := range []bool{false, true} {
		h := newRecoveryHarness(t)
		f := h.flow
		f.Options.Password = "synthetic-password-only"
		baseline, verify, commits, challenge, inputs := 0, 0, 0, 0, 0
		f.Options.BeforeEmailOTP = func(context.Context) error { baseline++; return nil }
		f.Options.PasswordVerified = func(_ context.Context, s string) error {
			if s != f.Options.Password {
				t.Fatal("confirmed another password")
			}
			commits++
			return nil
		}
		f.Options.EmailOTPRequested = func(time.Time) { challenge++ }
		f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
			inputs++
			if stage != "email_otp" || commits != 1 || !strings.Contains(prompt, "密码已通过") {
				t.Fatal("incorrect post-password challenge")
			}
			return "", context.Canceled
		}
		h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
			switch pathOf(r.URL) {
			case "/authorize":
				return fixtureRedirect("https://auth.example/log-in/password"), nil, true
			case "/log-in/password":
				return response(200, "fixture"), nil, true
			case "/api/accounts/password/verify":
				verify++
				if additional {
					return fixtureJSON(map[string]any{"page": map[string]any{"type": "email_verification"}}), nil, true
				}
				return fixtureJSON(map[string]any{"continue_url": "https://chat.example/web-callback"}), nil, true
			case "/api/accounts/email-otp/validate", "/api/accounts/email-otp/resend":
				t.Fatal("unexpected email submission")
			}
			return nil, nil, false
		}
		_, err := f.LoginWeb(t.Context())
		if verify != 1 || commits != 1 || baseline != 1 || inputs != challenge || (additional && (inputs != 1 || !errors.Is(err, context.Canceled))) || (!additional && (inputs != 0 || err != nil)) {
			t.Fatalf("additional=%v verify=%d commits=%d mailbox=%d challenge=%d inputs=%d err=%v", additional, verify, commits, baseline, challenge, inputs, err)
		}
	}
}
