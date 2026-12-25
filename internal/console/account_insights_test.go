package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

type accountInsightAPIFixture struct {
	server   *Server
	provider accountinsight.Provider
	calls    atomic.Int32
}

func newAccountInsightAPIFixture(t *testing.T, query func(context.Context) protocol.InsightResult) *accountInsightAPIFixture {
	t.Helper()
	srv, manager := newMonitorTestServer(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	if srv.insights != nil {
		if err := srv.insights.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	f := &accountInsightAPIFixture{server: srv}
	f.provider = accountinsight.Provider{
		ListRetainedIDs: func() ([]string, error) { return nil, nil },
		ListAccounts: func() ([]accountinsight.Account, error) {
			return []accountinsight.Account{
				{ID: "synthetic-first", AccountVersion: "synthetic-first-row", AuthorizationMethod: "chatgpt", Revision: "synthetic-first-v1", CanQuery: true},
				{ID: "synthetic-second", AccountVersion: "synthetic-second-row", AuthorizationMethod: "chatgpt", Revision: "synthetic-second-v1", CanQuery: true},
				{ID: "synthetic-busy", AccountVersion: "synthetic-busy-row", AuthorizationMethod: "chatgpt", Revision: "synthetic-busy-v1", Reason: "账号操作进行中，查询暂缓"},
			}, nil
		},
		Acquire: func(ctx context.Context, id string) (*accountinsight.Lease, error) {
			f.calls.Add(1)
			return &accountinsight.Lease{
				Context: ctx, Identity: "synthetic-" + id, Validate: ctx.Err, Release: func() {},
				AccountVersion: id + "-row", AuthorizationRevision: id + "-v1",
				Query: func(ctx context.Context, _ protocol.InsightsOptions) protocol.InsightResult {
					if query != nil {
						return query(ctx)
					}
					return protocol.InsightResult{Usage: &protocol.InsightUsage{Source: "synthetic", ObservedAt: time.Now().UTC()}, Errors: []protocol.InsightError{}}
				}}, nil
		},
	}
	service, err := accountinsight.New(srv.cfg.OutputRoot, f.provider)
	if err != nil {
		t.Fatal(err)
	}
	srv.insights = service
	srv.StartAccountInsights(t.Context())
	return f
}

// The synthetic providers above and in qualityAPIFixture publish these
// account rows and grant revisions independently of the production directory.
func selectedObservationRequest(ids ...string) map[string]any {
	versions, revisions := map[string]string{}, map[string]string{}
	for _, id := range ids {
		versions[id], revisions[id] = id+"-row", "r1"
		if strings.HasPrefix(id, "synthetic-") {
			revisions[id] = id + "-v1"
		}
	}
	return map[string]any{"ids": ids, "accountVersions": versions, "authorizationRevisions": revisions}
}

func accountInsightJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func accountInsightAPIRequest(srv *Server, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1"
	r.Header.Set("X-Console-Token", "test")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	return w
}
func accountInsightAPISettings(t *testing.T, srv *Server, enabled bool) accountinsight.Settings {
	t.Helper()
	settings := srv.insights.Settings()
	settings.Enabled, settings.Automatic = enabled, false
	w := accountInsightAPIRequest(srv, http.MethodPut, "/api/account-insights/settings", accountInsightJSON(t, settings))
	if w.Code != http.StatusOK {
		t.Fatal("settings update failed", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}
func waitAccountInsightAPI(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("account query did not reach expected state")
}

func TestAccountInsightsAPIReadsAreLocalAndDisabledByDefault(t *testing.T) {
	f := newAccountInsightAPIFixture(t, nil)
	paths := []string{"/api/account-insights/settings", "/api/account-insights/status", "/api/account-insights?ids=synthetic-first,synthetic-second", "/api/account-insights/synthetic-first"}
	for _, enabled := range []bool{false, true} {
		if enabled {
			accountInsightAPISettings(t, f.server, true)
		}
		for _, path := range paths {
			w := accountInsightAPIRequest(f.server, http.MethodGet, path, "")
			if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || !json.Valid(w.Body.Bytes()) {
				t.Fatal("local read failed", path, w.Code)
			}
			if strings.Contains(w.Body.String(), "access_token") || strings.Contains(w.Body.String(), "refresh_token") {
				t.Fatal("query metadata exposes authentication fields")
			}
		}
		settings := f.server.insights.Settings()
		if settings.Enabled != enabled {
			t.Fatal("read unexpectedly changed enabled state")
		}
		if f.calls.Load() != 0 || f.server.insights.Status().Active != 0 || f.server.insights.Status().Queued != 0 {
			t.Fatal("GET or manual-mode settings update queried upstream")
		}
	}
}

func TestAccountInsightsAPISettingsValidatePersistAndConflict(t *testing.T) {
	f := newAccountInsightAPIFixture(t, nil)
	before := f.server.insights.Settings()
	settings := before
	settings.Enabled, settings.Automatic = true, false
	settings.IntervalMinutes = 7
	settings.IncludeResetCredits = true
	settings.ExcludedAccountIDs = []string{"synthetic-second", "synthetic-first", "synthetic-second"}
	w := accountInsightAPIRequest(f.server, http.MethodPut, "/api/account-insights/settings", accountInsightJSON(t, settings))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var saved accountinsight.Settings
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Revision != before.Revision+1 || saved.IntervalMinutes != 7 || !saved.IncludeResetCredits || !reflect.DeepEqual(saved.ExcludedAccountIDs, []string{"synthetic-first", "synthetic-second"}) {
		t.Fatal("saved settings lost validated values")
	}
	w = accountInsightAPIRequest(f.server, http.MethodPut, "/api/account-insights/settings", accountInsightJSON(t, settings))
	if w.Code != http.StatusConflict {
		t.Fatal("stale settings update overwrote a newer revision", w.Code)
	}
	var conflict struct {
		Settings accountinsight.Settings `json:"settings"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &conflict); err != nil || conflict.Settings.Revision != saved.Revision {
		t.Fatal("conflict did not return current revision", err)
	}
	for _, mutate := range []func(*accountinsight.Settings){
		func(c *accountinsight.Settings) { c.IntervalMinutes = 0 },
		func(c *accountinsight.Settings) { c.IntervalMinutes = 1441 },
		func(c *accountinsight.Settings) { c.SchemaVersion = 2 },
		func(c *accountinsight.Settings) { c.ExcludedAccountIDs = []string{" "} },
	} {
		invalid := saved
		mutate(&invalid)
		w = accountInsightAPIRequest(f.server, http.MethodPut, "/api/account-insights/settings", accountInsightJSON(t, invalid))
		if w.Code != http.StatusBadRequest || !reflect.DeepEqual(f.server.insights.Settings(), saved) {
			t.Fatal("invalid configuration altered saved settings", w.Code)
		}
	}
	for _, body := range []string{`{"schemaVersion":1,"intervalMinutes":1.5}`, `{invalid`, accountInsightJSON(t, saved) + ` {}`} {
		if w = accountInsightAPIRequest(f.server, http.MethodPut, "/api/account-insights/settings", body); w.Code != http.StatusBadRequest {
			t.Fatal("malformed settings JSON accepted", w.Code)
		}
	}
	reloaded, err := accountinsight.New(f.server.cfg.OutputRoot, f.provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reloaded.Close(context.Background()) })
	if !reflect.DeepEqual(reloaded.Settings(), saved) || f.calls.Load() != 0 {
		t.Fatal("settings did not survive reload without upstream work")
	}
}

func TestAccountInsightsAPIReceiptIsAdmissionAndCancellationStopsQuery(t *testing.T) {
	entered := make(chan struct{})
	f := newAccountInsightAPIFixture(t, func(ctx context.Context) protocol.InsightResult {
		close(entered)
		<-ctx.Done()
		return protocol.InsightResult{}
	})
	accountInsightAPISettings(t, f.server, true)
	w := accountInsightAPIRequest(f.server, http.MethodPost, "/api/account-insights/refresh", accountInsightJSON(t, selectedObservationRequest("synthetic-first", "missing")))
	if w.Code != http.StatusConflict || f.calls.Load() != 0 {
		t.Fatal("a missing selection did not stop the complete batch", w.Code)
	}
	w = accountInsightAPIRequest(f.server, http.MethodPost, "/api/account-insights/refresh", accountInsightJSON(t, selectedObservationRequest("synthetic-first", "synthetic-first", "synthetic-busy")))
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Code, w.Body.String())
	}
	var receipt accountinsight.Receipt
	if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.QueryID == "" || !reflect.DeepEqual(receipt.Accepted, []string{"synthetic-first"}) || len(receipt.Skipped) != 1 || receipt.Skipped[0].ID != "synthetic-busy" || len(receipt.Merged) != 0 {
		t.Fatal("batch receipt lost admission categories")
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("accepted query never started")
	}
	w = accountInsightAPIRequest(f.server, http.MethodGet, "/api/account-insights/synthetic-first", "")
	var snapshot accountinsight.Snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.LastAttempt.QueryID != receipt.QueryID || snapshot.LastAttempt.Status != "running" || snapshot.LastSuccessAt != nil || snapshot.Usage != nil || snapshot.Persisted {
		t.Fatal("queued request was shown as a completed observation")
	}
	w = accountInsightAPIRequest(f.server, http.MethodPost, "/api/account-insights/refresh", accountInsightJSON(t, selectedObservationRequest("synthetic-first")))
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	if len(receipt.Accepted) != 0 || !reflect.DeepEqual(receipt.Merged, []string{"synthetic-first"}) || f.calls.Load() != 1 {
		t.Fatal("duplicate request was not merged")
	}
	w = accountInsightAPIRequest(f.server, http.MethodPost, "/api/account-insights/queries/synthetic-first/cancel", accountInsightJSON(t, map[string]string{"queryId": snapshot.LastAttempt.QueryID, "authorizationRevision": snapshot.FlightAuthorizationRevision}))
	var cancelled map[string]bool
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &cancelled) != nil || !cancelled["cancelled"] {
		t.Fatal("cancel did not acknowledge active query", w.Code)
	}
	waitAccountInsightAPI(t, func() bool {
		row, _ := f.server.insights.Snapshot("synthetic-first")
		return row.LastAttempt.Status == "cancelled" && f.server.insights.Status().Active == 0
	})
	snapshot, _ = f.server.insights.Snapshot("synthetic-first")
	if snapshot.LastSuccessAt != nil || snapshot.Usage != nil || f.calls.Load() != 1 {
		t.Fatal("cancelled query published an observation or restarted")
	}
	w = accountInsightAPIRequest(f.server, http.MethodPost, "/api/account-insights/queries/missing/cancel", `{"queryId":"observed"}`)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &cancelled) != nil || cancelled["cancelled"] {
		t.Fatal("missing query cancellation was reported successful")
	}
}

func TestAccountInsightsAPIBatchLimitsAndMissingRoutes(t *testing.T) {
	f := newAccountInsightAPIFixture(t, nil)
	accountInsightAPISettings(t, f.server, true)
	for _, body := range []string{`{"ids":[]}`, `{"ids":null}`, `{}`, `{"ids":"wrong"}`, `{broken`, `{"ids":["synthetic-first"]} {}`} {
		w := accountInsightAPIRequest(f.server, http.MethodPost, "/api/account-insights/refresh", body)
		if w.Code != http.StatusBadRequest {
			t.Fatal("invalid batch admitted", body, w.Code)
		}
	}
	tooMany := make([]string, 1001)
	for i := range tooMany {
		tooMany[i] = "synthetic-first"
	}
	if w := accountInsightAPIRequest(f.server, http.MethodPost, "/api/account-insights/refresh", accountInsightJSON(t, selectedObservationRequest(tooMany...))); w.Code != http.StatusBadRequest {
		t.Fatal("oversize batch admitted", w.Code)
	}
	if w := accountInsightAPIRequest(f.server, http.MethodGet, "/api/account-insights?ids="+strings.Join(tooMany[:101], ","), ""); w.Code != http.StatusBadRequest {
		t.Fatal("oversize cache read admitted", w.Code)
	}
	w := accountInsightAPIRequest(f.server, http.MethodGet, "/api/account-insights?ids=synthetic-first,missing,synthetic-first", "")
	var batch struct {
		Snapshots map[string]accountinsight.Snapshot `json:"snapshots"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &batch) != nil || len(batch.Snapshots) != 1 || batch.Snapshots["synthetic-first"].ID != "synthetic-first" {
		t.Fatal("cache batch returned missing or duplicate accounts")
	}
	for _, request := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/api/account-insights/missing", http.StatusNotFound},
		{http.MethodPost, "/api/account-insights/queries//cancel", http.StatusBadRequest},
		{http.MethodPost, "/api/account-insights/queries/first/second/cancel", http.StatusBadRequest},
		{http.MethodDelete, "/api/account-insights/settings", http.StatusNotFound},
		{http.MethodPost, "/api/account-insights/synthetic-first", http.StatusNotFound},
	} {
		if w := accountInsightAPIRequest(f.server, request.method, request.path, `{}`); w.Code != request.status {
			t.Fatal("unexpected route result", request.path, w.Code)
		}
	}
	if f.calls.Load() != 0 {
		t.Fatal("invalid request reached upstream")
	}
}

func TestAccountInsightsAPIRequiresTokenAndSameOrigin(t *testing.T) {
	f := newAccountInsightAPIFixture(t, nil)
	settings := f.server.insights.Settings()
	settings.Enabled, settings.Automatic = true, false
	requests := []struct{ method, path, body string }{
		{http.MethodGet, "/api/account-insights/settings", ""},
		{http.MethodPut, "/api/account-insights/settings", accountInsightJSON(t, settings)},
		{http.MethodPost, "/api/account-insights/refresh", accountInsightJSON(t, selectedObservationRequest("synthetic-first"))},
	}
	for _, attack := range []string{"missing-token", "wrong-token", "cross-origin", "cross-site", "foreign-host"} {
		for _, request := range requests {
			r := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
			r.Host = "127.0.0.1"
			r.Header.Set("X-Console-Token", "test")
			switch attack {
			case "missing-token":
				r.Header.Del("X-Console-Token")
			case "wrong-token":
				r.Header.Set("X-Console-Token", "synthetic-wrong")
			case "cross-origin":
				r.Header.Set("Origin", "https://foreign.example.test")
			case "cross-site":
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			case "foreign-host":
				r.Host = "foreign.example.test"
			}
			w := httptest.NewRecorder()
			f.server.Handler().ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatal("query route bypassed console boundary", attack, request.method, w.Code)
			}
		}
	}
	if f.calls.Load() != 0 || f.server.insights.Settings().Enabled {
		t.Fatal("unauthorized request mutated settings or queried upstream")
	}
}

func TestAccountInsightsAPIUnavailableReturnsServiceUnavailable(t *testing.T) {
	f := newAccountInsightAPIFixture(t, nil)
	if err := f.server.insights.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.server.insights = nil
	if w := accountInsightAPIRequest(f.server, http.MethodGet, "/api/account-insights/settings", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatal("unavailable storage was treated as success", w.Code)
	}
}

func TestAccountInsightsBootstrapFeatureTracksAvailability(t *testing.T) {
	f := newAccountInsightAPIFixture(t, nil)
	for _, available := range []bool{true, false} {
		if !available {
			if err := f.server.insights.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.server.insights = nil
		}
		w := accountInsightAPIRequest(f.server, http.MethodGet, "/api/bootstrap", "")
		var payload struct {
			Features map[string]any `json:"features"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &payload) != nil || payload.Features["accountInsights"] != available || payload.Features["sub2apiMonitor"] != true || payload.Features["totpReset"] != true {
			t.Fatal("bootstrap feature changed established capabilities or query availability")
		}
	}
}

// Delete now means recoverable trash. Cache removal belongs only to an
// explicitly confirmed purge, whose failed local cleanup must stay retryable.
func TestAccountInsightsSoftDeleteRetainsCacheAndExplicitPurgeRetriesCleanup(t *testing.T) {
	for _, failCleanup := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "cleanup-failed"}[failCleanup], func(t *testing.T) {
			srv, manager := newMonitorTestServer(t)
			t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
			job, err := manager.Submit(jobs.Spec{ID: "synthetic-delete", Email: "delete@example.test", ImportOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(job.ID))
			file := filepath.Join(srv.cfg.OutputRoot, "account-insights", hex.EncodeToString(sum[:])+".json")
			if err := protocol.WritePrivateJSON(file, map[string]any{"schemaVersion": 1, "snapshot": map[string]any{"id": job.ID}}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			retainedFile := file
			if failCleanup {
				dir := filepath.Dir(file)
				if err := os.Rename(dir, dir+"-retained"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dir, []byte("synthetic unavailable cache directory"), 0600); err != nil {
					t.Fatal(err)
				}
				retainedFile = filepath.Join(dir+"-retained", filepath.Base(file))
			}
			w := accountInsightAPIRequest(srv, http.MethodPost, "/api/account-trash/move", confirmedTrashMoveJSON(t, manager, job.ID))
			var payload struct {
				Moved   int    `json:"moved"`
				Outcome string `json:"outcome"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &payload) != nil || payload.Moved != 1 || payload.Outcome != "completed" {
				t.Fatal("soft delete incorrectly required cache removal", w.Code, w.Body.String())
			}
			if _, exists := manager.Get(job.ID); exists {
				t.Fatal("soft-deleted account remained active")
			}
			entries := manager.ListTrash()
			if len(entries) != 1 || entries[0].State != jobs.TrashStateTrashed {
				t.Fatal("soft delete lost the recoverable account")
			}
			if after, err := os.ReadFile(retainedFile); err != nil || string(after) != string(before) {
				t.Fatal("soft delete changed private cache history", err)
			}
			entryID := entries[0].ID
			purge := func() *httptest.ResponseRecorder {
				return accountInsightAPIRequest(srv, http.MethodPost, "/api/account-trash/purge", accountInsightJSON(t, map[string]any{"ids": []string{entryID}, "confirmPermanent": true}))
			}
			w = purge()
			if failCleanup {
				if w.Code < 400 {
					t.Fatal("failed explicit purge was reported complete", w.Code)
				}
				entry, exists := manager.GetTrash(entryID)
				if !exists || entry.State != jobs.TrashStatePurging || entry.LastError == "" {
					t.Fatal("failed cleanup lost its retryable purge marker")
				}
				if after, err := os.ReadFile(retainedFile); err != nil || string(after) != string(before) {
					t.Fatal("failed cache cleanup lost retained history", err)
				}
				restore := accountInsightAPIRequest(srv, http.MethodPost, "/api/account-trash/restore", accountInsightJSON(t, map[string]any{"ids": []string{entryID}}))
				if restore.Code < 400 {
					t.Fatal("partially purged account was restored")
				}
				dir := filepath.Dir(file)
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(dir+"-retained", dir); err != nil {
					t.Fatal(err)
				}
				w = purge()
			}
			if w.Code != http.StatusOK || len(manager.ListTrash()) != 0 {
				t.Fatal("explicit purge did not finish after cleanup was available", w.Code, w.Body.String())
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatal("explicit purge retained account cache", err)
			}
		})
	}
}
