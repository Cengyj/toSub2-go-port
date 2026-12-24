package protocol

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/transport"
)

// Use the same saved inputs in every case. The response for this operation,
// not the saved login mode, determines whether a mailbox prompt is appropriate.
func TestWebEmailVerificationUsesCurrentLoginEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, passwordReply, reason string
	}{
		{"direct", "", "尚未提交密码"},
		{"after-password", `{"page":{"type":"email_verification"},"continue_url":"https://auth.example/email-verification?state=private-query"}`, "密码已通过"},
		{"after-password-page-only", `{"page":{"type":"email_verification"}}`, "密码已通过"},
		{"after-password-otp-type", `{"page":{"type":"email_otp_verification"},"continue_url":"https://auth.example/email-verification"}`, "密码已通过"},
		{"after-password-otp-type-only", `{"page":{"type":"email_otp_verification"}}`, "密码已通过"},
		{"after-password-url-only", `{"continue_url":"/email-verification"}`, "密码已通过"},
		{"after-password-nested-url", `{"page":{"payload":{"url":"https://auth.example:443/email-verification"}}}`, "密码已通过"},
		{"password-only", `{"continue_url":"https://chat.example/web-callback"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecoveryHarness(t)
			f := h.flow
			f.Options.Password, f.Options.TOTPSecret = "private-password", "private-seed"
			var messages []string
			passwords, saved, requests, inputs, validations := 0, 0, 0, 0, 0
			f.Options.PasswordVerified = func(context.Context, string) error { saved++; return nil }
			f.Options.EmailOTPRequested = func(time.Time) { requests++ }
			f.Options.Event = func(stage, _, message string) {
				if strings.Contains(message, "private-") || strings.Contains(message, "123456") || strings.Contains(message, f.Options.Email) {
					t.Fatal("login material reached a public message")
				}
				if stage == "email_otp_requested" {
					messages = append(messages, message)
				}
			}
			f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
				inputs++
				if stage != "email_otp" || inputs != 1 || !strings.Contains(prompt, tc.reason) {
					t.Fatalf("unexpected prompt %s %q", stage, prompt)
				}
				return "123456", nil
			}
			h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
				switch pathOf(r.URL) {
				case "/authorize":
					if tc.passwordReply != "" {
						return fixtureRedirect("https://auth.example/log-in/password"), nil, true
					}
					return fixtureRedirect("https://auth.example/email-verification?state=private-query"), nil, true
				case "/log-in/password":
					return response(200, "password"), nil, true
				case "/api/accounts/password/verify":
					passwords++
					return response(200, tc.passwordReply), nil, true
				case "/api/accounts/email-otp/validate":
					validations++
				case "/api/accounts/email-otp/resend":
					t.Fatal("login initiated a resend")
				}
				return nil, nil, false
			}
			if _, err := f.LoginWeb(t.Context()); err != nil {
				t.Fatal(err)
			}
			if passwords != saved || passwords > 1 || (passwords == 1) != (tc.passwordReply != "") {
				t.Fatalf("unexpected password attempts or commits: %d/%d", passwords, saved)
			}
			if requests != inputs || inputs != validations || inputs != len(messages) || (inputs == 1) != (tc.reason != "") {
				t.Fatalf("requests=%d inputs=%d validations=%d messages=%v", requests, inputs, validations, messages)
			}
			if inputs == 1 && (!strings.Contains(messages[0], tc.reason) || strings.Contains(messages[0], "重发")) {
				t.Fatalf("incorrect reason for email step: %q", messages[0])
			}
		})
	}
}

func TestUnconfirmedEmailStepNeverRequestsCodeOrCommitsPassword(t *testing.T) {
	for _, tc := range []struct {
		name, page, reply string
		status            int
	}{
		{"wrong-origin", "https://other.example/email-verification?state=private-query", "", 200},
		{"incomplete-redirect", "https://auth.example/email-verification", "", 302},
		{"no-content", "https://auth.example/email-verification", "", 204},
		{"foreign-continuation", "", `{"continue_url":"https://chat.example/email-verification"}`, 0},
		{"wrong-port", "", `{"continue_url":"https://auth.example:9443/email-verification"}`, 0},
		{"user-info", "", `{"continue_url":"https://private-user@auth.example/email-verification"}`, 0},
		{"invalid-query", "", `{"continue_url":"/email-verification?state=%GG"}`, 0},
		{"malformed-type", "", `{"page":{"type":{}},"continue_url":"/email-verification"}`, 0},
		{"malformed-continuation", "", `{"page":{"type":"email_verification"},"continue_url":false}`, 0},
		{"conflicting-links", "", `{"continue_url":"/workspace","page":{"payload":{"url":"/email-verification"}}}`, 0},
		{"conflicting-nested-origin", "", `{"continue_url":"/email-verification","page":{"payload":{"url":"https://other.example/email-verification"}}}`, 0},
		{"conflicting-mfa", "", `{"page":{"type":"mfa_challenge"},"continue_url":"/email-verification"}`, 0},
		{"conflicting-workspace", "", `{"page":{"type":"email_verification"},"continue_url":"/workspace?state=private-query"}`, 0},
		{"rejected", "", `{"success":false,"page":{"type":"email_verification"}}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRecoveryHarness(t)
			h.flow.Options.Password = "synthetic-password"
			h.flow.Options.PasswordVerified = func(context.Context, string) error { t.Fatal("saved unconfirmed password"); return nil }
			h.flow.Options.EmailOTPRequested = func(time.Time) { t.Fatal("announced an unconfirmed challenge") }
			h.flow.Options.Input = func(context.Context, string, string) (string, error) {
				t.Fatal("asked for unnecessary input")
				return "", context.Canceled
			}
			h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
				switch pathOf(r.URL) {
				case "/authorize":
					if tc.page != "" {
						return fixtureRedirect(tc.page), nil, true
					}
					return fixtureRedirect("https://auth.example/log-in/password"), nil, true
				case "/log-in/password":
					return response(200, "password"), nil, true
				case "/api/accounts/password/verify":
					return response(200, tc.reply), nil, true
				case "/email-verification":
					return response(tc.status, "private-body"), nil, true
				}
				return nil, nil, false
			}
			_, err := h.flow.Run(t.Context())
			var receipt *authenticationReceiptError
			if !errors.As(err, &receipt) || receipt.code != "EMAIL_VERIFICATION_STEP_UNKNOWN" || strings.Contains(err.Error(), "private-") || h.loginStarts != 1 || h.oauthRequests != 0 {
				t.Fatalf("unexpected challenge handling: %v", err)
			}
		})
	}
}

