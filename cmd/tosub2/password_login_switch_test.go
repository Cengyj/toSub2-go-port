package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/console"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

// Exercise the actual HTTP action, manager, runner and Go authentication host.
// The upstream and Sentinel SDK are local fixtures with synthetic credentials.
func TestConsolePasswordLoginSwitchReachesProductionRunner(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		hasPassword, legacyOff bool
	}{
		{"saved-password", true, false},
		{"without-password", false, false},
		{"legacy-off-with-saved-password", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hasPassword := tc.hasPassword
			clearCLISensitiveEnvironment(t)
			var signins, declarations, passwords, mfaChallenges atomic.Int32
			const cookieName, cookieValue = "fixture-login-choice", "synthetic-current-session"
			const initialPage, mfaPage = "fixture-initial-page", "fixture-mfa-page"
			const password = " Synthetic-password-choice9! "
			savedPassword := ""
			if hasPassword {
				savedPassword = password
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				base := "http://" + r.Host
				write := func(value any) {
					w.Header().Set("Content-Type", "application/json")
					if err := json.NewEncoder(w).Encode(value); err != nil {
						t.Error(err)
					}
				}
				checkSession := func() {
					if cookie, err := r.Cookie(cookieName); err != nil || cookie.Value != cookieValue {
						t.Error("password selection changed the authentication cookie session")
					}
				}
				switch r.URL.Path {
				case "/api/auth/signin/openai":
					signins.Add(1)
					if r.URL.Query().Get("login_hint") != sessionAuditEmail {
						t.Error("login choice changed the selected account")
					}
					http.SetCookie(w, &http.Cookie{Name: cookieName, Value: cookieValue, Path: "/", HttpOnly: true})
					write(map[string]any{"url": base + "/email-verification?auth_page=" + initialPage})
					return
				case "/email-verification":
					checkSession()
					fmt.Fprint(w, "<html>synthetic passwordless login choice</html>")
					return
				case "/api/accounts/client_auth_session_dump":
					declarations.Add(1)
					checkSession()
					if !hasPassword || r.Method != http.MethodGet || r.Referer() != base+"/email-verification?auth_page="+initialPage || r.Header.Get("OpenAI-Auth-Page") != initialPage {
						t.Error("password method was read without a saved password")
					}
					write(map[string]any{"client_auth_session": map[string]any{
						"session_id": "synthetic-choice-session", "email": sessionAuditEmail,
						"email_verification_mode": "passwordless_login",
						"login_methods":           []any{map[string]any{"type": "passwordless_otp"}, map[string]any{"type": "password"}},
					}})
					return
				case "/api/accounts/password/verify":
					passwords.Add(1)
					checkSession()
					var body, sentinel map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || json.Unmarshal([]byte(r.Header.Get("Openai-Sentinel-Token")), &sentinel) != nil {
						t.Error("password verification lost its credential body or dynamic proof")
					}
					if !hasPassword || declarations.Load() != 1 || body["password"] != password || sentinel["flow"] != "password_verify" || r.Referer() != base+"/log-in/password?auth_page="+initialPage || r.Header.Get("OpenAI-Auth-Page") != initialPage {
						t.Error("saved password was not used by the default login flow")
					}
					write(map[string]any{"continue_url": base + "/mfa-challenge/fixture-factor?auth_page=" + mfaPage, "page": map[string]any{"type": "mfa_challenge"}, "oai-client-auth-session": map[string]any{"mfa_factors": []any{map[string]any{"factor_type": "totp", "id": "fixture-factor"}}}})
					return
				case "/api/accounts/mfa/issue_challenge":
					mfaChallenges.Add(1)
					checkSession()
					if passwords.Load() != 1 || r.Header.Get("OpenAI-Auth-Page") != mfaPage || r.Referer() != base+"/mfa-challenge/fixture-factor?auth_page="+mfaPage {
						t.Error("MFA lost the password response's new authentication page")
					}
					write(map[string]any{})
					return
				case "/log-in/password", "/api/accounts/passwordless/send-otp", "/api/accounts/email-otp/resend", "/api/accounts/email-otp/validate", "/api/accounts/mfa/verify":
					t.Errorf("login choice unexpectedly requested %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if !serveFreshLoginFixture(t, w, r, sessionAuditEmail) {
					t.Errorf("unexpected upstream path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()

			cfg := sessionAuditConfig(t.TempDir(), upstream.URL)
			local := httptest.NewUnstartedServer(nil)
			address := local.Listener.Addr().(*net.TCPAddr)
			cfg.Host, cfg.Port, cfg.StartupToken = address.IP.String(), address.Port, "synthetic-login-choice-console-token"
			vault := credentials.NewMemoryStore()
			manager, _, logger := sessionAuditManager(t, cfg, vault)
			job, err := manager.Submit(jobs.Spec{ID: sessionAuditJobID, Email: sessionAuditEmail, ImportOnly: true, Input: map[string]any{"password": savedPassword}})
			if err != nil {
				t.Fatal(err)
			}
			app := console.NewServer(cfg, manager, staticFiles, logger, vault)
			defer app.Close()
			manager.SetRunner(makeJobRunnerWithCredentials(cfg, manager, logger, vault, true))
			manager.Start()
			local.Config.Handler = app.Handler()
			local.Start()
			defer local.Close()
			post := func(action string, body any) {
				t.Helper()
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, local.URL+"/api/jobs/"+job.ID+"/"+action, bytes.NewReader(encoded))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("X-Console-Token", cfg.StartupToken)
				req.Header.Set("Origin", local.URL)
				req.Header.Set("Content-Type", "application/json")
				response, err := local.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				_, _ = io.Copy(io.Discard, response.Body)
				if response.StatusCode != http.StatusOK {
					t.Fatalf("console %s returned %d", action, response.StatusCode)
				}
			}
			options := map[string]any{"authorizationMethod": "chatgpt"}
			if tc.legacyOff {
				options["requirePasswordLogin"] = false
			}
			post("relogin", options)
			wantStatus := "email_otp"
			if hasPassword {
				wantStatus = "mfa_otp"
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				current, _ := manager.Get(job.ID)
				if current.Status == wantStatus {
					break
				}
				if current.FinishedAt != nil || time.Now().After(deadline) {
					t.Fatalf("default login did not reach %s: status=%s error=%s", wantStatus, current.Status, current.OperationError)
				}
				time.Sleep(10 * time.Millisecond)
			}
			wantPasswordCalls := int32(0)
			if hasPassword {
				wantPasswordCalls = 1
			}
			if signins.Load() != 1 || declarations.Load() != wantPasswordCalls || passwords.Load() != wantPasswordCalls || mfaChallenges.Load() != wantPasswordCalls {
				t.Fatal("password selection changed or replayed the actual login request sequence")
			}
			post("cancel", map[string]any{})
			for {
				current, _ := manager.Get(job.ID)
				if current.FinishedAt != nil {
					if current.OperationStatus != "canceled" || current.ResultSaved || strings.Contains(current.OperationError, password) {
						t.Fatal("unfinished additional verification was reported as authorization success or exposed a password")
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("default login did not cancel at its input wait")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
