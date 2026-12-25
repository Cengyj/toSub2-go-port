package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func subscriptionAPIFixture(t *testing.T) (*Server, *jobs.Manager, *jobs.Job, map[string]any, string, *atomic.Int32) {
	t.Helper()
	srv, manager := newMonitorTestServer(t)
	t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
	calls := &atomic.Int32{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "synthetic upstream must not be reached", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	srv.cfg.CLI.NativeHTTP, srv.cfg.ProxyURL, srv.cfg.ProxyURLs = true, proxy.URL, nil
	srv.insightController = application.NewAccountInsightController(srv.cfg, manager)
	job, err := manager.Submit(jobs.Spec{ID: "subscription-api", Email: "subscription@example.test", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	credential := map[string]any{"access_token": "synthetic-subscription-access", "refresh_token": "synthetic-subscription-refresh", "client_id": protocol.DefaultCodexClientID, "email": job.Email, "chatgpt_account_id": "subscription-workspace", "chatgpt_plan_type": "plus"}
	document := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"credentials": credential, "extra": map[string]any{"email": job.Email, "account_id": "subscription-workspace", "client_id": protocol.DefaultCodexClientID}}}}
	path := filepath.Join(srv.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
	if err := protocol.WritePrivateJSON(path, document); err != nil {
		t.Fatal(err)
	}
	manager.UpdateResult(job.ID, true, "synthetic saved grant")
	return srv, manager, job, document, path, calls
}

func subscriptionConfirmation(srv *Server, job *jobs.Job) map[string]any {
	row := srv.publicJob(job)
	account := make(map[string]any)
	for _, key := range []string{"id", "email", "createdAt", "lastOperationAt", "attempt", "authorizationMethod", "accountVersion"} {
		account[key] = row[key]
	}
	return account
}

func TestSubscriptionRefreshAPIRejectsUnusableAuthorizationWithoutNetwork(t *testing.T) {
	for _, scenario := range []string{"expired", "missing", "invalidated", "foreign-email", "rotation-pending", "totp-pending", "busy"} {
		t.Run(scenario, func(t *testing.T) {
			srv, manager, job, document, path, calls := subscriptionAPIFixture(t)
			credential := document["accounts"].([]any)[0].(map[string]any)["credentials"].(map[string]any)
			switch scenario {
			case "expired":
				credential["expires_at"] = time.Now().Add(-time.Hour).Unix()
				if err := protocol.WritePrivateJSON(path, document); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "invalidated":
				manager.UpdateResult(job.ID, false, "synthetic invalidated grant")
			case "foreign-email":
				credential["email"] = "foreign@example.test"
				if err := protocol.WritePrivateJSON(path, document); err != nil {
					t.Fatal(err)
				}
			case "rotation-pending":
				if err := protocol.WritePrivateJSON(filepath.Join(filepath.Dir(path), ".sub2api-import-oauth.json.refresh-grant-recovery.json"), map[string]any{"pending": true}); err != nil {
					t.Fatal(err)
				}
			case "totp-pending":
				if err := manager.UpdateTOTPResetResult(job.ID, map[string]any{"reset_totp_requested": true, "old_factor_invalidated": true, "reset_totp_phase": "disable_intent"}, errors.New("synthetic unknown remote result")); err != nil {
					t.Fatal(err)
				}
			case "busy":
				if _, err := manager.QueueOperation(job.ID, "relogin", nil); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := os.ReadFile(path)
			previous, _ := manager.Get(job.ID)
			w := frontendRequest(srv, http.MethodPost, "/api/jobs/"+job.ID+"/refresh-subscription", map[string]any{"account": subscriptionConfirmation(srv, previous)}, srv.token)
			if w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "ACCOUNT_SELECTION_CHANGED") || calls.Load() != 0 {
				t.Fatalf("unusable authorization reached upstream: status=%d calls=%d body=%s", w.Code, calls.Load(), w.Body.String())
			}
			current, _ := manager.Get(job.ID)
			if current.PlanType != previous.PlanType || current.Attempts != previous.Attempts || current.Operation != previous.Operation {
				t.Fatal("refused query changed plan or operation")
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) || strings.Contains(w.Body.String(), "synthetic-subscription-") {
				t.Fatal("refused query changed or exposed authorization")
			}
		})
	}
}

func TestSubscriptionRefreshAPIRechecksTheGrantAfterReservation(t *testing.T) {
	srv, manager, job, _, path, calls := subscriptionAPIFixture(t)
	var releases atomic.Int32
	manager.SetAccountOperationLease(func(string) (func() error, error) {
		stamp := time.Unix(1800000000, 0)
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			return nil, err
		}
		return func() error { releases.Add(1); return nil }, nil
	})
	selected, _ := manager.Get(job.ID)
	w := frontendRequest(srv, http.MethodPost, "/api/jobs/"+job.ID+"/refresh-subscription", map[string]any{"account": subscriptionConfirmation(srv, selected)}, srv.token)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "query_superseded") || calls.Load() != 0 || releases.Load() != 1 {
		t.Fatalf("replacement during reservation: HTTP %d, calls %d, releases %d", w.Code, calls.Load(), releases.Load())
	}
}

