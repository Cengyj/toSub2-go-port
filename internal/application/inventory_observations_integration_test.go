package application

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/transport"
)

const inventoryObservationUsageURL = "https://chatgpt.com/backend-api/wham/usage"
const inventoryObservationAccountsURL = "https://chatgpt.com/backend-api/accounts/check/v4-2023-04-27"
const inventoryObservationProbeURL = "https://chatgpt.com/backend-api/codex/responses"

type inventoryObservationSource struct {
	name, format, email, user, workspace, access, refresh string
	expires                                               time.Time
}

func inventoryObservationSourceFixture(name, format, workspace string) inventoryObservationSource {
	return inventoryObservationSource{name: name, format: format, email: "shared-observation@example.invalid", user: "observation-owner", workspace: workspace,
		access: "synthetic-observation-access-" + name, refresh: "synthetic-observation-refresh-" + name, expires: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (source inventoryObservationSource) file(t *testing.T) inventory.File {
	t.Helper()
	grant := map[string]any{"client_id": protocol.DefaultCodexClientID, "email": source.email, "chatgpt_user_id": source.user,
		"chatgpt_account_id": source.workspace, "access_token": source.access, "refresh_token": source.refresh}
	var document map[string]any
	if source.format == "cpa" {
		document = map[string]any{"type": "codex", "client_id": protocol.DefaultCodexClientID, "email": source.email, "chatgpt_user_id": source.user,
			"account_id": source.workspace, "access_token": source.access, "refresh_token": source.refresh}
		if !source.expires.IsZero() {
			document["expired"] = source.expires.Format(time.RFC3339)
		}
	} else {
		if !source.expires.IsZero() {
			grant["expires_at"] = source.expires.Format(time.RFC3339)
		}
		document = map[string]any{"platform": "openai", "type": "oauth", "credentials": grant}
	}
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	return inventory.File{Name: source.name + ".json", Data: raw}
}

type inventoryObservationRequest struct {
	method, url, authorization, workspace string
}

type inventoryObservationIntegrationFixture struct {
	root       string
	manager    *jobs.Manager
	protector  *credentials.MemoryStateProtector
	repository atomic.Pointer[inventory.Repository]
	insight    *AccountInsightController
	quality    *AccountQualityController
	service    *accountinsight.Service
	mu         sync.Mutex
	requests   []inventoryObservationRequest
	upstream   qualityDoer
	opened     atomic.Int32
	closed     atomic.Int32
	forbidden  atomic.Int32
	loginRuns  atomic.Int32
}

func newInventoryObservationIntegrationFixture(t *testing.T) *inventoryObservationIntegrationFixture {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	f := &inventoryObservationIntegrationFixture{root: st.Root, protector: protector}
	f.repository.Store(inventory.New(f.root, protector))
	f.manager = jobs.NewManager(t.Context(), 1, st, nil)
	f.manager.SetCredentialStore(credentials.NewMemoryStore())
	f.manager.SetRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		f.loginRuns.Add(1)
		return errors.New("observation must not execute an account workflow")
	})
	f.resetControllers(t)
	t.Cleanup(func() {
		f.closeServices(t)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := f.manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return f
}

func (f *inventoryObservationIntegrationFixture) resetControllers(t *testing.T) {
	t.Helper()
	cfg := config.Config{OutputRoot: f.root}
	f.insight = NewAccountInsightController(cfg, f.manager)
	f.insight.SetInventoryProvider(f.repository.Load)
	var err error
	f.quality, err = NewAccountQualityController(cfg, f.manager)
	if err != nil {
		t.Fatal(err)
	}
	f.quality.SetInventoryProvider(f.repository.Load)
	f.insight.SetReadOnlyTransportFactory(f.transport)
	f.quality.SetReadOnlyTransportFactory(f.transport)
}

func (f *inventoryObservationIntegrationFixture) transport(string) (protocol.Doer, func(), error) {
	f.opened.Add(1)
	return qualityDoer(func(ctx context.Context, request transport.Request) (*transport.Response, error) {
		f.mu.Lock()
		f.requests = append(f.requests, inventoryObservationRequest{request.Method, request.URL, request.Headers.Get("Authorization"), request.Headers.Get("Chatgpt-Account-Id")})
		upstream := f.upstream
		f.mu.Unlock()
		allowed := request.Method == http.MethodGet && (request.URL == inventoryObservationUsageURL || request.URL == inventoryObservationAccountsURL) ||
			request.Method == http.MethodPost && request.URL == inventoryObservationProbeURL
		if !allowed || request.Headers.Get("Cookie") != "" || request.Headers.Get("Openai-Sentinel-Token") != "" || !request.SingleAttempt || request.RetryBeforeSend || request.RetryReadOnly {
			f.forbidden.Add(1)
			return nil, errors.New("unexpected observation request")
		}
		if upstream != nil {
			return upstream(ctx, request)
		}
		return inventoryObservationResponse(request), nil
	}), func() { f.closed.Add(1) }, nil
}

func inventoryObservationResponse(request transport.Request) *transport.Response {
	workspace := request.Headers.Get("Chatgpt-Account-Id")
	var body any
	switch request.URL {
	case inventoryObservationUsageURL:
		body = map[string]any{"account_id": workspace, "rate_limit": map[string]any{"allowed": true, "limit_reached": false,
			"primary_window": map[string]any{"used_percent": 25, "limit_window_seconds": 18000, "reset_after_seconds": 120}}}
	case inventoryObservationAccountsURL:
		body = map[string]any{"accounts": map[string]any{workspace: map[string]any{"account": map[string]any{"account_id": workspace, "plan_type": "plus"},
			"entitlement": map[string]any{"expires_at": "2099-01-01T00:00:00Z"}}}}
	case inventoryObservationProbeURL:
		return qualitySyntheticResponse(request, true)
	default:
		return &transport.Response{StatusCode: http.StatusNotFound}
	}
	raw, _ := json.Marshal(body)
	return &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: raw}
}

func (f *inventoryObservationIntegrationFixture) setUpstream(upstream qualityDoer) {
	f.mu.Lock()
	f.upstream = upstream
	f.mu.Unlock()
}

func (f *inventoryObservationIntegrationFixture) requestSnapshot() []inventoryObservationRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]inventoryObservationRequest(nil), f.requests...)
}

