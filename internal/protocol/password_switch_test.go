package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/transport"
)

// The provider's email page is a passwordless-login choice only when the
// current server session explicitly advertises both the mode and password.
// Its password link changes the SPA route; it does not start another login
// transaction or require a GET of the password page.
func passwordSwitchSessionFixture(email string) map[string]any {
	return map[string]any{"client_auth_session": map[string]any{
		"session_id":              "private-current-session",
		"email":                   email,
		"email_verification_mode": "passwordless_login",
		"login_methods":           []any{map[string]any{"type": "passwordless_otp"}, map[string]any{"type": "password"}},
	}}
}

func emailOnlySessionFixture(email string) map[string]any {
	p := passwordSwitchSessionFixture(email)
	p["client_auth_session"].(map[string]any)["login_methods"] = []any{map[string]any{"type": "passwordless_otp"}}
	return p
}

func TestPasswordLoginUsesEmailWhenCurrentSessionHasNoPasswordMethod(t *testing.T) {
	h := newRecoveryHarness(t)
	f := h.flow
	f.Options.Password = "saved-synthetic-password"
	declarations, inputs, baselines := 0, 0, 0
	f.Options.BeforeEmailOTP = func(context.Context) error { baselines++; return nil }
	f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
		inputs++
		if stage != "email_otp" || declarations != 1 || !strings.Contains(prompt, "尚未提交密码") {
			t.Fatal("explicit email-only session did not retain normal email verification")
		}
		return "123456", nil
	}
	h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
		switch pathOf(r.URL) {
		case "/api/accounts/client_auth_session_dump":
			declarations++
			return fixtureJSON(emailOnlySessionFixture(f.Options.Email)), nil, true
		case "/api/accounts/password/verify":
			t.Fatal("submitted a password without a current password login method")
		}
		return nil, nil, false
	}
	if _, err := f.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if declarations != 1 || inputs != 1 || baselines != 1 || f.web["loginMethod"] != "email_otp" {
		t.Fatal("email-only fallback changed the mailbox baseline or login method")
	}
}

func TestPasswordLoginSwitchUsesCurrentSessionDeclaration(t *testing.T) {
	h := newRecoveryHarness(t)
	f := h.flow
	f.Options.Password = " synthetic-password-with-spaces "
	const emailURL = "https://auth.example/email-verification?state=private-initial-state&auth_page=private-initial-page"
	const passwordURL = "https://auth.example/log-in/password?auth_page=private-initial-page"
	declarations, verifies, commits, starts := 0, 0, 0, 0
	f.Options.BeforeEmailOTP = func(context.Context) error { return nil }
	f.Options.EmailOTPRequested = func(time.Time) { t.Fatal("announced an email challenge before switching") }
	f.Options.Input = func(context.Context, string, string) (string, error) {
		t.Fatal("requested a code despite the session's password choice")
		return "", context.Canceled
	}
	f.Options.PasswordVerified = func(_ context.Context, password string) error {
		commits++
		if verifies != 1 || password != f.Options.Password {
			t.Fatal("committed a changed or unverified password")
		}
		return nil
	}
	f.Options.Event = func(_, _, prompt string) {
		if strings.Contains(prompt, "private-") || strings.Contains(prompt, "synthetic-password") || strings.Contains(prompt, f.Options.Email) {
			t.Fatal("password switch exposed private login material")
		}
	}
	h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
		switch pathOf(r.URL) {
		case "/api/auth/signin/openai":
			starts++
		case "/authorize":
			return fixtureRedirect(emailURL), nil, true
		case emailVerificationPath:
			f.Client.Jar.Set(transport.Cookie{Name: "switch-session", Value: "private-session", Domain: "auth.example", Path: "/", HostOnly: true, Secure: true})
			return response(http.StatusOK, "email verification page"), nil, true
		case "/api/accounts/client_auth_session_dump":
			declarations++
			if r.Method != http.MethodGet || r.URL != f.Options.AuthBase+"/api/accounts/client_auth_session_dump" || r.Headers.Get("Referer") != emailURL || r.Headers.Get("OpenAI-Auth-Page") != "private-initial-page" || f.Client.Jar.Value("switch-session", r.URL) != "private-session" {
				t.Fatal("session declaration was read outside the current login session")
			}
			return fixtureJSON(passwordSwitchSessionFixture(f.Options.Email)), nil, true
		case "/log-in/password":
			t.Fatal("SPA password choice unexpectedly navigated to a new server page")
		case "/api/accounts/password/verify":
			verifies++
			var body map[string]any
			if err := json.Unmarshal(r.Body, &body); err != nil {
				t.Fatal(err)
			}
			if declarations != 1 || r.Headers.Get("Referer") != passwordURL || r.Headers.Get("OpenAI-Auth-Page") != "private-initial-page" || body["password"] != f.Options.Password || f.Client.Jar.Value("switch-session", r.URL) != "private-session" {
				t.Fatal("password was sent outside the declared route and current session")
			}
			return fixtureJSON(map[string]any{"continue_url": "https://chat.example/web-callback"}), nil, true
		case "/api/accounts/email-otp/validate", "/api/accounts/email-otp/resend", "/api/accounts/email-otp/send", "/api/accounts/passwordless/send-otp":
			t.Fatal("switch unexpectedly submitted, sent or resent an email code")
		}
		return nil, nil, false
	}
	if _, err := f.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if starts != 1 || declarations != 1 || verifies != 1 || commits != 1 || h.oauthRequests != 1 || h.tokenRequests != 1 || f.web["loginMethod"] != "password" {
		t.Fatalf("starts=%d declarations=%d verifies=%d commits=%d oauth=%d tokens=%d method=%v", starts, declarations, verifies, commits, h.oauthRequests, h.tokenRequests, f.web["loginMethod"])
	}
}

