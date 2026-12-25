package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

type credentialObservationHTTPDoer func(context.Context, transport.Request) (*transport.Response, error)

func (d credentialObservationHTTPDoer) Do(ctx context.Context, r transport.Request) (*transport.Response, error) {
	return d(ctx, r)
}

// Only the upstream HTTP transport is synthetic. Handler, subject parsing,
// inventory material, production providers, leases and persisted services are real.
type credentialObservationHTTPFixture struct {
	t        *testing.T
	s        *Server
	item     inventory.Item
	account  *jobs.Job
	workflow atomic.Int32
	mu       sync.Mutex
	requests []transport.Request
	reply    credentialObservationHTTPDoer
	pending  map[string]credentialObservationAttempt
}

type credentialObservationAttempt struct {
	id, attemptID string
}

const credentialObservationEmail = "observation@example.invalid"

func credentialObservationDocument(suffix string) map[string]any {
	return map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": credentialObservationEmail,
		"access_token":       "synthetic-observation-credential-access-" + suffix,
		"refresh_token":      "synthetic-observation-credential-refresh-" + suffix,
		"chatgpt_account_id": "credential-workspace", "chatgpt_user_id": "credential-owner",
		"expires_at": "2099-01-01T00:00:00Z",
	}}
}

func newCredentialObservationHTTPFixture(t *testing.T, edit ...func(map[string]any)) *credentialObservationHTTPFixture {
	t.Helper()
	f := &credentialObservationHTTPFixture{t: t, s: newManualInventoryTestServer(t)}
	f.item = f.importCredential("first", edit...)
	job, err := f.s.jobs.Submit(jobs.Spec{ID: f.item.ID, Email: credentialObservationEmail, ImportOnly: true,
		Input: map[string]any{"password": "synthetic-observation-login-password", "proxyUrl": "", "authorizationMethod": "chatgpt"}})
	if err != nil {
		t.Fatal(err)
	}
	document := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{
		"platform": "openai", "type": "oauth", "credentials": map[string]any{
			"client_id": protocol.DefaultCodexClientID, "email": credentialObservationEmail,
			"access_token": "synthetic-observation-account-access", "refresh_token": "synthetic-observation-account-refresh",
			"chatgpt_account_id": "account-workspace", "chatgpt_user_id": "account-owner",
		}, "extra": map[string]any{"email": credentialObservationEmail, "account_id": "account-workspace", "client_id": protocol.DefaultCodexClientID},
	}}}
	if err := protocol.WritePrivateJSON(filepath.Join(f.s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"), document); err != nil {
		t.Fatal(err)
	}
	f.s.jobs.UpdateResult(job.ID, true, "synthetic saved authorization")
	f.account, _ = f.s.jobs.Get(job.ID)
	f.s.jobs.SetRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		f.workflow.Add(1)
		return errors.New("observation must not start an account workflow")
	})
	f.s.jobs.Start()
	f.installTransport()
	f.s.StartAccountInsights(t.Context())
	f.s.StartAccountQuality(t.Context())
	accountInsightAPISettings(t, f.s, true)
	settings := enableQualityAPI(t, f.s)
	settings.CooldownSeconds = 0
	w := f.request(http.MethodPut, "/api/account-quality/settings", settings)
	if w.Code != http.StatusOK {
		t.Fatalf("quality fixture settings: HTTP %d %s", w.Code, w.Body.String())
	}
	t.Cleanup(func() {
		f.s.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := f.s.jobs.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return f
}

func (f *credentialObservationHTTPFixture) subject() string { return "credential:" + f.item.ID }

func (f *credentialObservationHTTPFixture) importCredential(suffix string, edit ...func(map[string]any)) inventory.Item {
	f.t.Helper()
	document := credentialObservationDocument(suffix)
	for _, update := range edit {
		update(document)
	}
	data, err := json.Marshal(document)
	if err != nil {
		f.t.Fatal(err)
	}
	batch, err := f.s.inventory.Import(f.t.Context(), "observation-"+suffix, []inventory.File{{Name: "authorization.json", Data: data}})
	if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
		f.t.Fatalf("observation import: %v %+v", err, batch.Results)
	}
	item, err := f.s.inventory.Get(f.t.Context(), batch.Results[0].ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return item
}

func (f *credentialObservationHTTPFixture) installTransport() {
	f.t.Helper()
	if f.s.insightController == nil || f.s.quality == nil {
		f.t.Fatal("production observation controllers were not initialized")
	}
	factory := application.ReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
		return credentialObservationHTTPDoer(f.do), func() {}, nil
	})
	f.s.insightController.SetReadOnlyTransportFactory(factory)
	f.s.quality.SetReadOnlyTransportFactory(factory)
}