func (f *inventoryObservationIntegrationFixture) importSource(t *testing.T, source inventoryObservationSource, batch string) inventory.Item {
	t.Helper()
	repo := f.repository.Load()
	receipt, err := repo.Import(t.Context(), batch, []inventory.File{source.file(t)})
	if err != nil || len(receipt.Results) != 1 || receipt.Results[0].Status != "saved" {
		t.Fatalf("synthetic inventory import did not commit: %v", err)
	}
	item, err := repo.Get(t.Context(), receipt.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func (f *inventoryObservationIntegrationFixture) accountCanary(t *testing.T, rawID, email string) {
	t.Helper()
	job, err := f.manager.Submit(jobs.Spec{ID: rawID, Email: email, ImportOnly: true, Input: map[string]any{"password": "synthetic-login-canary", "authorizationMethod": "chatgpt"}})
	if err != nil {
		t.Fatal(err)
	}
	document := map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": email, "chatgpt_account_id": "account-canary-workspace", "access_token": "synthetic-account-canary-access", "refresh_token": "synthetic-account-canary-refresh"}}}}
	if err := protocol.WritePrivateJSON(filepath.Join(f.root, job.ID, "sub2api-import-oauth.json"), document); err != nil {
		t.Fatal(err)
	}
	f.manager.UpdateResult(job.ID, true, "")
}

type inventoryObservationUnchanged struct {
	items     map[string]inventory.Item
	materials map[string][]byte
	jobs      []*jobs.Job
	metadata  []byte
}

func (f *inventoryObservationIntegrationFixture) unchangedSnapshot(t *testing.T, items ...inventory.Item) inventoryObservationUnchanged {
	t.Helper()
	out := inventoryObservationUnchanged{items: map[string]inventory.Item{}, materials: map[string][]byte{}, jobs: f.manager.List()}
	for _, original := range items {
		item, err := f.repository.Load().Get(t.Context(), original.ID)
		if err != nil {
			t.Fatal(err)
		}
		material, err := f.repository.Load().Material(t.Context(), item.ID, item.Generation)
		if err != nil {
			t.Fatal(err)
		}
		out.items[item.ID] = item
		out.materials[item.ID], err = json.Marshal(material)
		if err != nil {
			t.Fatal(err)
		}
	}
	var err error
	out.metadata, err = os.ReadFile(filepath.Join(f.root, "job-meta.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return out
}

func (f *inventoryObservationIntegrationFixture) assertUnchanged(t *testing.T, before inventoryObservationUnchanged, items ...inventory.Item) {
	t.Helper()
	after := f.unchangedSnapshot(t, items...)
	if !reflect.DeepEqual(before, after) || f.loginRuns.Load() != 0 || f.forbidden.Load() != 0 {
		t.Fatal("observation changed inventory material/state/target or account history, or attempted login/refresh/another route")
	}
	if f.opened.Load() != f.closed.Load() {
		t.Fatal("observation leaked a transport or authorization lease")
	}
}

func (f *inventoryObservationIntegrationFixture) query(t *testing.T, subject string) protocol.InsightResult {
	t.Helper()
	lease, err := f.insight.Provider(nil).Acquire(t.Context(), subject)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	return lease.Query(lease.Context, protocol.InsightsOptions{SkipComponents: []string{"subscription", "bps", "resetCredits"}})
}

func (f *inventoryObservationIntegrationFixture) probe(t *testing.T, subject string) (modelprobe.Result, error) {
	t.Helper()
	lease, err := f.quality.acquire(t.Context(), subject)
	if err != nil {
		return modelprobe.Result{}, err
	}
	defer lease.Release()
	return lease.Probe(lease.Context, modelprobe.Options{Model: "synthetic-model"})
}

func (f *inventoryObservationIntegrationFixture) openServices(t *testing.T, start bool) {
	t.Helper()
	var err error
	f.service, err = accountinsight.New(f.root, f.insight.Provider(nil))
	if err != nil {
		t.Fatal(err)
	}
	if !start {
		return
	}
	f.service.Start(t.Context())
	f.quality.Service.Start(t.Context())
	settings := f.service.Settings()
	settings.Enabled, settings.Automatic, settings.IncludeResetCredits = true, false, false
	if _, err := f.service.Update(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	enableQualityFixture(t, f.quality, func(settings *accountquality.Settings) { settings.BeforeUpload = false })
}

func (f *inventoryObservationIntegrationFixture) closeServices(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if f.service != nil {
		if err := f.service.Close(ctx); err != nil {
			t.Error(err)
		}
		f.service = nil
	}
	if f.quality != nil {
		if err := f.quality.CloseManualProbes(ctx); err != nil {
			t.Error(err)
		}
		if err := f.quality.Service.Close(ctx); err != nil {
			t.Error(err)
		}
	}
}

func waitInventoryObservation(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("inventory observation did not finish")
		}
	}
}

func TestInventoryObservationsUseOwnGrantAcrossFormatsAndPausedQueue(t *testing.T) {
	for _, format := range []string{"sub2api", "cpa"} {
		for _, paused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/paused=%t", format, paused), func(t *testing.T) {
				f := newInventoryObservationIntegrationFixture(t)
				source := inventoryObservationSourceFixture("first", format, "inventory-workspace-one")
				otherSource := inventoryObservationSourceFixture("second", format, "inventory-workspace-two")
				first := f.importSource(t, source, "first-import")
				second := f.importSource(t, otherSource, "second-import")
				if first.ID == second.ID || len(f.manager.List()) != 0 {
					t.Fatal("pure credentials merged workspaces or created login jobs")
				}
				f.accountCanary(t, first.ID, first.Email)
				if paused {
					changed, err := f.repository.Load().Activate(t.Context(), []inventory.Selection{{ID: first.ID, Revision: first.Revision}}, false)
					if err != nil || len(changed) != 1 || changed[0].State != "paused" {
						t.Fatal("could not pause synthetic automatic stock", err)
					}
				}
				before := f.unchangedSnapshot(t, first, second)
				accounts, err := f.insight.Provider(nil).ListAccounts()
				if err != nil {
					t.Fatal(err)
				}
				eligible := map[string]bool{}
				for _, account := range accounts {
					eligible[account.ID] = account.CanQuery
				}
				if !eligible["credential:"+first.ID] || !eligible["credential:"+second.ID] || !eligible[first.ID] || len(accounts) != 3 {
					t.Fatal("typed inventory subjects were excluded, conflated or replaced by the raw account")
				}
				qualityAccounts, err := f.quality.listAccounts()
				if err != nil {
					t.Fatal(err)
				}
				keys := map[string]string{}
				for _, account := range qualityAccounts {
					keys[account.ID] = account.Key
				}
				if keys["credential:"+first.ID] == keys["credential:"+second.ID] || keys["credential:"+first.ID] == keys[first.ID] {
					t.Fatal("same-email inventory probes shared another subject's result or cooldown key")
				}
				for _, selected := range []struct {
					item   inventory.Item
					source inventoryObservationSource
				}{{first, source}, {second, otherSource}} {
					result := f.query(t, "credential:"+selected.item.ID)
					if len(result.Errors) != 0 || result.Usage == nil || len(result.Usage.Windows) != 1 || result.Usage.Windows[0].UsedPercent == nil || *result.Usage.Windows[0].UsedPercent != 25 {
						t.Fatal("pure credential did not return its usage observation")
					}
					probe, err := f.probe(t, "credential:"+selected.item.ID)
					if err != nil || probe.Verdict != "normal" {
						t.Fatal("pure credential did not support a direct inference probe", err)
					}
					requests := f.requestSnapshot()
					for _, request := range requests[len(requests)-2:] {
						if request.authorization != "Bearer "+selected.source.access || request.workspace != selected.source.workspace {
							t.Fatal("typed query borrowed an account grant or another workspace")
						}
					}
				}
				if len(f.requestSnapshot()) != 4 {
					t.Fatal("explicit usage/probe produced an extra upstream request")
				}
				f.assertUnchanged(t, before, first, second)
			})
		}
	}
}

