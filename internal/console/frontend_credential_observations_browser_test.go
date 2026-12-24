package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/transport"
)

type credentialObservationBrowserGrant struct {
	Subject, Workspace, Email string
	Percent                   float64
	Answer                    string
	Denied                    bool
}

// Only the upstream transport is synthetic. Production inventory acquisition,
// subject resolution, request parsing, scheduling, persistence and UI are used.
type credentialObservationBrowserUpstream struct {
	mu        sync.Mutex
	grants    map[string]credentialObservationBrowserGrant
	calls     map[string]map[string]int
	proPlan   bool
	forbidden int
}

func (u *credentialObservationBrowserUpstream) Do(ctx context.Context, r transport.Request) (*transport.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	parsed, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	grant, ok := u.grants[strings.TrimPrefix(r.Headers.Get("Authorization"), "Bearer ")]
	kind := map[string]string{
		"/backend-api/wham/usage":                    "usage",
		"/backend-api/wham/rate-limit-reset-credits": "resetCredits",
		"/backend-api/accounts/check/v4-2023-04-27":  "subscription",
		"/backend-api/subscriptions":                 "subscriptionFallback",
		"/backend-api/codex/models":                  "models",
		"/backend-api/codex/responses":               "probe",
	}[parsed.Path]
	query, queryErr := url.ParseQuery(parsed.RawQuery)
	allowedQuery := parsed.RawQuery == ""
	if kind == "models" {
		allowedQuery = queryErr == nil && len(query) == 1 && len(query["client_version"]) == 1 &&
			query.Get("client_version") != "" && query.Get("client_version") == r.Headers.Get("Version")
	}
	if kind == "subscriptionFallback" {
		// The existing read-only subscription protocol checks its second
		// information source after the primary source rejects this grant.
		// That is distinct from reauthentication or replaying the same call.
		allowedQuery = grant.Denied && queryErr == nil && len(query) == 1 && len(query["account_id"]) == 1 && query.Get("account_id") == grant.Workspace
	}
	if !ok || parsed.Scheme != "https" || parsed.Host != "chatgpt.com" || parsed.User != nil || parsed.Fragment != "" || parsed.RawPath != "" || kind == "" || !allowedQuery ||
		r.Headers.Get("Chatgpt-Account-Id") != grant.Workspace ||
		(kind == "probe" && r.Method != http.MethodPost) || (kind != "probe" && r.Method != http.MethodGet) {
		u.forbidden++
		u.mu.Unlock()
		return nil, errors.New("isolated observation transport rejected an unexpected endpoint or grant identity")
	}
	if u.calls[grant.Subject] == nil {
		u.calls[grant.Subject] = map[string]int{}
	}
	u.calls[grant.Subject][kind]++
	proPlan := u.proPlan
	u.mu.Unlock()
	response := &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, URL: parsed}
	if grant.Denied && kind != "models" {
		response.StatusCode = http.StatusUnauthorized
		response.Body = []byte(`{"error":{"code":"invalid_token","type":"authentication_error","message":"synthetic authorization rejected"}}`)
		return response, nil
	}
	var body any
	switch kind {
	case "usage":
		body = map[string]any{"account_id": grant.Workspace, "email": grant.Email,
			"rate_limit": map[string]any{"allowed": true, "limit_reached": false,
				"primary_window":   map[string]any{"used_percent": grant.Percent, "limit_window_seconds": 18000, "reset_after_seconds": 3600},
				"secondary_window": map[string]any{"used_percent": 62.5, "limit_window_seconds": 604800, "reset_after_seconds": 86400}}}
	case "subscription":
		plan := "plus"
		if proPlan {
			plan = "pro"
		}
		body = map[string]any{"accounts": map[string]any{grant.Workspace: map[string]any{
			"account":     map[string]any{"account_id": grant.Workspace, "plan_type": plan},
			"entitlement": map[string]any{"expires_at": "2035-06-15T12:00:00Z"}}}}
	case "resetCredits":
		body = map[string]any{"available_count": 0, "credits": []any{}}
	case "models":
		body = map[string]any{"models": []any{map[string]any{"slug": "gpt-synthetic-observation", "display_name": "Synthetic observation model",
			"supported_reasoning_levels": []any{map[string]string{"effort": "high"}}}}}
	case "probe":
		body = map[string]any{"type": "response.completed", "response": map[string]any{
			"id": "synthetic-observation-response", "object": "response", "status": "completed", "model": "gpt-synthetic-observation",
			"output": []any{map[string]any{"id": "synthetic-message", "type": "message", "role": "assistant", "status": "completed",
				"content": []any{map[string]any{"type": "output_text", "text": grant.Answer}}}}}}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	response.Body = encoded
	if kind == "probe" {
		response.Header.Set("Content-Type", "text/event-stream")
		response.Body = append(append([]byte("data: "), encoded...), []byte("\n\n")...)
	}
	return response, nil
}

