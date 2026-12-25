package main

import (
	"encoding/json"
	"fmt"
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

func TestBatchAccountsUseSavedPasswordsWithoutLoginOption(t *testing.T) {
	for _, operation := range []string{"relogin", "setup-2fa", "reset-2fa"} {
		t.Run(operation, func(t *testing.T) {
			clearCLISensitiveEnvironment(t)
			const password = " Synthetic-batch-password9! "
			emails := []string{"first-batch@example.invalid", "second-batch@example.invalid"}
			var passwords atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				base := "http://" + r.Host
				write := func(value any) {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(value)
				}
				switch r.URL.Path {
				case "/api/auth/signin/openai":
					email := r.URL.Query().Get("login_hint")
					if email != emails[0] && email != emails[1] {
						t.Error("batch login changed account identity")
					}
					http.SetCookie(w, &http.Cookie{Name: "fixture-batch-account", Value: email, Path: "/", HttpOnly: true})
					write(map[string]any{"url": base + "/email-verification?auth_page=fixture-batch-page"})
					return
				case "/email-verification":
					fmt.Fprint(w, "<html>synthetic email landing page</html>")
					return
				case "/api/accounts/client_auth_session_dump":
					cookie, err := r.Cookie("fixture-batch-account")
					if err != nil || r.Header.Get("OpenAI-Auth-Page") != "fixture-batch-page" {
						t.Error("batch password method lost its current session")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					write(map[string]any{"client_auth_session": map[string]any{
						"session_id": "fixture-batch-session", "email": cookie.Value,
						"email_verification_mode": "passwordless_login", "login_methods": []any{map[string]any{"type": "password"}},
					}})
					return
				case "/api/accounts/password/verify":
					passwords.Add(1)
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["password"] != password || r.Header.Get("OpenAI-Auth-Page") != "fixture-batch-page" {
						t.Error("batch default login did not preserve the saved password")
					}
					write(map[string]any{"continue_url": base + "/mfa-challenge/fixture-factor?auth_page=fixture-batch-mfa", "page": map[string]any{"type": "mfa_challenge"}, "oai-client-auth-session": map[string]any{"mfa_factors": []any{map[string]any{"factor_type": "totp", "id": "fixture-factor"}}}})
					return
				case "/api/accounts/mfa/issue_challenge":
					write(map[string]any{})
					return
				case "/log-in/password", "/api/accounts/passwordless/send-otp", "/api/accounts/email-otp/validate", "/api/accounts/mfa/verify":
					t.Errorf("batch default login requested unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/backend-api/") || !serveFreshLoginFixture(t, w, r, sessionAuditEmail) {
					t.Errorf("batch login advanced before verification: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			cfg := sessionAuditConfig(t.TempDir(), upstream.URL)
			local := httptest.NewUnstartedServer(nil)
			address := local.Listener.Addr().(*net.TCPAddr)
			cfg.Host, cfg.Port, cfg.StartupToken = address.IP.String(), address.Port, "synthetic-batch-console-token"
			vault := credentials.NewMemoryStore()
			manager, _, logger := sessionAuditManager(t, cfg, vault)
			ids := []string{}
			for i, email := range emails {
				job, err := manager.Submit(jobs.Spec{ID: fmt.Sprintf("batch-password-%d", i), Email: email, ImportOnly: true, Input: map[string]any{"password": password}})
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, job.ID)
				if operation == "reset-2fa" {
					if err := manager.UpdateTOTPSetup(job.ID, "", "", "", true); err != nil {
						t.Fatal(err)
					}
				}
			}
			app := console.NewServer(cfg, manager, staticFiles, logger, vault)
			defer app.Close()
			manager.SetRunner(makeJobRunnerWithCredentials(cfg, manager, logger, vault, true))
			manager.Start()
			local.Config.Handler = app.Handler()
			local.Start()
			defer local.Close()
			request := fixtureConsoleHTTP(t, cfg)
			versions := make(map[string]string, len(ids))
			for _, id := range ids {
				versions[id] = request.account(t, id).AccountVersion
			}
			path := "/api/jobs/setup-2fa-batch"
			body := map[string]any{"ids": ids, "resetTotp": operation == "reset-2fa"}
			if operation == "relogin" {
				path = "/api/jobs/relogin-batch"
				body = map[string]any{"ids": ids, "authorizationMethod": "chatgpt"}
			}
			request(http.MethodPost, path, body, http.StatusBadRequest)
			body["accountVersions"] = versions
			var receipt struct {
				Selected, Queued int
				Outcome          string
				Started          json.RawMessage
			}
			if json.Unmarshal(request(http.MethodPost, path, body, http.StatusOK), &receipt) != nil ||
				receipt.Selected != len(ids) || receipt.Queued != len(ids) || receipt.Outcome != "queued" || receipt.Started != nil {
				t.Fatal("the complete batch did not receive a current queue receipt")
			}
			for _, id := range ids {
				deadline := time.Now().Add(10 * time.Second)
				for {
					current, _ := manager.Get(id)
					if current.Status == "mfa_otp" {
						break
					}
					if current.FinishedAt != nil || time.Now().After(deadline) {
						t.Fatalf("batch did not reach MFA: status=%s error=%s", current.Status, current.OperationError)
					}
					time.Sleep(10 * time.Millisecond)
				}
				request(http.MethodPost, "/api/jobs/"+id+"/cancel", map[string]any{}, http.StatusOK, request.account(t, id).headers("cancel"))
			}
			if passwords.Load() != int32(len(ids)) {
				t.Fatal("batch default login did not use every account's saved password once")
			}
		})
	}
}