func (f *credentialObservationHTTPFixture) do(ctx context.Context, r transport.Request) (*transport.Response, error) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	reply := f.reply
	f.mu.Unlock()
	u, err := url.Parse(r.URL)
	if err != nil || u.Scheme != "https" || u.Host != "chatgpt.com" || u.User != nil || u.Fragment != "" || u.RawPath != "" ||
		r.Headers.Get("Cookie") != "" || r.Headers.Get("Openai-Sentinel-Token") != "" ||
		r.Headers.Get("Authorization") == "" || r.Headers.Get("Chatgpt-Account-Id") == "" || !r.SingleAttempt {
		f.t.Errorf("observation escaped its fixed, session-free transport: %s %s", r.Method, r.URL)
		return nil, errors.New("unexpected observation transport")
	}
	query, queryErr := url.ParseQuery(u.RawQuery)
	subscriptionFallback := r.Method == http.MethodGet && u.Path == "/backend-api/subscriptions" && queryErr == nil &&
		len(query) == 1 && len(query["account_id"]) == 1 && query.Get("account_id") == r.Headers.Get("Chatgpt-Account-Id")
	allowed := u.RawQuery == "" && (r.Method == http.MethodGet && (u.Path == "/backend-api/wham/usage" || u.Path == "/backend-api/accounts/check/v4-2023-04-27") ||
		r.Method == http.MethodPost && u.Path == "/backend-api/codex/responses") || subscriptionFallback
	if !allowed || r.RetryBeforeSend || r.RetryReadOnly {
		f.t.Errorf("observation attempted an unrelated endpoint or retry: %s %s", r.Method, r.URL)
		return nil, errors.New("unexpected observation operation")
	}
	if reply != nil {
		return reply(ctx, r)
	}
	return f.response(r), nil
}

func (f *credentialObservationHTTPFixture) response(r transport.Request) *transport.Response {
	workspace := r.Headers.Get("Chatgpt-Account-Id")
	var value any
	contentType := "application/json"
	if strings.HasSuffix(r.URL, "/wham/usage") {
		used := 0
		if workspace == "account-workspace" {
			used = 73
		} else if strings.HasSuffix(r.Headers.Get("Authorization"), "-replacement") {
			used = 26
		}
		value = map[string]any{"account_id": workspace, "email": credentialObservationEmail,
			"rate_limit": map[string]any{"allowed": true, "limit_reached": false,
				"primary_window": map[string]any{"used_percent": used, "limit_window_seconds": 18000, "reset_after_seconds": 60}}}
	} else if strings.Contains(r.URL, "/accounts/check/") {
		value = map[string]any{"accounts": map[string]any{workspace: map[string]any{
			"account":     map[string]any{"account_id": workspace, "email": credentialObservationEmail, "plan_type": "plus"},
			"entitlement": map[string]any{"expires_at": "2031-02-03T00:00:00Z"},
		}}}
	} else if strings.Contains(r.URL, "/backend-api/subscriptions?") {
		value = map[string]any{"account_id": workspace, "email": credentialObservationEmail,
			"plan_type": "plus", "active_until": "2031-02-03T00:00:00Z"}
	} else {
		var request struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(r.Body, &request)
		answer := "21"
		if workspace == "account-workspace" {
			answer = "29"
		}
		value = map[string]any{"type": "response.completed", "response": map[string]any{
			"id": "synthetic-observation-response", "object": "response", "status": "completed", "model": request.Model,
			"output": []any{map[string]any{"id": "synthetic-message", "type": "message", "role": "assistant", "status": "completed",
				"content": []any{map[string]any{"type": "output_text", "text": answer}}}},
		}}
		contentType = "text/event-stream"
	}
	data, err := json.Marshal(value)
	if err != nil {
		f.t.Error(err)
	}
	if contentType == "text/event-stream" {
		data = []byte("data: " + string(data) + "\n\n")
	}
	return &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}}, Body: data}
}

func (f *credentialObservationHTTPFixture) setReply(reply credentialObservationHTTPDoer) {
	f.mu.Lock()
	f.reply = reply
	f.mu.Unlock()
}

func (f *credentialObservationHTTPFixture) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *credentialObservationHTTPFixture) requestOperations() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	operations := make(map[string]int)
	for _, r := range f.requests {
		operations[r.Method+" "+r.URL]++
	}
	return operations
}

func (f *credentialObservationHTTPFixture) request(method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	w := frontendRequest(f.s, method, path, body, f.s.token)
	for _, secret := range []string{"synthetic-observation-credential-access", "synthetic-observation-credential-refresh", "synthetic-observation-account-access", "synthetic-observation-account-refresh", "synthetic-observation-login-password"} {
		if strings.Contains(w.Body.String(), secret) {
			f.t.Fatalf("HTTP %s %s exposed private observation material", method, path)
		}
	}
	return w
}

func (f *credentialObservationHTTPFixture) refresh(kind, id string) {
	f.t.Helper()
	w := f.request(http.MethodPost, "/api/account-"+kind+"/refresh", f.refreshBody(id))
	var receipt struct {
		Accepted []string `json:"accepted"`
		Merged   []string `json:"merged"`
		QueryID  string   `json:"queryId"`
		CheckID  string   `json:"checkId"`
	}
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &receipt) != nil ||
		!reflect.DeepEqual(receipt.Accepted, []string{id}) || len(receipt.Merged) != 0 {
		f.t.Fatalf("%s did not admit its exact subject: HTTP %d %s", kind, w.Code, w.Body.String())
	}
	attemptID := receipt.QueryID
	if kind == "quality" {
		attemptID = receipt.CheckID
	}
	if attemptID == "" {
		f.t.Fatal("observation admission omitted its attempt receipt", kind)
	}
	if f.pending == nil {
		f.pending = make(map[string]credentialObservationAttempt)
	}
	f.pending[kind] = credentialObservationAttempt{id: id, attemptID: attemptID}
}