func TestPasswordLoginSwitchRejectsMissingOrConflictingSessionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"no-session", func(p map[string]any) { delete(p, "client_auth_session") }},
		{"null-session", func(p map[string]any) { p["client_auth_session"] = nil }},
		{"missing-session-id", func(p map[string]any) { delete(p["client_auth_session"].(map[string]any), "session_id") }},
		{"empty-session-id", func(p map[string]any) { p["client_auth_session"].(map[string]any)["session_id"] = "" }},
		{"wrong-email", func(p map[string]any) { p["client_auth_session"].(map[string]any)["email"] = "other@synthetic.invalid" }},
		{"missing-email", func(p map[string]any) { delete(p["client_auth_session"].(map[string]any), "email") }},
		{"missing-mode", func(p map[string]any) { delete(p["client_auth_session"].(map[string]any), "email_verification_mode") }},
		{"signup-email", func(p map[string]any) {
			p["client_auth_session"].(map[string]any)["email_verification_mode"] = "signup"
		}},
		{"step-up-email", func(p map[string]any) {
			p["client_auth_session"].(map[string]any)["email_verification_mode"] = "step_up"
		}},
		{"reauthentication-email", func(p map[string]any) {
			p["client_auth_session"].(map[string]any)["email_verification_mode"] = "reauthentication"
		}},
		{"missing-methods", func(p map[string]any) { delete(p["client_auth_session"].(map[string]any), "login_methods") }},
		{"empty-methods", func(p map[string]any) { p["client_auth_session"].(map[string]any)["login_methods"] = []any{} }},
		{"only-passkey", func(p map[string]any) {
			p["client_auth_session"].(map[string]any)["login_methods"] = []any{map[string]any{"type": "passkey"}}
		}},
		{"string-method", func(p map[string]any) { p["client_auth_session"].(map[string]any)["login_methods"] = []any{"password"} }},
		{"wrong-method-field", func(p map[string]any) {
			p["client_auth_session"].(map[string]any)["login_methods"] = []any{map[string]any{"connection": "password"}}
		}},
		{"explicit-rejection", func(p map[string]any) { p["success"] = false }},
		{"error-with-session", func(p map[string]any) { p["error"] = map[string]any{"code": "access_denied"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecoveryHarness(t)
			f := h.flow
			f.Options.Password = "private-password"
			declarations := 0
			f.Options.Input = func(context.Context, string, string) (string, error) {
				t.Fatal("asked for a code after switch failure")
				return "", context.Canceled
			}
			f.Options.PasswordVerified = func(context.Context, string) error { t.Fatal("saved an unverified password"); return nil }
			f.Options.EmailOTPRequested = func(time.Time) { t.Fatal("announced an email challenge after switch failure") }
			h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
				switch pathOf(r.URL) {
				case "/api/accounts/client_auth_session_dump":
					declarations++
					reply := passwordSwitchSessionFixture(f.Options.Email)
					tc.mutate(reply)
					return fixtureJSON(reply), nil, true
				case "/log-in/password", "/api/accounts/password/verify", "/api/accounts/email-otp/validate", "/api/accounts/email-otp/resend", "/api/accounts/email-otp/send":
					t.Fatal("used a login method without a matching session declaration")
				}
				return nil, nil, false
			}
			_, err := f.Run(t.Context())
			var receipt *authenticationReceiptError
			if !errors.As(err, &receipt) || receipt.code != "PASSWORD_LOGIN_UNAVAILABLE" || declarations != 1 || strings.Contains(err.Error(), "private-") || h.oauthRequests != 0 {
				t.Fatalf("unavailable switch did not stop cleanly: declarations=%d err=%v", declarations, err)
			}
		})
	}
}

