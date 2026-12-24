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

func TestBPSEmailFirstUsesPasswordByDefault(t *testing.T) {
	for _, entry := range []string{"initial-redirect", "authorize-continue"} {
		for _, next := range []string{"email", "mfa"} {
			t.Run(entry+"/"+next, func(t *testing.T) {
				b := &bpsFixture{t: t, counts: map[string]int{}, emailOTP: true}
				f := b.flow()
				f.Options.TOTPSecret = ""
				const emailURL = "https://auth.example.test/email-verification?auth_page=private-initial-page"
				const passwordURL = "https://auth.example.test/log-in/password?auth_page=private-initial-page"
				baselines, declarations, passwords, commits, challenges, inputs := 0, 0, 0, 0, 0, 0
				f.Options.BeforeEmailOTP = func(context.Context) error {
					baselines++
					if len(b.counts) != 0 {
						t.Fatal("mailbox baseline was taken after authorization started")
					}
					return nil
				}
				f.Options.PasswordVerified = func(_ context.Context, password string) error {
					commits++
					if passwords != 1 || password != f.Options.Password {
						t.Fatal("committed an unverified or changed BPS password")
					}
					return nil
				}
				f.Options.EmailOTPRequested = func(time.Time) {
					challenges++
					if commits != 1 || next != "email" {
						t.Fatal("announced an email challenge before the password choice")
					}
				}
				f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
					inputs++
					if commits != 1 || next == "email" && (stage != "email_otp" || !strings.Contains(prompt, "密码已通过")) || next == "mfa" && stage != "totp" {
						t.Fatal("BPS skipped or mislabeled the post-password security check")
					}
					return "123456", nil
				}
				f.Client.Transport = doerFunc(func(ctx context.Context, r transport.Request) (*transport.Response, error) {
					switch pathOf(r.URL) {
					case "/api/accounts/authorize":
						if baselines != 1 {
							t.Fatal("BPS authorization lacked its mailbox baseline")
						}
						result, err := b.request(ctx, r)
						if entry == "initial-redirect" {
							result.Header.Set("Location", emailURL)
						}
						f.Client.Jar.Set(transport.Cookie{Name: "bps-session", Value: "private-session", Domain: "auth.example.test", Path: "/", HostOnly: true, Secure: true})
						return result, err
					case "/api/accounts/authorize/continue":
						if _, err := b.request(ctx, r); err != nil {
							return nil, err
						}
						return fixtureJSON(map[string]any{"continue_url": emailURL, "page": map[string]any{"type": "email_verification"}}), nil
					case emailVerificationPath:
						return response(http.StatusOK, "email verification"), nil
					case "/api/accounts/client_auth_session_dump":
						declarations++
						if declarations != 1 || passwords != 0 || r.Method != http.MethodGet || r.Headers.Get("Referer") != emailURL || r.Headers.Get("OpenAI-Auth-Page") != "private-initial-page" {
							t.Fatal("BPS password choice did not use the initial email session")
						}
						return fixtureJSON(passwordSwitchSessionFixture(f.Options.Email)), nil
					case "/log-in/password":
						t.Fatal("SPA password selection dispatched a document navigation")
					case "/api/accounts/password/verify":
						passwords++
						var body map[string]any
						if err := json.Unmarshal(r.Body, &body); err != nil {
							t.Fatal(err)
						}
						if declarations != 1 || passwords != 1 || r.Headers.Get("Referer") != passwordURL || r.Headers.Get("OpenAI-Auth-Page") != "private-initial-page" || body["password"] != f.Options.Password || f.Client.Jar.Value("bps-session", r.URL) != "private-session" {
							t.Fatal("BPS password lost its current route, credential or session")
						}
						result, err := b.request(ctx, r)
						if next == "email" {
							return fixtureJSON(map[string]any{"continue_url": "https://auth.example.test/email-verification?auth_page=private-next-page", "page": map[string]any{"type": "email_otp_verification"}}), nil
						}
						var reply map[string]any
						if err := json.Unmarshal(result.Body, &reply); err != nil {
							t.Fatal(err)
						}
						reply["continue_url"] = "https://auth.example.test/mfa-challenge/fixture?auth_page=private-next-page"
						return fixtureJSON(reply), err
					case "/api/accounts/email-otp/validate", "/api/accounts/mfa/issue_challenge", "/api/accounts/mfa/verify":
						if commits != 1 || r.Headers.Get("OpenAI-Auth-Page") != "private-next-page" || !strings.HasSuffix(r.Headers.Get("Referer"), "?auth_page=private-next-page") {
							t.Fatal("BPS additional verification lost the password continuation")
						}
					case "/api/accounts/email-otp/send", "/api/accounts/email-otp/resend", "/api/accounts/passwordless/send-otp":
						t.Fatal("BPS password selection sent or resent an email code")
					}
					return b.request(ctx, r)
				})
				if _, err := f.Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				if baselines != 1 || declarations != 1 || passwords != 1 || commits != 1 || inputs != 1 || (challenges == 1) != (next == "email") || b.counts["/api/accounts/authorize"] != 1 || b.counts["/oauth/token"] != 1 {
					t.Fatalf("baseline=%d declaration=%d password=%d commit=%d input=%d email=%d", baselines, declarations, passwords, commits, inputs, challenges)
				}
			})
		}
	}
}