func TestSubscriptionRefreshAPIRechecksThePresentedOperation(t *testing.T) {
	srv, manager, initial, _, _, calls := subscriptionAPIFixture(t)
	path := "/api/jobs/" + initial.ID + "/refresh-subscription"
	var leases atomic.Int32
	manager.SetAccountOperationLease(func(string) (func() error, error) {
		leases.Add(1)
		return nil, accountlock.ErrBusy
	})
	job, _ := manager.Get(initial.ID)
	base := subscriptionConfirmation(srv, job)
	for field, value := range map[string]any{"id": "other", "email": "other@synthetic.invalid", "createdAt": job.CreatedAt.Add(time.Nanosecond), "lastOperationAt": job.AccountOperationTime().Add(time.Nanosecond), "attempt": job.Attempts + 1, "authorizationMethod": "unsupported", "accountVersion": "retired-operation"} {
		expect := maps.Clone(base)
		expect[field] = value
		w := frontendRequest(srv, http.MethodPost, path, map[string]any{"account": expect}, srv.token)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "ACCOUNT_SELECTION_CHANGED") || strings.Contains(w.Body.String(), "@") {
			t.Errorf("stale %s: HTTP %d", field, w.Code)
		}
		for _, drop := range []bool{false, true} {
			expect[field] = nil
			if drop {
				delete(expect, field)
			}
			w = frontendRequest(srv, http.MethodPost, path, map[string]any{"account": expect}, srv.token)
			if w.Code != http.StatusBadRequest {
				t.Errorf("missing/null %s accepted", field)
			}
		}
	}
	if w := frontendRequest(srv, http.MethodPost, path, map[string]any{}, srv.token); w.Code != http.StatusBadRequest {
		t.Fatal("missing account confirmation accepted")
	}
	for _, key := range []string{"createdAt", "lastOperationAt"} {
		zero := maps.Clone(base)
		zero[key] = time.Time{}
		w := frontendRequest(srv, http.MethodPost, path, map[string]any{"account": zero}, srv.token)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "ACCOUNT_SELECTION_CHANGED") {
			t.Errorf("explicit zero %s was not compared to the current account: HTTP %d", key, w.Code)
		}
	}
	for _, bad := range []any{nil, []any{}, map[string]any{}, map[string]any{"extra": "unexpected"}} {
		if w := frontendRequest(srv, http.MethodPost, path, map[string]any{"account": bad}, srv.token); w.Code != http.StatusBadRequest {
			t.Error("malformed account accepted")
		}
	}
	extended := maps.Clone(base)
	extended["proxyUrl"] = "http://fixture.invalid"
	if w := frontendRequest(srv, http.MethodPost, path, map[string]any{"account": extended}, srv.token); w.Code != http.StatusBadRequest {
		t.Error("unexpected operation option accepted")
	}
	if leases.Load() != 0 || calls.Load() != 0 {
		t.Fatal("invalid selection acquired an account or contacted a provider")
	}
	for _, bad := range []any{nil, "", " bad", false, []string{"operation"}} {
		req := maps.Clone(base)
		req["accountVersion"] = bad
		if w := frontendRequest(srv, http.MethodPost, path, map[string]any{"account": req}, srv.token); w.Code != http.StatusBadRequest {
			t.Errorf("malformed accountVersion returned HTTP %d", w.Code)
		}
	}
	// Unrelated display metadata cannot take away a valid operation.
	date := time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC)
	if _, err := manager.SetManualExpiryContext(t.Context(), initial.ID, &date); err != nil {
		t.Fatal(err)
	}
	w := frontendRequest(srv, http.MethodPost, path, map[string]any{"account": base}, srv.token)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "account_busy") || leases.Load() != 1 || calls.Load() != 0 {
		t.Errorf("valid revision did not reach the account guard once: HTTP %d", w.Code)
	}
}