func TestInventoryObservationsUnavailableAuthorizationNeverFallsBackToAccount(t *testing.T) {
	for _, condition := range []string{"missing-access", "expired"} {
		t.Run(condition, func(t *testing.T) {
			f := newInventoryObservationIntegrationFixture(t)
			source := inventoryObservationSourceFixture("unavailable", "sub2api", "unavailable-workspace")
			if condition == "missing-access" {
				source.access = ""
			} else {
				source.expires = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			}
			id := inventory.IdentityID(protocol.DefaultCodexClientID, source.user, source.workspace, source.email)
			f.accountCanary(t, id, source.email)
			var items []inventory.Item
			if condition == "missing-access" {
				receipt, err := f.repository.Load().Import(t.Context(), "missing-access-import", []inventory.File{source.file(t)})
				if err != nil || len(receipt.Results) != 1 || receipt.Results[0].Status != "rejected" {
					t.Fatal("missing-access material was admitted as usable inventory", err)
				}
			} else {
				items = append(items, f.importSource(t, source, "expired-import"))
			}
			before := f.unchangedSnapshot(t, items...)
			if lease, err := f.insight.Provider(nil).Acquire(t.Context(), "credential:"+id); err == nil || lease != nil {
				if lease != nil {
					lease.Release()
				}
				t.Fatal("unavailable pure credential borrowed the matching raw account query")
			}
			if lease, err := f.quality.acquire(t.Context(), "credential:"+id); err == nil || lease != nil {
				if lease != nil {
					lease.Release()
				}
				t.Fatal("unavailable pure credential borrowed the matching raw account probe")
			}
			if f.opened.Load() != 0 || len(f.requestSnapshot()) != 0 {
				t.Fatal("missing or expired access opened transport despite a retained refresh token")
			}
			f.assertUnchanged(t, before, items...)
		})
	}
}