func (f *credentialObservationHTTPFixture) refreshBody(id string) map[string]any {
	body := map[string]any{"ids": []string{id}}
	if strings.HasPrefix(id, "credential:") {
		body["authorizationRevisions"] = map[string]string{id: inventory.QueryRevision(f.item)}
	} else {
		row := f.insights(id)[id]
		body["accountVersions"] = map[string]string{id: row.AccountVersion}
		body["authorizationRevisions"] = map[string]string{id: row.AuthorizationRevision}
	}
	return body
}

func (f *credentialObservationHTTPFixture) waitIdle(kind string) {
	f.t.Helper()
	pending, ok := f.pending[kind]
	if !ok {
		f.t.Fatal("observation wait has no accepted attempt", kind)
	}
	waitAccountInsightAPI(f.t, func() bool {
		// An empty queue/active count alone is not a completion receipt: a
		// dispatcher can be between dequeue and execution. Wait for this exact
		// attempt's committed terminal state and subsequent lease cleanup.
		if kind == "insights" {
			row, _, err := f.s.insights.SnapshotWithError(pending.id)
			if err != nil && !errors.Is(err, accountinsight.ErrAccountsUnavailable) {
				f.t.Fatal("observation completion read failed", err)
			}
			queued, active := f.s.insights.Activity()
			return row.LastAttempt.QueryID == pending.attemptID && row.LastAttempt.FinishedAt != nil && queued == 0 && active == 0
		}
		rows, _, err := f.s.quality.Service.SnapshotsChecked([]string{pending.id})
		if err != nil && !errors.Is(err, accountquality.ErrAccountsUnavailable) {
			f.t.Fatal("probe completion read failed", err)
		}
		attempt := rows[pending.id].LastAttempt
		return attempt.CheckID == pending.attemptID && attempt.FinishedAt != nil && f.s.quality.Activity() == 0
	})
	delete(f.pending, kind)
}

func (f *credentialObservationHTTPFixture) insights(ids ...string) map[string]accountinsight.Snapshot {
	f.t.Helper()
	w := f.request(http.MethodGet, "/api/account-insights?ids="+url.QueryEscape(strings.Join(ids, ",")), nil)
	var result struct {
		Snapshots map[string]accountinsight.Snapshot `json:"snapshots"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		f.t.Fatalf("insight read: HTTP %d %s", w.Code, w.Body.String())
	}
	return result.Snapshots
}

func (f *credentialObservationHTTPFixture) quality(ids ...string) map[string]accountquality.Snapshot {
	f.t.Helper()
	w := f.request(http.MethodGet, "/api/account-quality?ids="+url.QueryEscape(strings.Join(ids, ",")), nil)
	var result struct {
		Snapshots map[string]accountquality.Snapshot `json:"snapshots"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		f.t.Fatalf("probe read: HTTP %d %s", w.Code, w.Body.String())
	}
	return result.Snapshots
}

func credentialObservationUsed(s accountinsight.Snapshot) (float64, bool) {
	if s.Usage == nil || len(s.Usage.Windows) == 0 || s.Usage.Windows[0].UsedPercent == nil {
		return 0, false
	}
	return *s.Usage.Windows[0].UsedPercent, true
}

func (f *credentialObservationHTTPFixture) assertNoAccountWorkflow() {
	f.t.Helper()
	current, ok := f.s.jobs.Get(f.account.ID)
	if !ok || len(f.s.jobs.List()) != 1 || f.workflow.Load() != 0 || f.s.jobs.QueuePosition(f.account.ID) != 0 ||
		current.Attempts != f.account.Attempts || current.Operation != f.account.Operation || current.Status != f.account.Status ||
		current.LastOperationType != f.account.LastOperationType || !current.LastOperationAt.Equal(f.account.LastOperationAt) ||
		current.TOTPResetPhase != f.account.TOTPResetPhase || current.TOTPIntentID != f.account.TOTPIntentID {
		f.t.Fatal("credential observation changed or scheduled a same-ID account workflow")
	}
}

func (f *credentialObservationHTTPFixture) restart() {
	f.t.Helper()
	previous := f.s
	previous.Close()
	f.s = NewServer(previous.cfg, previous.jobs, embed.FS{}, nil, previous.monitorVault)
	if err := f.s.InitializationError(); err != nil {
		f.t.Fatal("production restart failed", err)
	}
	f.installTransport()
	f.s.StartAccountInsights(f.t.Context())
	f.s.StartAccountQuality(f.t.Context())
}

func credentialObservationCache(t *testing.T, s *Server, kind, id string) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(id))
	data, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "account-"+kind, hex.EncodeToString(sum[:])+".json"))
	if err != nil {
		t.Fatal("observation cache was not persisted", kind, err)
	}
	return data
}