func TestSubscriptionRefreshAPIRejectsUnsupportedOptions(t *testing.T) {
	srv, _, job, _, _, calls := subscriptionAPIFixture(t)
	path := "/api/jobs/" + job.ID + "/refresh-subscription"
	for _, body := range []string{"null", "[]", "", `{"access_token":"injected"}`, `{"proxyUrl":"http://injected"}`, `{"relogin":true}`, "{} {}"} {
		if w := accountInsightAPIRequest(srv, http.MethodPost, path, body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid action accepted: %q %d", body, w.Code)
		}
	}
	if w := accountInsightAPIRequest(srv, http.MethodGet, path, ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatal("GET initiated subscription query")
	}
	if calls.Load() != 0 {
		t.Fatal("input validation contacted upstream")
	}
}

func TestSubscriptionRefreshPublicObservationIsCachedAndIndependentOfInsightsSwitch(t *testing.T) {
	srv, manager, job, _, path, calls := subscriptionAPIFixture(t)
	grant, err := application.LoadAccountInsightGrant(t.Context(), srv.cfg.OutputRoot, manager, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer grant.Release()
	data, _ := os.ReadFile(path)
	digest := sha256.Sum256(data)
	when := time.Now().UTC()
	_, err = grant.Lease.(*jobs.AccountQueryLease).CommitSubscription(t.Context(), jobs.SubscriptionObservation{PlanType: "pro", Source: "chatgpt_accounts", ObservedAt: when, AccountID: "subscription-workspace"}, hex.EncodeToString(digest[:]))
	if err != nil {
		t.Fatal(err)
	}
	grant.Release()
	w := accountInsightAPIRequest(srv, http.MethodGet, "/api/jobs/"+job.ID, "")
	var response map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
		t.Fatal("public observation unavailable")
	}
	if response["planType"] != "pro" || response["subscriptionPlanSource"] != "chatgpt_accounts" || response["subscriptionPlanStale"] != false || response["canRefreshSubscription"] != true || response["subscriptionPlanCheckedAt"] != when.Format(time.RFC3339Nano) {
		t.Fatal("public plan provenance missing", response)
	}
	if srv.insights != nil && srv.insights.Settings().Enabled {
		t.Fatal("fixture unexpectedly enabled global insights")
	}
	if calls.Load() != 0 {
		t.Fatal("local observation read initiated upstream query")
	}
	if strings.Contains(w.Body.String(), hex.EncodeToString(digest[:])) || strings.Contains(w.Body.String(), "subscription-workspace") || strings.Contains(w.Body.String(), "synthetic-subscription-") {
		t.Fatal("private authorization binding leaked")
	}
}

func TestSubscriptionRefreshPersistenceUncertaintyIsNotReportedAsOldState(t *testing.T) {
	srv, manager, initial, _, _, calls := subscriptionAPIFixture(t)
	job, _ := manager.Get(initial.ID)
	w := httptest.NewRecorder()
	srv.subscriptionRefreshError(w, job, jobs.ErrSubscriptionPersistenceUncertain)
	var result map[string]any
	if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &result) != nil || result["outcome"] != "unknown" || result["code"] != "persistence_uncertain" || result["job"] == nil || calls.Load() != 0 {
		t.Fatal("uncertain publication presented as a definite failure", w.Body.String())
	}
	manager.UpdateResult(job.ID, false, "withdrawn")
	w = httptest.NewRecorder()
	srv.subscriptionRefreshError(w, job, jobs.ErrSubscriptionPersistenceUncertain)
	result = nil
	if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &result) != nil || result["outcome"] != "unknown" || result["job"] != nil || calls.Load() != 0 {
		t.Fatal("old uncertain publication included a different operation")
	}
}