func TestPasswordLoginSwitchDoesNotReadSessionFromUntrustedEmailPage(t *testing.T) {
	for _, tc := range []struct {
		name, location string
		status         int
	}{
		{"foreign-origin", "https://other.example/email-verification", http.StatusOK},
		{"incomplete-redirect", "https://auth.example/email-verification", http.StatusFound},
		{"empty-page", "https://auth.example/email-verification", http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecoveryHarness(t)
			f := h.flow
			f.Options.Password = "private-password"
			f.Options.Input = func(context.Context, string, string) (string, error) {
				t.Fatal("asked for input on an untrusted page")
				return "", context.Canceled
			}
			h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
				switch pathOf(r.URL) {
				case "/authorize":
					return fixtureRedirect(tc.location), nil, true
				case emailVerificationPath:
					return response(tc.status, "email verification"), nil, true
				case "/api/accounts/client_auth_session_dump", "/api/accounts/password/verify":
					t.Fatal("used an untrusted email page to start a password choice")
				}
				return nil, nil, false
			}
			_, err := f.Run(t.Context())
			var receipt *authenticationReceiptError
			if !errors.As(err, &receipt) || receipt.code != "EMAIL_VERIFICATION_STEP_UNKNOWN" || h.oauthRequests != 0 {
				t.Fatalf("untrusted page advanced login: %v", err)
			}
		})
	}
}

func TestPasswordLoginSwitchReadFailureNeverSubmitsCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reply  *transport.Response
		cancel bool
	}{
		{name: "forbidden", reply: response(http.StatusForbidden, `{"error":{"code":"access_denied","message":"private-server-message"}}`)},
		{name: "invalid-json", reply: response(http.StatusOK, "private-invalid-json")},
		{name: "no-content", reply: response(http.StatusNoContent, "")},
		{name: "ambiguous-json", reply: response(http.StatusOK, `{"client_auth_session":null,"client_auth_session":{"session_id":"private-id"}}`)},
		{name: "canceled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecoveryHarness(t)
			f := h.flow
			f.Options.Password = "private-password"
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			declarations := 0
			f.Options.Input = func(context.Context, string, string) (string, error) {
				t.Fatal("asked for input after a failed session read")
				return "", context.Canceled
			}
			f.Options.PasswordVerified = func(context.Context, string) error {
				t.Fatal("saved a password after a failed session read")
				return nil
			}
			f.Options.EmailOTPRequested = func(time.Time) { t.Fatal("fell back to email after a failed session read") }
			h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
				switch pathOf(r.URL) {
				case "/api/accounts/client_auth_session_dump":
					declarations++
					if tc.cancel {
						cancel()
						return nil, context.Canceled, true
					}
					return tc.reply, nil, true
				case "/log-in/password", "/api/accounts/password/verify", "/api/accounts/email-otp/validate", "/api/accounts/email-otp/resend", "/api/accounts/email-otp/send":
					t.Fatal("submitted credentials after a failed session read")
				}
				return nil, nil, false
			}
			_, err := f.Run(ctx)
			if err == nil || tc.cancel && !errors.Is(err, context.Canceled) || declarations != 1 || h.oauthRequests != 0 || strings.Contains(err.Error(), "private-") {
				t.Fatalf("declarations=%d oauth=%d err=%v", declarations, h.oauthRequests, err)
			}
		})
	}
}