func TestCredentialObservationsHTTPSameRawIDAndRestartKeepSourcesSeparate(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	raw, typed := f.item.ID, f.subject()
	for _, kind := range []string{"insights", "quality"} {
		for _, id := range []string{raw, typed} {
			f.refresh(kind, id)
			f.waitIdle(kind)
		}
	}
	check := func() {
		rows := f.insights(raw, typed)
		accountUsed, accountOK := credentialObservationUsed(rows[raw])
		credentialUsed, credentialOK := credentialObservationUsed(rows[typed])
		if len(rows) != 2 || !accountOK || !credentialOK || accountUsed != 73 || credentialUsed != 0 ||
			rows[raw].ID != raw || rows[typed].ID != typed || rows[typed].AuthorizationRevision != inventory.QueryRevision(f.item) {
			t.Fatal("same raw ID merged account/credential usage or lost a valid zero")
		}
		probes := f.quality(raw, typed)
		if len(probes) != 2 || probes[raw].LastResult == nil || probes[typed].LastResult == nil ||
			probes[raw].LastResult.Score != 0 || probes[typed].LastResult.Score != modelprobe.TotalQuestions ||
			len(probes[typed].ProbeHistory) != 1 || probes[typed].AuthorizationRevision != inventory.QueryRevision(f.item) {
			t.Fatal("same raw ID merged probe results, history or authorization revision")
		}
	}
	check()
	beforeRequests := f.requestCount()
	credentialCache := credentialObservationCache(t, f.s, "insights", typed)
	probeCache := credentialObservationCache(t, f.s, "quality", typed)
	f.restart()
	check()
	if f.requestCount() != beforeRequests || !bytes.Equal(credentialCache, credentialObservationCache(t, f.s, "insights", typed)) ||
		!bytes.Equal(probeCache, credentialObservationCache(t, f.s, "quality", typed)) {
		t.Fatal("production initialization pruned credential history or replayed observations")
	}
	f.assertNoAccountWorkflow()
}

func TestCredentialObservationsHTTPRejectsMalformedSubjectsAndAccountFallback(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	for _, kind := range []string{"insights", "quality"} {
		for _, body := range []map[string]any{
			{"ids": []string{f.subject()}},
			{"ids": []string{f.subject()}, "authorizationRevisions": map[string]string{}},
			{"ids": []string{f.subject()}, "authorizationRevisions": map[string]string{f.item.ID: inventory.QueryRevision(f.item)}},
		} {
			if w := f.request(http.MethodPost, "/api/account-"+kind+"/refresh", body); w.Code != http.StatusBadRequest {
				t.Fatal("credential admission accepted a missing or differently scoped authorization revision", kind, w.Code)
			}
		}
	}
	for _, id := range []string{"credential:", "credential:not-hex", "credential:" + strings.Repeat("A", 64), "credential:" + strings.Repeat("a", 63), "credential:../escape", "account:" + f.item.ID, "inventory:" + f.item.ID, "credential:credential:" + f.item.ID} {
		for _, kind := range []string{"insights", "quality"} {
			for _, request := range []struct {
				method, path string
				body         any
			}{
				{http.MethodGet, "/api/account-" + kind + "?ids=" + url.QueryEscape(id), nil},
				{http.MethodPost, "/api/account-" + kind + "/refresh", map[string]any{"ids": []string{id}}},
			} {
				w := f.request(request.method, request.path, request.body)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("malformed %s subject accepted: %q HTTP %d", kind, id, w.Code)
				}
			}
		}
	}
	for _, action := range []string{"relogin", "retry", "regenerate", "setup-2fa", "complete-2fa", "add-password", "refresh-subscription"} {
		w := f.request(http.MethodPost, "/api/jobs/"+f.subject()+"/"+action, map[string]any{})
		if w.Code < 400 {
			t.Fatalf("credential subject fell back to its same-ID account: %s HTTP %d", action, w.Code)
		}
	}
	if f.requestCount() != 0 {
		t.Fatal("invalid subject dispatched upstream")
	}
	f.assertNoAccountWorkflow()
}

func TestCredentialObservationsHTTPAuthorizationAndMaintenanceFenceDispatch(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	for _, kind := range []string{"insights", "quality"} {
		w := frontendRequest(f.s, http.MethodPost, "/api/account-"+kind+"/refresh", f.refreshBody(f.subject()), "wrong-token")
		if w.Code != http.StatusForbidden {
			t.Fatalf("unauthenticated credential %s accepted: HTTP %d", kind, w.Code)
		}
	}
	w := f.request(http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0})
	if w.Code != http.StatusOK {
		t.Fatalf("maintenance fixture: HTTP %d %s", w.Code, w.Body.String())
	}
	for _, kind := range []string{"insights", "quality"} {
		w := f.request(http.MethodPost, "/api/account-"+kind+"/refresh", f.refreshBody(f.subject()))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "MAINTENANCE_ACTIVE") {
			t.Fatalf("maintenance admitted credential %s: HTTP %d %s", kind, w.Code, w.Body.String())
		}
		if w := f.request(http.MethodGet, "/api/account-"+kind+"?ids="+url.QueryEscape(f.subject()), nil); w.Code != http.StatusOK {
			t.Fatal("maintenance blocked a local observation read", kind, w.Code)
		}
	}
	if f.requestCount() != 0 {
		t.Fatal("authorization or maintenance rejection contacted upstream")
	}
	f.assertNoAccountWorkflow()
}