func TestSubscriptionRefreshAPICommitsOnlyThePresentedOperation(t *testing.T) {
	for _, name := range []string{"current", "concurrent-expiry", "missing-account", "missing-version"} {
		t.Run(name, func(t *testing.T) {
			srv, manager, initial, _, _, proxyCalls := subscriptionAPIFixture(t)
			job, _ := manager.Get(initial.ID)
			selection := subscriptionConfirmation(srv, job)
			body := map[string]any{"account": selection}
			if name == "missing-account" {
				delete(body, "account")
			} else if name == "missing-version" {
				delete(selection, "accountVersion")
			}
			var requests, releases atomic.Int32
			srv.insightController.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
				return credentialObservationHTTPDoer(func(_ context.Context, req transport.Request) (*transport.Response, error) {
					if requests.Add(1) != 1 || req.Method != http.MethodGet || !strings.HasSuffix(req.URL, "/accounts/check/v4-2023-04-27") {
						return nil, errors.New("unexpected request")
					}
					if name == "concurrent-expiry" {
						date := time.Date(2031, 1, 2, 0, 0, 0, 0, time.UTC)
						if _, err := manager.SetManualExpiryContext(t.Context(), job.ID, &date); err != nil {
							return nil, err
						}
					}
					const reply = `{"accounts":{"subscription-workspace":{"account":{"account_id":"subscription-workspace","plan_type":"pro"},"entitlement":{"expires_at":"2030-01-01T00:00:00Z"}}}}`
					return &transport.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(reply)}, nil
				}), func() { releases.Add(1) }, nil
			})
			w := frontendRequest(srv, http.MethodPost, "/api/jobs/"+job.ID+"/refresh-subscription", body, srv.token)
			if name == "missing-account" || name == "missing-version" {
				after, _ := manager.Get(job.ID)
				if w.Code != http.StatusBadRequest || requests.Load() != 0 || releases.Load() != 0 || proxyCalls.Load() != 0 ||
					after.SubscriptionPlanCheckedAt != nil || after.PlanType != job.PlanType || !manager.MatchesAccountOperation(job) {
					t.Fatal("incomplete account confirmation changed local state or started a query")
				}
				return
			}
			var reply struct {
				Job          map[string]any
				Subscription map[string]any
				Warnings     []any
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Warnings == nil ||
				reply.Job["id"] != job.ID || reply.Job["planType"] != "pro" || reply.Subscription["identityVerified"] != true ||
				reply.Job["subscriptionPlanCheckedAt"] != reply.Subscription["observedAt"] || reply.Job["subscriptionPlanSource"] != reply.Subscription["source"] ||
				requests.Load() != 1 || releases.Load() != 1 || proxyCalls.Load() != 0 || strings.Contains(w.Body.String(), "synthetic-subscription-access") {
				t.Fatalf("inconsistent read-only refresh: http=%d requests=%d releases=%d", w.Code, requests.Load(), releases.Load())
			}
			after, _ := manager.Get(job.ID)
			if after.PlanType != "pro" || after.SubscriptionExpiresAt != "2030-01-01T00:00:00Z" || !manager.MatchesAccountOperation(job) ||
				reply.Job["accountVersion"] != job.AccountVersion() || after.AccountVersion() != job.AccountVersion() {
				t.Fatal("plan was not saved or a new operation was fabricated")
			}
			if name == "concurrent-expiry" && (after.ManualExpiresAt != "2031-01-02T00:00:00Z" || reply.Job["expiresAt"] != after.ManualExpiresAt) {
				t.Fatal("late plan query overwrote a concurrent manual expiry")
			}
		})
	}
}