func TestUnconfirmedEmailResultStopsWithoutAnotherPromptOrOAuth(t *testing.T) {
	for _, reply := range []string{
		`{}`, `null`,
		`{"verified":false,"continue_url":"https://chat.example/web-callback"}`,
		`{"success":true,"continue_url":"/email-verification?state=private-state"}`,
		`{"page":{"type":"email_verification"}}`,
	} {
		h := newRecoveryHarness(t)
		inputs, requests, validations := 0, 0, 0
		h.flow.Options.Input = func(context.Context, string, string) (string, error) {
			inputs++
			return "123456", nil
		}
		h.flow.Options.EmailOTPRequested = func(time.Time) { requests++ }
		h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
			if pathOf(r.URL) == "/api/accounts/email-otp/validate" {
				validations++
				return response(http.StatusOK, reply), nil, true
			}
			return nil, nil, false
		}
		_, err := h.flow.Run(t.Context())
		var receipt *authenticationReceiptError
		if !errors.As(err, &receipt) || !slices.Contains([]string{"EMAIL_OTP_RESULT_REJECTED", "EMAIL_OTP_RESULT_UNKNOWN"}, receipt.code) || inputs != 1 || requests != 1 || validations != 1 || h.oauthRequests != 0 || h.resets != 0 {
			t.Fatalf("unconfirmed step advanced or repeated: inputs=%d requests=%d validations=%d err=%v", inputs, requests, validations, err)
		}
	}
}

func TestEmailVerificationRedirectCannotFinishLogin(t *testing.T) {
	h := newRecoveryHarness(t)
	inputs := 0
	h.flow.Options.Input = func(context.Context, string, string) (string, error) {
		inputs++
		return "123456", nil
	}
	h.intercept = func(_ context.Context, r transport.Request) (*transport.Response, error, bool) {
		if pathOf(r.URL) == "/web-callback" {
			return fixtureRedirect("https://auth.example/email-verification?state=private-query"), nil, true
		}
		return nil, nil, false
	}
	_, err := h.flow.Run(t.Context())
	var receipt *authenticationReceiptError
	if !errors.As(err, &receipt) || receipt.code != "EMAIL_OTP_RESULT_UNKNOWN" || h.oauthRequests != 0 || h.resets != 0 || inputs != 1 {
		t.Fatalf("redirect back to email advanced or replayed login: %v", err)
	}
}

func TestBPSEmailWaitUsesOneCurrentChallenge(t *testing.T) {
	for _, afterPassword := range []bool{false, true} {
		b := &bpsFixture{t: t, counts: map[string]int{}, emailOTP: !afterPassword}
		f := b.flow()
		inputs, notifications, passwordRequests := 0, 0, 0
		f.Client.Transport = doerFunc(func(ctx context.Context, r transport.Request) (*transport.Response, error) {
			if pathOf(r.URL) == "/api/accounts/password/verify" {
				passwordRequests++
				return fixtureJSON(map[string]any{"page": map[string]any{"type": "email_verification"}}), nil
			}
			return b.request(ctx, r)
		})
		f.Options.EmailOTPRequested = func(time.Time) { notifications++ }
		f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
			inputs++
			if stage != "email_otp" || strings.Contains(prompt, "密码已通过") != afterPassword {
				t.Fatal("BPS used an earlier page or a stored credential as the current challenge")
			}
			return "", context.Canceled
		}
		_, err := f.Run(t.Context())
		if !errors.Is(err, context.Canceled) || inputs != 1 || passwordRequests > 1 || (passwordRequests == 1) != afterPassword || notifications > 1 || !afterPassword && notifications != 1 {
			t.Fatalf("BPS email wait repeated or skipped: password=%d inputs=%d notifications=%d err=%v", passwordRequests, inputs, notifications, err)
		}
	}
}