func TestCredentialObservationsHTTPUpstreamRejectionNeverRefreshesOrLogsIn(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newCredentialObservationHTTPFixture(t)
			material, err := f.s.inventory.Download(t.Context(), f.item.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			f.setReply(func(context.Context, transport.Request) (*transport.Response, error) {
				return &transport.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"error":{"code":"invalid_token","message":"synthetic-observation-credential-access-first"}}`)}, nil
			})
			for _, kind := range []string{"insights", "quality"} {
				f.refresh(kind, f.subject())
				f.waitIdle(kind)
			}
			query := f.insights(f.subject())[f.subject()]
			probe := f.quality(f.subject())[f.subject()]
			if query.Usage != nil || query.LastAttempt.Status == "success" || probe.LastResult != nil || probe.LastAttempt.Status != "failed" {
				t.Fatal("rejected credential authorization produced a successful observation")
			}
			if len(query.Errors) == 0 || probe.LastAttempt.HTTPStatus != status {
				t.Fatal("upstream refusal lost its observation diagnostics")
			}
			after, err := f.s.inventory.Download(t.Context(), f.item.ID, false)
			current, readErr := f.s.inventory.Get(t.Context(), f.item.ID)
			if err != nil || readErr != nil || !bytes.Equal(material, after) || current.Generation != f.item.Generation || current.State != f.item.State || current.OperationID != f.item.OperationID {
				t.Fatal("observation refusal refreshed or altered inventory material", err, readErr)
			}
			// Subscription has one fixed read-only fallback. Each permitted
			// endpoint is attempted once; refusal never starts token refresh/login.
			wantOperations := map[string]int{
				"GET https://chatgpt.com/backend-api/wham/usage":                                    1,
				"GET https://chatgpt.com/backend-api/accounts/check/v4-2023-04-27":                  1,
				"GET https://chatgpt.com/backend-api/subscriptions?account_id=credential-workspace": 1,
				"POST https://chatgpt.com/backend-api/codex/responses":                              1,
			}
			if got := f.requestOperations(); !reflect.DeepEqual(got, wantOperations) {
				t.Fatalf("authorization failure retried or dispatched unrelated work: %#v", got)
			}
			f.assertNoAccountWorkflow()
		})
	}
}

func TestCredentialObservationsHTTPAuthorizationReplacementInvalidatesOnlyCredentialCache(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	for _, kind := range []string{"insights", "quality"} {
		for _, id := range []string{f.item.ID, f.subject()} {
			f.refresh(kind, id)
			f.waitIdle(kind)
		}
	}
	previous := f.item
	changes, err := f.s.inventory.Remove(t.Context(), []inventory.Selection{{ID: previous.ID, Revision: previous.Revision}})
	if err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal("credential replacement removal failed", err, changes)
	}
	f.item = f.importCredential("replacement")
	if f.item.ID != previous.ID || f.item.Generation <= previous.Generation || inventory.QueryRevision(f.item) == inventory.QueryRevision(previous) {
		t.Fatal("replacement fixture did not change the authorization generation")
	}
	query := f.insights(f.item.ID, f.subject())
	probe := f.quality(f.item.ID, f.subject())
	if query[f.subject()].Usage != nil && !query[f.subject()].Stale || probe[f.subject()].LastResult != nil && !probe[f.subject()].Stale {
		t.Fatal("old credential generation remained a current observation")
	}
	if used, ok := credentialObservationUsed(query[f.item.ID]); !ok || used != 73 || probe[f.item.ID].LastResult == nil {
		t.Fatal("credential replacement invalidated the same raw-ID account cache")
	}
	beforeStale := f.requestCount()
	for _, kind := range []string{"insights", "quality"} {
		w := f.request(http.MethodPost, "/api/account-"+kind+"/refresh", map[string]any{
			"ids": []string{f.subject()}, "authorizationRevisions": map[string]string{f.subject(): inventory.QueryRevision(previous)},
		})
		if w.Code != http.StatusConflict {
			t.Fatalf("old authorization revision admitted %s against its replacement: HTTP %d %s", kind, w.Code, w.Body.String())
		}
	}
	if f.requestCount() != beforeStale {
		t.Fatal("stale authorization request reached the replacement grant")
	}
	for _, kind := range []string{"insights", "quality"} {
		f.refresh(kind, f.subject())
		f.waitIdle(kind)
	}
	current := f.insights(f.subject())[f.subject()]
	if used, ok := credentialObservationUsed(current); !ok || used != 26 || current.AuthorizationRevision != inventory.QueryRevision(f.item) {
		t.Fatal("replacement query reused the old grant or revision")
	}
	f.assertNoAccountWorkflow()
}

func TestCredentialObservationsHTTPActiveLeaseRejectsMutationAndLateResponse(t *testing.T) {
	for _, kind := range []string{"insights", "quality"} {
		t.Run(kind, func(t *testing.T) {
			f := newCredentialObservationHTTPFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			f.setReply(func(ctx context.Context, r transport.Request) (*transport.Response, error) {
				once.Do(func() { close(entered) })
				select {
				case <-release:
					return f.response(r), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			f.refresh(kind, f.subject())
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("credential observation did not reach its actual transport")
			}
			var releaseOnce sync.Once
			finish := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(finish)
			changes, err := f.s.inventory.Remove(t.Context(), []inventory.Selection{{ID: f.item.ID, Revision: f.item.Revision}})
			if err != nil || len(changes) != 1 || changes[0].Code == "LOCAL_REMOVED" || changes[0].Code == "LOCAL_REMOVAL_PENDING" {
				t.Fatal("active observation lost its inventory lease", err, changes)
			}
			path := filepath.Join(f.s.cfg.OutputRoot, "credential-inventory", "v1", "items", f.item.ID+".json")
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			// A filesystem fault bypasses cooperative writers. It must still be
			// caught by the retained real lease before the late response commits.
			if err := privatefile.Write(t.Context(), path, []byte("{unreadable-observation-owner")); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = privatefile.Write(context.Background(), path, original) })
			finish()
			f.waitIdle(kind)
			if err := privatefile.Write(t.Context(), path, original); err != nil {
				t.Fatal(err)
			}
			if kind == "insights" {
				if f.insights(f.subject())[f.subject()].Usage != nil {
					t.Fatal("late usage survived loss of credential ownership")
				}
			} else if f.quality(f.subject())[f.subject()].LastResult != nil {
				t.Fatal("late probe survived loss of credential ownership")
			}
			f.assertNoAccountWorkflow()
		})
	}
}

func TestCredentialObservationsHTTPReadFailureAndProductionRestartPreserveHistory(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	for _, kind := range []string{"insights", "quality"} {
		f.refresh(kind, f.subject())
		f.waitIdle(kind)
	}
	query := f.insights(f.subject())[f.subject()]
	probe := f.quality(f.subject())[f.subject()]
	if _, ok := credentialObservationUsed(query); !ok || !query.Persisted || !probe.Persisted || probe.LastResult == nil || len(probe.ProbeHistory) != 1 {
		t.Fatalf("history fixture did not finish and persist its observations: query=%+v probe=%+v", query.LastAttempt, probe.LastAttempt)
	}
	queryCache := credentialObservationCache(t, f.s, "insights", f.subject())
	probeCache := credentialObservationCache(t, f.s, "quality", f.subject())
	beforeRequests := f.requestCount()
	path := filepath.Join(f.s.cfg.OutputRoot, "credential-inventory", "v1", "items", f.item.ID+".json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), path, []byte("{incomplete-credential-directory")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = privatefile.Write(context.Background(), path, original) })
	if err := f.s.insights.PruneDeleted(t.Context()); err == nil {
		t.Fatal("unreadable credential owner was treated as a complete empty directory")
	}
	for _, kind := range []string{"insights", "quality"} {
		w := f.request(http.MethodPost, "/api/account-"+kind+"/refresh", f.refreshBody(f.subject()))
		var receipt struct{ Accepted, Merged []string }
		_ = json.Unmarshal(w.Body.Bytes(), &receipt)
		if len(receipt.Accepted)+len(receipt.Merged) != 0 {
			t.Fatal("unreadable credential directory admitted observation", kind, w.Code)
		}
	}
	f.restart()
	if !bytes.Equal(queryCache, credentialObservationCache(t, f.s, "insights", f.subject())) ||
		!bytes.Equal(probeCache, credentialObservationCache(t, f.s, "quality", f.subject())) {
		t.Fatal("read error during startup pruned or rewrote saved observations")
	}
	if err := privatefile.Write(t.Context(), path, original); err != nil {
		t.Fatal(err)
	}
	query = f.insights(f.subject())[f.subject()]
	probe = f.quality(f.subject())[f.subject()]
	if _, ok := credentialObservationUsed(query); !ok || probe.LastResult == nil || len(probe.ProbeHistory) != 1 || f.requestCount() != beforeRequests {
		t.Fatal("restored credential owner failed to recover history locally or replayed work")
	}
	f.assertNoAccountWorkflow()
}

func TestCredentialObservationsHTTPUnrelatedBrokenCredentialDoesNotBlockExactSubjects(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	unrelated := f.importCredential("unrelated", func(document map[string]any) {
		grant := document["credentials"].(map[string]any)
		grant["email"], grant["chatgpt_user_id"], grant["chatgpt_account_id"] = "unrelated@example.invalid", "unrelated-owner", "unrelated-workspace"
	})
	path := filepath.Join(f.s.cfg.OutputRoot, "credential-inventory", "v1", "items", unrelated.ID+".json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), path, []byte("{unrelated-owner-unreadable")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = privatefile.Write(context.Background(), path, original) })
	for _, kind := range []string{"insights", "quality"} {
		for _, id := range []string{f.item.ID, f.subject()} {
			f.refresh(kind, id)
			f.waitIdle(kind)
		}
	}
	queries := f.insights(f.item.ID, f.subject())
	probes := f.quality(f.item.ID, f.subject())
	for _, id := range []string{f.item.ID, f.subject()} {
		if _, ok := credentialObservationUsed(queries[id]); !ok || probes[id].LastResult == nil {
			t.Fatal("an unrelated unreadable credential poisoned an exact healthy observation", id)
		}
	}
	// Whole-directory cleanup still needs a complete inventory; successful
	// scoped work must not turn this failure into permission to delete caches.
	if err := f.s.insights.PruneDeleted(t.Context()); err == nil {
		t.Fatal("scoped success incorrectly made incomplete-directory cleanup safe")
	}
	f.assertNoAccountWorkflow()
}

func TestCredentialObservationsHTTPManualWorksAcrossAllMonitorSelections(t *testing.T) {
	for _, pool := range []string{"paused", "enabled"} {
		for _, target := range []string{"sub2api", "cpa"} {
			for _, policy := range []string{"enabled", "disabled"} {
				t.Run(pool+"/"+target+"/"+policy, func(t *testing.T) {
					f := newCredentialObservationHTTPFixture(t)
					// A paused monitor needs no service connection. Explicit observations of
					// both subjects also work when a service is configured and enabled.
					if pool == "enabled" {
						connectSharedMonitors(t, f.s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
					}
					applyPoolV3(t, f.s, observationPipelineBody(t, f.s, target, pool == "enabled"))
					if !f.s.observationAutomaticAllowed(f.item.ID) || !f.s.observationAutomaticAllowed(f.subject()) {
						t.Fatal("monitor target restricted the observation service's own admission")
					}
					if policy == "disabled" {
						before := f.requestCount()
						accountInsightAPISettings(t, f.s, false)
						settings, err := f.s.quality.Service.Settings()
						if err != nil {
							t.Fatal(err)
						}
						settings.Enabled = false
						if w := f.request(http.MethodPut, "/api/account-quality/settings", settings); w.Code != http.StatusOK {
							t.Fatal("could not disable automatic upload checks", w.Code)
						}
						if f.requestCount() != before {
							t.Fatal("changing the policy dispatched an observation")
						}
					}
					for _, kind := range []string{"insights", "quality"} {
						for _, id := range []string{f.item.ID, f.subject()} {
							f.refresh(kind, id)
							f.waitIdle(kind)
						}
					}
					if used, ok := credentialObservationUsed(f.insights(f.subject())[f.subject()]); !ok || used != 0 ||
						f.quality(f.subject())[f.subject()].LastResult == nil {
						t.Fatal("monitor policy blocked an independent manual observation")
					}
					ops := f.requestOperations()
					if ops["GET https://chatgpt.com/backend-api/wham/usage"] != 2 || ops["POST https://chatgpt.com/backend-api/codex/responses"] != 2 {
						t.Fatal("expected exactly one usage query and one probe per subject")
					}
					f.assertNoAccountWorkflow()
				})
			}
		}
	}
}

func TestCredentialObservationsHTTPTargetSwitchRetainsExplicitInflightWork(t *testing.T) {
	for _, kind := range []string{"insights", "quality"} {
		t.Run(kind, func(t *testing.T) {
			f := newCredentialObservationHTTPFixture(t)
			applyPoolV3(t, f.s, observationPipelineBody(t, f.s, "sub2api", false))
			entered, release := make(chan struct{}), make(chan struct{})
			var enteredOnce, releaseOnce sync.Once
			finish := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(finish)
			f.setReply(func(ctx context.Context, r transport.Request) (*transport.Response, error) {
				enteredOnce.Do(func() { close(entered) })
				select {
				case <-release:
					return f.response(r), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			f.refresh(kind, f.subject())
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("manual observation did not start")
			}
			applyPoolV3(t, f.s, observationPipelineBody(t, f.s, "cpa", false))
			finish()
			f.waitIdle(kind)
			if kind == "insights" {
				if _, ok := credentialObservationUsed(f.insights(f.subject())[f.subject()]); !ok {
					t.Fatal("target save cancelled or discarded an explicit query")
				}
			} else if f.quality(f.subject())[f.subject()].LastResult == nil {
				t.Fatal("target save cancelled or discarded an explicit probe")
			}
			f.assertNoAccountWorkflow()
		})
	}
}

func credentialObservationObject(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var result map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("credential projection: HTTP %d %s", w.Code, w.Body.String())
	}
	return result
}

func credentialObservationCompareCapabilities(t *testing.T, want, got map[string]any) {
	t.Helper()
	for _, field := range []string{"authorizationMethod", "authorizationRevision", "canQuery", "queryUnavailableReason", "canCheck", "checkUnavailableReason", "canRefreshSubscription", "subscriptionRefreshUnavailableReason", "canEditExpiration", "expirationEditUnavailableReason"} {
		if !reflect.DeepEqual(want[field], got[field]) {
			t.Fatalf("credential public capability %s differs across projections: %#v != %#v", field, want[field], got[field])
		}
	}
}

func (f *credentialObservationHTTPFixture) assertPublicCapabilities(reference map[string]any) {
	f.t.Helper()
	item := credentialObservationObject(f.t, f.request(http.MethodGet, "/api/inventory/items/"+f.item.ID, nil))
	credentialObservationCompareCapabilities(f.t, reference, item)
	directory := credentialObservationObject(f.t, f.request(http.MethodGet, "/api/account-directory?type=all&pageSize=20", nil))
	for _, projection := range []string{"items", "selection"} {
		entries, ok := directory[projection].([]any)
		if !ok {
			f.t.Fatal("directory lost its typed projection", projection)
		}
		found := false
		for _, value := range entries {
			row, ok := value.(map[string]any)
			if !ok || row["id"] != f.subject() {
				continue
			}
			credential, ok := row["credential"].(map[string]any)
			if !ok || row["type"] != "credential" || row["account"] != nil {
				f.t.Fatal("credential projection entered account domain", projection)
			}
			credentialObservationCompareCapabilities(f.t, reference, credential)
			found = true
		}
		if !found {
			f.t.Fatal("directory omitted credential capability projection", projection)
		}
	}
}

func TestCredentialObservationsHTTPPublicCapabilitiesStayConsistent(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "valid"
		if expired {
			name = "expired"
		}
		t.Run(name, func(t *testing.T) {
			f := newCredentialObservationHTTPFixture(t, func(document map[string]any) {
				if expired {
					document["credentials"].(map[string]any)["expires_at"] = "2020-01-01T00:00:00Z"
				}
			})
			item := credentialObservationObject(t, f.request(http.MethodGet, "/api/inventory/items/"+f.item.ID, nil))
			if item["authorizationMethod"] != "chatgpt" || item["authorizationRevision"] != inventory.QueryRevision(f.item) {
				t.Fatal("inventory item lost its stable observation identity")
			}
			for _, pair := range [][2]string{{"canQuery", "queryUnavailableReason"}, {"canCheck", "checkUnavailableReason"}, {"canRefreshSubscription", "subscriptionRefreshUnavailableReason"}} {
				if value, ok := item[pair[0]].(bool); !ok || value == expired {
					t.Fatal("credential capability ignored grant availability", pair[0])
				}
				reason, _ := item[pair[1]].(string)
				if (reason != "") != expired {
					t.Fatal("credential capability lost its unavailable reason", pair[1])
				}
			}
			if _, ok := item["canEditExpiration"].(bool); !ok {
				t.Fatal("independent expiration capability missing")
			}
			f.assertPublicCapabilities(item)
			if expired {
				// Bypassing a disabled UI control must not borrow the valid
				// same-ID account grant or begin token refresh/login.
				for _, kind := range []string{"insights", "quality"} {
					w := f.request(http.MethodPost, "/api/account-"+kind+"/refresh", f.refreshBody(f.subject()))
					var receipt struct{ Accepted, Merged []string }
					if json.Unmarshal(w.Body.Bytes(), &receipt) != nil || len(receipt.Accepted)+len(receipt.Merged) != 0 {
						t.Fatal("expired credential was admitted despite its actual grant boundary", kind, w.Code)
					}
				}
			}
			if f.requestCount() != 0 {
				t.Fatal("public capability projection started an upstream request")
			}
			f.assertNoAccountWorkflow()
		})
	}
}

func TestCredentialObservationsHTTPMetadataReceiptsKeepPublicObservationAuthority(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	before := credentialObservationObject(t, f.request(http.MethodGet, "/api/inventory/items/"+f.item.ID, nil))
	body := map[string]any{"revision": f.item.Revision, "generation": f.item.Generation}
	response := credentialObservationObject(t, f.request(http.MethodPost, "/api/inventory/items/"+f.item.ID+"/refresh-subscription", body))
	item, ok := response["item"].(map[string]any)
	if !ok || item["id"] != f.item.ID || item["generation"] != before["generation"] || item["revision"] != before["revision"].(float64)+1 {
		t.Fatal("subscription receipt lost the exact credential generation or metadata revision")
	}
	credentialObservationCompareCapabilities(t, before, item)
	if item["expiresAt"] != before["expiresAt"] || item["subscriptionExpiresAt"] == item["expiresAt"] {
		t.Fatal("subscription refresh treated token expiration as subscription expiration")
	}
	f.assertPublicCapabilities(item)
	requestCount := f.requestCount()
	response = credentialObservationObject(t, f.request(http.MethodPost, "/api/inventory/items/"+f.item.ID+"/expiration", map[string]any{
		"revision": item["revision"], "generation": item["generation"], "expiresAt": "2032-05-06T12:34:00Z", "timeZone": "UTC",
	}))
	expiryItem, ok := response["item"].(map[string]any)
	if !ok || expiryItem["id"] != f.item.ID || expiryItem["revision"] != item["revision"].(float64)+1 {
		t.Fatal("expiration receipt lost its credential metadata revision")
	}
	credentialObservationCompareCapabilities(t, before, expiryItem)
	if expiryItem["expiresAt"] != before["expiresAt"] || f.requestCount() != requestCount {
		t.Fatal("manual expiration changed token lifetime or contacted upstream")
	}
	f.assertPublicCapabilities(expiryItem)
	f.assertNoAccountWorkflow()
}