func TestPasswordLoginWithoutSavedPasswordKeepsTheEmailChoice(t *testing.T) {
	h := newRecoveryHarness(t)
	f := h.flow
	emailInputs, baseline, challenges := 0, 0, 0
	f.Options.BeforeEmailOTP = func(context.Context) error { baseline++; return nil }
	f.Options.EmailOTPRequested = func(time.Time) { challenges++ }
	f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
		emailInputs++
		if stage != "email_otp" || !strings.Contains(prompt, "尚未提交密码") {
			t.Fatal("automatic flow changed the provider's selected email challenge")
		}
		return "123456", nil
	}
	h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
		switch pathOf(r.URL) {
		case "/api/accounts/client_auth_session_dump", "/log-in/password", "/api/accounts/password/verify":
			t.Fatal("switched to password without a saved password")
		}
		return nil, nil, false
	}
	if _, err := f.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if emailInputs != 1 || baseline != 1 || challenges != 1 || f.web["loginMethod"] != "email_otp" {
		t.Fatalf("inputs=%d baseline=%d challenges=%d method=%v", emailInputs, baseline, challenges, f.web["loginMethod"])
	}
}

func TestPasswordLoginSwitchRetainsLaterEmailAndMFA(t *testing.T) {
	for _, next := range []string{"email", "mfa"} {
		t.Run(next, func(t *testing.T) {
			h := newRecoveryHarness(t)
			f := h.flow
			f.Options.Password = "synthetic-saved-password"
			declarations, passwords, commits, inputs, emailChallenges, validations, issued := 0, 0, 0, 0, 0, 0, 0
			f.Options.BeforeEmailOTP = func(context.Context) error { return nil }
			f.Options.PasswordVerified = func(context.Context, string) error { commits++; return nil }
			f.Options.EmailOTPRequested = func(time.Time) { emailChallenges++ }
			f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
				inputs++
				if commits != 1 || inputs != 1 || next == "email" && (stage != "email_otp" || !strings.Contains(prompt, "密码已通过")) || next == "mfa" && stage != "totp" {
					t.Fatal("password switch bypassed or mislabeled a later security check")
				}
				return "123456", nil
			}
			h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
				switch pathOf(r.URL) {
				case "/api/accounts/client_auth_session_dump":
					declarations++
					if passwords != 0 || declarations != 1 {
						t.Fatal("switched a mandatory post-password email verification")
					}
					return fixtureJSON(passwordSwitchSessionFixture(f.Options.Email)), nil, true
				case "/log-in/password":
					t.Fatal("SPA password choice unexpectedly navigated to a new server page")
				case "/api/accounts/password/verify":
					passwords++
					if next == "email" {
						return fixtureJSON(map[string]any{"page": map[string]any{"type": "email_otp_verification"}, "continue_url": "https://auth.example/email-verification?auth_page=private-next-page"}), nil, true
					}
					return fixtureJSON(map[string]any{"page": map[string]any{"type": "mfa_challenge"}, "continue_url": "https://auth.example/mfa-challenge/fixture-factor?auth_page=private-next-page", "oai-client-auth-session": map[string]any{"mfa_factors": []any{loginTOTPFactor("fixture-factor")}}}), nil, true
				case "/api/accounts/email-otp/resend", "/api/accounts/email-otp/send":
					t.Fatal("automatically sent or resent the mandatory email challenge")
				case "/api/accounts/mfa/issue_challenge":
					issued++
					if r.Headers.Get("OpenAI-Auth-Page") != "private-next-page" {
						t.Fatal("MFA challenge lost the new authentication page")
					}
					return fixtureJSON(map[string]any{}), nil, true
				case "/api/accounts/email-otp/validate", "/api/accounts/mfa/verify":
					validations++
					if r.Headers.Get("OpenAI-Auth-Page") != "private-next-page" {
						t.Fatal("additional verification lost the new authentication page")
					}
					if (next == "email") != strings.Contains(r.URL, "/email-otp/") {
						t.Fatal("verified the wrong follow-up challenge")
					}
					return fixtureJSON(map[string]any{"continue_url": "https://chat.example/web-callback"}), nil, true
				}
				return nil, nil, false
			}
			if _, err := f.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			if declarations != 1 || passwords != 1 || commits != 1 || inputs != 1 || validations != 1 || (emailChallenges == 1) != (next == "email") || (issued == 1) != (next == "mfa") || f.web["loginMethod"] != "password" {
				t.Fatalf("declarations=%d passwords=%d commits=%d inputs=%d validations=%d email=%d mfa=%d method=%v", declarations, passwords, commits, inputs, validations, emailChallenges, issued, f.web["loginMethod"])
			}
		})
	}
}