func TestBPSEmailFirstFallbackRetainsMailboxBaseline(t *testing.T) {
	for _, entry := range []string{"initial-redirect", "authorize-continue"} {
		for _, savedPassword := range []bool{false, true} {
			name := "no-saved-password"
			if savedPassword {
				name = "declared-email-only"
			}
			t.Run(entry+"/"+name, func(t *testing.T) {
				b := &bpsFixture{t: t, counts: map[string]int{}, emailOTP: true}
				f := b.flow()
				if !savedPassword {
					f.Options.Password = ""
				}
				baselines, challenges, inputs := 0, 0, 0
				f.Options.BeforeEmailOTP = func(context.Context) error {
					baselines++
					if len(b.counts) != 0 {
						t.Fatal("BPS captured a second or late mailbox baseline")
					}
					return nil
				}
				f.Options.EmailOTPRequested = func(at time.Time) {
					challenges++
					if baselines != 1 || at.IsZero() {
						t.Fatal("BPS email wait lost its request baseline")
					}
				}
				f.Options.Input = func(_ context.Context, stage, prompt string) (string, error) {
					inputs++
					if stage != "email_otp" || challenges != 1 || !strings.Contains(prompt, "尚未提交密码") {
						t.Fatal("BPS email fallback changed the challenge context")
					}
					return "123456", nil
				}
				f.Client.Transport = doerFunc(func(ctx context.Context, r transport.Request) (*transport.Response, error) {
					switch pathOf(r.URL) {
					case "/api/accounts/authorize":
						if baselines != 1 {
							t.Fatal("authorization started before the mailbox baseline")
						}
						result, err := b.request(ctx, r)
						if entry == "initial-redirect" {
							result.Header.Set("Location", "https://auth.example.test/email-verification")
						}
						return result, err
					case emailVerificationPath:
						return response(http.StatusOK, "email verification"), nil
					case "/api/accounts/client_auth_session_dump":
						if !savedPassword {
							t.Fatal("queried the password choice without a saved password")
						}
					case "/api/accounts/password/verify", "/api/accounts/email-otp/send", "/api/accounts/email-otp/resend", "/api/accounts/passwordless/send-otp":
						t.Fatal("email fallback submitted a password or resent a code")
					}
					return b.request(ctx, r)
				})
				if _, err := f.Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				if baselines != 1 || challenges != 1 || inputs != 1 || (b.counts["/api/accounts/client_auth_session_dump"] == 1) != savedPassword || b.counts["/api/accounts/email-otp/validate"] != 1 || b.counts["/oauth/token"] != 1 {
					t.Fatalf("baseline=%d challenge=%d input=%d counts=%v", baselines, challenges, inputs, b.counts)
				}
			})
		}
	}
}

func TestBPSMailboxBaselineFailureStopsBeforeAuthorization(t *testing.T) {
	b := &bpsFixture{t: t, counts: map[string]int{}}
	f := b.flow()
	f.Options.BeforeEmailOTP = func(context.Context) error { return context.Canceled }
	if _, err := f.Run(t.Context()); !errors.Is(err, context.Canceled) || len(b.counts) != 0 {
		t.Fatalf("baseline failure did not stop authorization: requests=%d err=%v", len(b.counts), err)
	}
}