func (u *credentialObservationBrowserUpstream) snapshot() (map[string]map[string]int, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]map[string]int{}
	for subject, counts := range u.calls {
		out[subject] = map[string]int{}
		for kind, count := range counts {
			out[subject][kind] = count
		}
	}
	return out, u.forbidden
}

func credentialObservationBrowserFile(email, workspace, user, suffix, expiry string) inventory.File {
	data, _ := json.Marshal(map[string]any{"type": "codex", "client_id": protocol.DefaultCodexClientID,
		"email": email, "account_id": workspace, "chatgpt_user_id": user,
		"access_token": "synthetic-observation-access-" + suffix, "refresh_token": "synthetic-observation-refresh-" + suffix, "expired": expiry})
	return inventory.File{Name: "observation-" + suffix + ".json", Data: data}
}

func TestFrontendCredentialObservationsInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "credential-observations.jsx")
	for _, width := range []int{1440, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			base := newDirectoryBrowserFixture(t, 2)
			current := base.server
			cfg, vault := current.cfg, current.monitorVault
			var lifecycle sync.RWMutex
			var requestMu sync.Mutex
			requests := map[string]int{}
			var unexpectedWrites, jobRequests, restarts, replacements int
			first, second := base.credentials[0], base.credentials[1]
			// A native Sub2API export adds its supported container around a
			// single imported account. Compare actual exports before/after the
			// observation, not the bare import with its wrapped download.
			originalExports := map[string][]byte{}
			for _, item := range []inventory.Item{first, second} {
				material, err := current.inventory.Download(t.Context(), item.ID, false)
				if err != nil {
					t.Fatal(err)
				}
				originalExports[item.ID] = material
			}
			ids := map[string]string{"first": "credential:" + first.ID, "second": "credential:" + second.ID, "account": first.ID}
			upstream := &credentialObservationBrowserUpstream{grants: map[string]credentialObservationBrowserGrant{
				"synthetic-directory-access-0":  {Subject: ids["first"], Workspace: first.Workspace, Email: first.Email, Percent: 31, Answer: "21"},
				"synthetic-directory-access-1":  {Subject: ids["second"], Workspace: second.Workspace, Email: second.Email, Percent: 73, Answer: "29"},
				"synthetic-observation-account": {Subject: ids["account"], Workspace: "observation-account-workspace", Email: first.Email, Percent: 9, Answer: "21"},
			}, calls: map[string]map[string]int{}}
			for _, entry := range []struct{ name, expiry string }{{"denied", "2099-01-01T00:00:00Z"}, {"expired", "2020-01-01T00:00:00Z"}} {
				file := credentialObservationBrowserFile("observation-"+entry.name+"@example.invalid", "observation-"+entry.name, "user-"+entry.name, entry.name, entry.expiry)
				batch, err := current.inventory.Import(t.Context(), "observation-"+entry.name, []inventory.File{file})
				if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
					t.Fatal("isolated observation import failed", entry.name, err)
				}
				ids[entry.name] = "credential:" + batch.Results[0].ID
				upstream.grants["synthetic-observation-access-"+entry.name] = credentialObservationBrowserGrant{
					Subject: ids[entry.name], Workspace: "observation-" + entry.name, Email: "observation-" + entry.name + "@example.invalid", Percent: 84, Answer: "21", Denied: entry.name == "denied"}
			}
			accountPath := filepath.Join(cfg.OutputRoot, first.ID, "sub2api-import-oauth.json")
			accountDocument := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{
				"credentials": map[string]any{"client_id": protocol.DefaultCodexClientID, "email": first.Email,
					"access_token": "synthetic-observation-account", "refresh_token": "synthetic-observation-account-refresh",
					"chatgpt_account_id": "observation-account-workspace", "chatgpt_user_id": "observation-account-user", "expires_at": "2099-01-01T00:00:00Z"}}}}
			if err := protocol.WritePrivateJSON(accountPath, accountDocument); err != nil {
				t.Fatal(err)
			}
			current.jobs.UpdateResult(first.ID, true, "synthetic saved grant")
			install := func(s *Server) {
				factory := application.ReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) { return upstream, func() {}, nil })
				s.insightController.SetReadOnlyTransportFactory(factory)
				s.quality.SetReadOnlyTransportFactory(factory)
				s.StartAccountInsights(t.Context())
				s.StartAccountQuality(t.Context())
			}
			settings := current.insights.Settings()
			settings.Enabled, settings.Automatic = width == 390, width != 390
			if _, err := current.insights.Update(t.Context(), settings); err != nil {
				t.Fatal(err)
			}
			quality, err := current.quality.Service.Settings()
			if err != nil {
				t.Fatal(err)
			}
			quality.Enabled, quality.BeforeUpload, quality.CooldownSeconds, quality.Model = width == 390, false, 0, "gpt-synthetic-observation"
			if _, err := current.quality.Service.Update(t.Context(), quality); err != nil {
				t.Fatal(err)
			}
			install(current)
			t.Cleanup(func() {
				lifecycle.Lock()
				defer lifecycle.Unlock()
				if current == base.server {
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if err := current.CloseContext(ctx); err != nil {
					t.Error(err)
				}
				if err := current.jobs.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			})
			metadataIntact := func(ctx context.Context) bool {
				for _, original := range []inventory.Item{first, second} {
					now, err := current.inventory.Get(ctx, original.ID)
					if err != nil || now.State != original.State || now.Generation != original.Generation || !now.ExpiresAt.Equal(original.ExpiresAt) {
						return false
					}
					material, err := current.inventory.Download(ctx, original.ID, false)
					if err != nil || !bytes.Equal(material, originalExports[original.ID]) {
						return false
					}
				}
				return len(current.jobs.List()) == len(base.accounts)
			}
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/test-fixture/observations" && r.Method == http.MethodPost {
					var control struct{ Action string }
					if json.NewDecoder(r.Body).Decode(&control) != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					lifecycle.Lock()
					defer lifecycle.Unlock()
					var failure error
					switch control.Action {
					case "plan":
						upstream.mu.Lock()
						upstream.proPlan = true
						upstream.mu.Unlock()
					case "restart":
						ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
						defer cancel()
						failure = current.CloseContext(ctx)
						if failure == nil {
							failure = current.jobs.Shutdown(ctx)
						}
						if failure == nil {
							var disk *store.Store
							disk, failure = store.New(cfg.OutputRoot)
							if failure == nil {
								manager := jobs.NewManager(t.Context(), 1, disk, nil)
								manager.SetCredentialStore(vault)
								failure = manager.Restore(ctx)
								if failure == nil {
									current = NewServer(cfg, manager, embed.FS{}, nil, vault)
									failure = current.InitializationError()
									if failure == nil {
										install(current)
										restarts++
									}
								}
							}
						}
					case "generation":
						var old inventory.Item
						old, failure = current.inventory.Get(r.Context(), first.ID)
						if failure == nil {
							_, failure = current.inventory.Remove(r.Context(), []inventory.Selection{{ID: old.ID, Revision: old.Revision}})
						}
						if failure == nil {
							file := credentialObservationBrowserFile(first.Email, first.Workspace, first.UserID, "next", "2099-01-01T00:00:00Z")
							var batch inventory.Batch
							batch, failure = current.inventory.Import(r.Context(), "observation-next-generation", []inventory.File{file})
							if failure == nil && (len(batch.Results) != 1 || batch.Results[0].ID != first.ID || batch.Results[0].Status != "saved") {
								failure = errors.New("replacement did not retain the credential subject")
							}
							if failure == nil {
								var next inventory.Item
								next, failure = current.inventory.Get(r.Context(), first.ID)
								if failure == nil && next.Generation != old.Generation+1 {
									failure = errors.New("replacement did not advance the credential generation")
								}
								var exported []byte
								if failure == nil {
									exported, failure = current.inventory.Download(r.Context(), next.ID, false)
								}
								if failure == nil {
									first = next
									originalExports[first.ID] = exported
									upstream.mu.Lock()
									upstream.grants["synthetic-observation-access-next"] = credentialObservationBrowserGrant{Subject: ids["first"], Workspace: first.Workspace, Email: first.Email, Percent: 47, Answer: "29"}
									upstream.mu.Unlock()
									replacements++
								}
							}
						}
					default:
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if failure != nil {
						t.Error(failure)
						writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "isolated observation control failed"})
						return
					}
					writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
					return
				}
				lifecycle.RLock()
				defer lifecycle.RUnlock()
				if r.URL.Path == "/fixture/counts" {
					remote, forbidden := upstream.snapshot()
					requestMu.Lock()
					requestCopy := map[string]int{}
					for key, value := range requests {
						requestCopy[key] = value
					}
					writes, jobCalls := unexpectedWrites, jobRequests
					requestMu.Unlock()
					item, err := current.inventory.Get(r.Context(), first.ID)
					if err != nil {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					writeJSON(w, http.StatusOK, map[string]any{"ids": ids, "calls": remote, "forbidden": forbidden,
						"requests": requestCopy, "unexpectedWrites": writes, "jobRequests": jobCalls, "metadataIntact": metadataIntact(r.Context()),
						"plan": item.Plan, "manualExpiresAt": item.ManualExpiresAt, "generation": item.Generation, "restarts": restarts, "replacements": replacements,
						"accounts": len(current.jobs.List()), "credentials": 4})
					return
				}
				requestMu.Lock()
				requests[r.Method+" "+r.URL.Path]++
				if strings.HasPrefix(r.URL.Path, "/api/jobs/") {
					jobRequests++
				}
				allowed := r.Method == http.MethodGet || r.Method == http.MethodPost && (r.URL.Path == "/api/account-directory/query" ||
					r.URL.Path == "/api/account-insights/refresh" || r.URL.Path == "/api/account-quality/refresh" ||
					r.URL.Path == "/api/inventory/items/"+first.ID+"/refresh-subscription" || r.URL.Path == "/api/inventory/items/"+first.ID+"/expiration")
				if !allowed {
					unexpectedWrites++
				}
				requestMu.Unlock()
				if !allowed {
					writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "isolated observation fixture rejects unrelated writes"})
					return
				}
				current.Handler().ServeHTTP(w, r)
			})
			inventoryBrowserScenarioWithBudget(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 390], handler, 60000)
			lifecycle.RLock()
			defer lifecycle.RUnlock()
			remote, forbidden := upstream.snapshot()
			if forbidden != 0 || unexpectedWrites != 0 || jobRequests != 0 || restarts != 1 || replacements != 1 || !metadataIntact(t.Context()) {
				t.Fatalf("observation boundaries: forbidden=%d writes=%d jobs=%d restarts=%d generations=%d", forbidden, unexpectedWrites, jobRequests, restarts, replacements)
			}
			for _, key := range []string{"first", "second", "account"} {
				if remote[ids[key]]["usage"] != 1 || remote[ids[key]]["probe"] != 1 {
					t.Fatalf("explicit mixed target %s was lost or repeated: %v", key, remote[ids[key]])
				}
			}
			if remote[ids["denied"]]["usage"] != 1 || remote[ids["denied"]]["probe"] != 1 ||
				remote[ids["denied"]]["subscription"] != 1 || remote[ids["denied"]]["subscriptionFallback"] != 1 || len(remote[ids["expired"]]) != 0 {
				t.Fatal("rejected authorization request counts changed or expired authorization reached upstream", remote)
			}
			if requests["POST /api/inventory/items/"+first.ID+"/refresh-subscription"] != 1 || requests["POST /api/inventory/items/"+first.ID+"/expiration"] != 1 {
				t.Fatal("credential metadata was not changed exactly once through its own API")
			}
			t.Logf("production credential observations: upstream=%v; one persisted restart and same-ID generation change; no Job workflow or login/token-refresh fallback", remote)
		})
	}
}