func TestInventoryObservationsUnauthorizedRetainsHTTPStatusWithoutLoginOrRefresh(t *testing.T) {
	for _, operation := range []string{"usage", "probe"} {
		t.Run(operation, func(t *testing.T) {
			f := newInventoryObservationIntegrationFixture(t)
			source := inventoryObservationSourceFixture("unauthorized", "cpa", "unauthorized-workspace")
			item := f.importSource(t, source, "unauthorized-import")
			f.accountCanary(t, item.ID, item.Email)
			before := f.unchangedSnapshot(t, item)
			f.setUpstream(func(context.Context, transport.Request) (*transport.Response, error) {
				return &transport.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"error":"synthetic-private-upstream-token"}`)}, nil
			})
			var public []byte
			if operation == "usage" {
				result := f.query(t, "credential:"+item.ID)
				if result.Usage != nil || len(result.Errors) != 1 || result.Errors[0].HTTPStatus != http.StatusUnauthorized {
					t.Fatal("usage 401 became a successful/zero quota or lost its HTTP status")
				}
				public, _ = json.Marshal(result)
			} else {
				result, err := f.probe(t, "credential:"+item.ID)
				var failure *modelprobe.Error
				if !errors.As(err, &failure) || failure.Code != "unauthorized" || failure.HTTPStatus != http.StatusUnauthorized || result.Verdict != "" {
					t.Fatal("probe 401 was scored or lost its actual rejection")
				}
				public = []byte(err.Error())
			}
			if len(f.requestSnapshot()) != 1 || bytes.Contains(public, []byte("synthetic-private")) || bytes.Contains(public, []byte(source.access)) {
				t.Fatal("401 was retried, refreshed, logged in, or exposed upstream secrets")
			}
			f.assertUnchanged(t, before, item)
		})
	}
}

func TestInventoryObservationGrantRevisionIgnoresQueueMetadataAndFencesReleasedLease(t *testing.T) {
	f := newInventoryObservationIntegrationFixture(t)
	source := inventoryObservationSourceFixture("revision", "sub2api", "revision-workspace")
	item := f.importSource(t, source, "revision-import")
	before := f.unchangedSnapshot(t, item)
	grant, _, release, err := f.insight.AcquireSavedQuery(t.Context(), "credential:"+item.ID)
	if err != nil {
		t.Fatal(err)
	}
	identity, authorizationRevision := grant.IdentityKey, grant.AuthorizationRevision
	if authorizationRevision == "" || authorizationRevision != inventory.QueryRevision(item) {
		t.Fatal("controller did not bind the inventory authorization revision")
	}
	changes, err := f.repository.Load().Activate(t.Context(), []inventory.Selection{{ID: item.ID, Revision: item.Revision}}, false)
	if err == nil && len(changes) == 1 && changes[0].State == "paused" {
		release()
		t.Fatal("queue mutation entered a held observation lease")
	}
	release()
	if grant.Validate() == nil {
		t.Fatal("released credential lease retained dispatch permission")
	}
	f.assertUnchanged(t, before, item)
	changes, err = f.repository.Load().Activate(t.Context(), []inventory.Selection{{ID: item.ID, Revision: item.Revision}}, false)
	if err != nil || len(changes) != 1 || changes[0].State != "paused" {
		t.Fatal("released query kept stock management locked", err)
	}
	paused, err := f.repository.Load().Get(t.Context(), item.ID)
	if err != nil || paused.Revision <= item.Revision || inventory.QueryRevision(paused) != authorizationRevision {
		t.Fatal("ordinary queue metadata was mistaken for a new grant", err)
	}
	current, _, cleanup, err := f.insight.AcquireSavedQuery(t.Context(), "credential:"+item.ID)
	if err != nil {
		t.Fatal("paused automatic stock blocked its saved authorization", err)
	}
	defer cleanup()
	if current.AuthorizationRevision != authorizationRevision || current.IdentityKey != identity {
		t.Fatal("metadata-only revision invalidated the same credential identity")
	}
}

func inventoryObservationCacheFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, directory := range []string{"account-insights", "account-quality"} {
		paths, err := filepath.Glob(filepath.Join(root, directory, "*.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			out[path] = raw
		}
	}
	return out
}

func TestInventoryObservationHistorySurvivesMetadataRestartAndUnavailableInventory(t *testing.T) {
	f := newInventoryObservationIntegrationFixture(t)
	item := f.importSource(t, inventoryObservationSourceFixture("durable", "cpa", "durable-workspace"), "durable-import")
	subject := "credential:" + item.ID
	f.openServices(t, true)
	revisions := map[string]string{subject: inventory.QueryRevision(item)}
	if receipt, err := f.service.RefreshExpected([]string{subject}, revisions); err != nil || len(receipt.Accepted) != 1 || receipt.Accepted[0] != subject {
		t.Fatal("production insight provider did not admit the typed credential", err)
	}
	waitInventoryObservation(t, func() bool {
		value, ok := f.service.Snapshot(subject)
		return ok && value.Usage != nil && value.Persisted && f.service.Status().Active == 0
	})
	if receipt, err := f.quality.Service.RefreshWithAuthorizations(t.Context(), []string{subject}, false, nil, revisions); err != nil || len(receipt.Accepted) != 1 || receipt.Accepted[0] != subject {
		t.Fatal("production quality provider did not admit the typed credential", err)
	}
	waitInventoryObservation(t, func() bool {
		values, _ := f.quality.Service.Snapshots([]string{subject})
		return values[subject].LastResult != nil && values[subject].Persisted && f.quality.Service.Status().Active == 0
	})
	usage, _ := f.service.Snapshot(subject)
	quality, _ := f.quality.Service.Snapshots([]string{subject})
	if _, err := f.repository.Load().Activate(t.Context(), []inventory.Selection{{ID: item.ID, Revision: item.Revision}}, false); err != nil {
		t.Fatal(err)
	}
	paused, err := f.repository.Load().Get(t.Context(), item.ID)
	if err != nil || paused.State != "paused" || inventory.QueryRevision(item) != inventory.QueryRevision(paused) {
		t.Fatal("metadata change replaced the authorization revision", err)
	}
	afterUsage, _ := f.service.Snapshot(subject)
	afterQuality, _ := f.quality.Service.Snapshots([]string{subject})
	if !reflect.DeepEqual(afterUsage.Usage, usage.Usage) || !reflect.DeepEqual(afterQuality[subject].LastResult, quality[subject].LastResult) {
		t.Fatal("queue metadata discarded a confirmed observation")
	}
	f.closeServices(t)
	files := inventoryObservationCacheFiles(t, f.root)
	requests := len(f.requestSnapshot())
	itemPath := filepath.Join(f.root, "credential-inventory", "v1", "items", item.ID+".json")
	original, err := os.ReadFile(itemPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(itemPath, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	restored := false
	t.Cleanup(func() {
		if !restored {
			_ = os.WriteFile(itemPath, original, 0600)
		}
	})
	f.repository.Store(inventory.New(f.root, f.protector))
	f.resetControllers(t)
	f.openServices(t, false)
	if _, err := f.insight.Provider(nil).ListAccounts(); err == nil {
		t.Fatal("broken inventory was reported as a successful empty directory")
	}
	if err := f.service.PruneDeleted(t.Context()); err == nil {
		t.Fatal("incomplete inventory authorized orphan-history pruning")
	}
	f.service.Snapshots([]string{subject})
	f.quality.Service.Snapshots([]string{subject})
	if !reflect.DeepEqual(files, inventoryObservationCacheFiles(t, f.root)) || len(f.requestSnapshot()) != requests {
		t.Fatal("unavailable inventory erased/replaced history or initiated upstream recovery")
	}
	if err := os.WriteFile(itemPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	restored = true
	afterUsage, ok := f.service.Snapshot(subject)
	afterQuality, _ = f.quality.Service.Snapshots([]string{subject})
	if !ok || !reflect.DeepEqual(afterUsage.Usage, usage.Usage) || !reflect.DeepEqual(afterQuality[subject].LastResult, quality[subject].LastResult) {
		t.Fatal("restored credential inventory did not recover its persisted typed observation")
	}
	if len(f.requestSnapshot()) != requests || f.loginRuns.Load() != 0 || f.forbidden.Load() != 0 {
		t.Fatal("local history recovery performed login, refresh or an extra observation")
	}
}

func TestInventoryObservationCancellationAndReplacementRejectOldResults(t *testing.T) {
	for _, operation := range []string{"usage", "probe"} {
		t.Run(operation, func(t *testing.T) {
			f := newInventoryObservationIntegrationFixture(t)
			source := inventoryObservationSourceFixture("old-generation", "sub2api", "replacement-workspace")
			item := f.importSource(t, source, "old-generation-import")
			subject := "credential:" + item.ID
			revisions := map[string]string{subject: inventory.QueryRevision(item)}
			f.openServices(t, true)
			entered, respond := make(chan struct{}), make(chan struct{})
			var enteredOnce, respondOnce sync.Once
			t.Cleanup(func() { respondOnce.Do(func() { close(respond) }) })
			f.setUpstream(func(_ context.Context, request transport.Request) (*transport.Response, error) {
				if operation == "usage" && request.URL == inventoryObservationUsageURL || operation == "probe" && request.URL == inventoryObservationProbeURL {
					enteredOnce.Do(func() { close(entered) })
					<-respond // An already-sent upstream response may outlive cancellation.
				}
				return inventoryObservationResponse(request), nil
			})
			var probeCheckID string
			if operation == "usage" {
				if receipt, err := f.service.RefreshExpected([]string{subject}, revisions); err != nil || len(receipt.Accepted) != 1 {
					t.Fatal("typed usage was not admitted", err)
				}
			} else {
				receipt, err := f.quality.Service.RefreshWithAuthorizations(t.Context(), []string{subject}, false, nil, revisions)
				if err != nil || len(receipt.Accepted) != 1 {
					t.Fatal("typed probe was not admitted", err)
				}
				probeCheckID = receipt.CheckID
			}
			select {
			case <-entered:
			case <-time.After(4 * time.Second):
				t.Fatal("typed observation did not reach the isolated upstream")
			}
			if operation == "usage" {
				if cancelled, err := f.service.CancelExpected(subject, revisions[subject], ""); err != nil || !cancelled {
					t.Fatal("typed usage cancellation was not routed to its own operation")
				}
			} else {
				snapshots, _ := f.quality.Service.Snapshots([]string{subject})
				checkID := snapshots[subject].LastAttempt.CheckID
				if checkID == "" || checkID != probeCheckID {
					t.Fatal("running typed probe did not retain its admitted check ID")
				}
				if receipt, err := f.quality.Service.CancelWithAuthorizations(t.Context(), []string{subject}, revisions, map[string]string{subject: checkID}); err != nil || len(receipt.Cancelled) != 1 || receipt.Cancelled[0] != subject {
					t.Fatal("typed probe cancellation was not routed to its own operation", err)
				}
			}
			_, _ = f.repository.Load().Remove(t.Context(), []inventory.Selection{{ID: item.ID, Revision: item.Revision}})
			unchanged, err := f.repository.Load().Get(t.Context(), item.ID)
			if err != nil || !unchanged.RemovedAt.IsZero() || unchanged.Generation != item.Generation {
				t.Fatal("cancellation released inventory ownership before the upstream finished", err)
			}
			respondOnce.Do(func() { close(respond) })
			waitInventoryObservation(t, func() bool {
				return f.service.Status().Active == 0 && f.quality.Service.Status().Active == 0 && f.opened.Load() == f.closed.Load()
			})
			_, err = f.repository.Load().Remove(t.Context(), []inventory.Selection{{ID: item.ID, Revision: item.Revision}})
			if err != nil {
				t.Fatal(err)
			}
			removed, err := f.repository.Load().Get(t.Context(), item.ID)
			if err != nil || removed.RemovedAt.IsZero() {
				t.Fatal("finished observation kept the credential locked", err)
			}
			replacement := source
			replacement.name, replacement.access, replacement.refresh = "new-generation", "synthetic-replacement-access", "synthetic-replacement-refresh"
			current := f.importSource(t, replacement, "new-generation-import")
			if current.ID != item.ID || current.Generation <= item.Generation || inventory.QueryRevision(current) == inventory.QueryRevision(item) {
				t.Fatal("new grant did not replace only its original typed identity")
			}
			usage, _ := f.service.Snapshot(subject)
			quality, _ := f.quality.Service.Snapshots([]string{subject})
			if usage.Usage != nil || quality[subject].LastResult != nil {
				t.Fatal("cancelled old-generation response became evidence for the replacement grant")
			}
			count := len(f.requestSnapshot())
			if _, err := f.service.RefreshExpected([]string{subject}, revisions); !errors.Is(err, accountinsight.ErrAuthorizationChanged) {
				t.Fatal("old reviewed usage authorization was accepted for a replacement", err)
			}
			if _, err := f.quality.Service.RefreshWithAuthorizations(t.Context(), []string{subject}, false, nil, revisions); !errors.Is(err, accountquality.ErrSuperseded) {
				t.Fatal("old reviewed probe authorization was accepted for a replacement", err)
			}
			if len(f.requestSnapshot()) != count {
				t.Fatal("stale authorization admission dispatched before rejection")
			}
			f.setUpstream(nil)
			before := f.unchangedSnapshot(t, current)
			result := f.query(t, subject)
			if result.Usage == nil || len(f.requestSnapshot()) != count+1 || f.requestSnapshot()[count].authorization != "Bearer "+replacement.access {
				t.Fatal("replacement could not explicitly query using its own saved grant")
			}
			f.assertUnchanged(t, before, current)
		})
	}
}
