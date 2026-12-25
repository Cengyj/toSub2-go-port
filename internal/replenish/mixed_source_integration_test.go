package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

// Only account preparation and upstream HTTP are synthetic. Import, candidate
// selection, adapter preflight, dispatch budgets and durable receipts use the
// real repository and service. The console bridge separately tests real job
// preparation and cross-source grant ownership; this fixture does not invent
// an inventory item for an account or implement its own ownership fence.
type mixedSourceFixture struct {
	x        *fixture
	target   string
	policy   Policy
	accounts *mixedPreparedAccounts
	upstream *mixedSourceUpstream
}

type mixedPreparedAccounts struct {
	mu             sync.Mutex
	candidates     []AccountCandidate
	material       map[string]map[string]any
	preparations   map[string]AccountPreparation
	prepareCalls   map[string]int
	busy           map[string]bool
	failed         map[string]bool
	qualityError   error
	active         map[string]bool
	beforeSend     map[string]int
	completed      []AccountDelivery
	opened, closed int
}

func (a *mixedPreparedAccounts) preparationCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	total := 0
	for _, count := range a.prepareCalls {
		total += count
	}
	return total
}

func (a *mixedPreparedAccounts) hooks(t *testing.T) *AccountSourceHooks {
	t.Helper()
	return &AccountSourceHooks{
		Candidates: func(ctx context.Context, request AccountSourceRequest) ([]AccountCandidate, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			return slices.Clone(a.candidates), nil
		},
		Prepare: func(ctx context.Context, request AccountSourceRequest, candidate AccountCandidate, child string) (AccountPreparation, error) {
			if err := ctx.Err(); err != nil {
				return AccountPreparation{}, err
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			if child == "" || request.OperationID == "" || request.Target == "" || request.Limit < 1 {
				return AccountPreparation{}, errors.New("incomplete account preparation request")
			}
			a.prepareCalls[child]++
			if previous, ok := a.preparations[child]; ok {
				if previous.Candidate != candidate {
					return AccountPreparation{}, errors.New("child identity changed")
				}
				return previous, nil
			}
			value := AccountPreparation{Candidate: candidate, ChildID: child, JobID: candidate.JobID,
				OperationAt: candidate.OperationAt, Status: "completed", Settled: true, ExecutionDone: true, PersistenceConfirmed: true,
				AuthorizationSaved: !a.failed[candidate.SourceID], AuthorizationID: candidate.AuthorizationID}
			if !value.AuthorizationSaved {
				value.Status, value.Code = "failed", "synthetic_login_failed"
			}
			a.preparations[child] = value
			return value, nil
		},
		Acquire: func(ctx context.Context, request AccountSourceRequest, prepared AccountPreparation) (*AccountGrantLease, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			a.mu.Lock()
			id := prepared.Candidate.SourceID
			if a.busy[id] || a.active[id] {
				a.mu.Unlock()
				return nil, ErrBusy
			}
			material, ok := a.material[id]
			if !ok || a.preparations[prepared.ChildID] != prepared || !prepared.AuthorizationSaved {
				a.mu.Unlock()
				return nil, errors.New("unprepared account grant")
			}
			a.active[id], a.opened = true, a.opened+1
			qualityError := a.qualityError
			a.mu.Unlock()
			validate := func() error {
				a.mu.Lock()
				defer a.mu.Unlock()
				if !a.active[id] || a.preparations[prepared.ChildID] != prepared {
					return errors.New("account lease no longer current")
				}
				return nil
			}
			qualityChecked := false
			return &AccountGrantLease{
				Account: material, ExpiresAt: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Validate: validate,
				Quality: func(ctx context.Context, check func() error) (func() error, error) {
					if err := check(); err != nil {
						return nil, err
					}
					if qualityError != nil {
						return nil, qualityError
					}
					return func() error {
						if err := check(); err != nil {
							return err
						}
						qualityChecked = true
						return nil
					}, nil
				},
				BeforeSend: func(ctx context.Context) error {
					if err := validate(); err != nil {
						return err
					}
					if !qualityChecked {
						return errors.New("account upload skipped the final quality guard")
					}
					a.mu.Lock()
					a.beforeSend[prepared.Candidate.Email]++
					a.mu.Unlock()
					return nil
				},
				Complete: func(ctx context.Context, delivery AccountDelivery) error {
					if err := validate(); err != nil {
						return err
					}
					if delivery.OperationID != prepared.ChildID || delivery.SourceID != id || delivery.JobID != prepared.JobID || delivery.Target != request.Target {
						return errors.New("account receipt changed the prepared child")
					}
					a.mu.Lock()
					a.completed = append(a.completed, delivery)
					a.mu.Unlock()
					return nil
				},
				Release: func() {
					a.mu.Lock()
					defer a.mu.Unlock()
					if !a.active[id] {
						t.Error("account grant lease released twice")
					}
					delete(a.active, id)
					a.closed++
				},
			}, nil
		},
	}
}

type mixedSourceWrite struct {
	Email, Source string
	Status        int
}

type mixedSourceUpstream struct {
	mu         sync.Mutex
	target     string
	accounts   *mixedPreparedAccounts
	sources    map[string]string
	files      map[string]map[string]any
	rows       map[string]map[string]any
	hidden     map[string]bool
	status     map[string]int
	writes     []mixedSourceWrite
	lists      int
	downloads  int
	quotaReads int
}

func (u *mixedSourceUpstream) snapshot() ([]mixedSourceWrite, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.writes), u.lists + u.downloads + u.quotaReads
}

func (u *mixedSourceUpstream) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	defer u.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	if u.target == "cpa" && r.Header.Get("Authorization") != "Bearer fixture-cpa" || u.target == "sub2api" && r.Header.Get("x-api-key") != syntheticAdminKey {
		t.Error("mixed source request used the wrong management connection")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v8/management/credentials":
		u.lists++
		rows := make([]map[string]any, 0, len(u.files))
		for _, name := range sortedMixedKeys(u.files) {
			file := u.files[name]
			email, _ := file["email"].(string)
			if u.hidden[email] {
				continue
			}
			rows = append(rows, map[string]any{"name": name, "note": file["note"], "auth_index": file["note"],
				"type": "codex", "provider": "codex", "account_type": "oauth", "status": "active", "source": "file",
				"disabled": false, "unavailable": false, "email": email,
				"id_token": map[string]any{"chatgpt_account_id": file["account_id"], "plan_type": "plus"}})
		}
		reply(map[string]any{"page": 1, "page_size": 100, "total": len(rows), "has_more": false, "observed_at": time.Now().UTC(), "files": rows})
	case "GET /v8/management/credentials/download":
		u.downloads++
		file := u.files[r.URL.Query().Get("name")]
		if file == nil {
			w.WriteHeader(http.StatusNotFound)
			reply(map[string]string{"error": "file not found"})
			return
		}
		reply(file)
	case "POST /v8/management/requests/api-call":
		u.quotaReads++
		var request map[string]any
		if json.NewDecoder(r.Body).Decode(&request) != nil || request["method"] != "GET" || request["url"] != "https://chatgpt.com/backend-api/wham/usage" {
			t.Error("unexpected mixed source quota request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var file map[string]any
		for _, candidate := range u.files {
			if candidate["note"] == request["auth_index"] {
				file = candidate
				break
			}
		}
		if file == nil {
			t.Error("quota read did not identify a saved file")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := json.Marshal(map[string]any{"email": file["email"], "user_id": file["chatgpt_user_id"], "account_id": file["account_id"], "plan_type": "plus",
			"rate_limit": map[string]any{"allowed": true, "limit_reached": false,
				"primary_window":   map[string]any{"limit_window_seconds": 18000, "used_percent": 0},
				"secondary_window": map[string]any{"limit_window_seconds": 604800, "used_percent": 0}}})
		reply(map[string]any{"status_code": 200, "body": string(body), "header": map[string][]string{"Date": {time.Now().UTC().Format(http.TimeFormat)}}})
	case "GET /api/v1/admin/accounts":
		u.lists++
		rows := make([]map[string]any, 0, len(u.rows))
		for _, email := range sortedMixedKeys(u.rows) {
			if !u.hidden[email] {
				rows = append(rows, u.rows[email])
			}
		}
		reply(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
	case "POST /v8/management/credentials", "POST /api/v1/admin/accounts/import/codex-session":
		var body, material map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("malformed mixed source upload")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		marker, _ := body["note"].(string)
		material = body
		if u.target == "sub2api" {
			content, _ := body["content"].(string)
			marker, _ = body["notes"].(string)
			if body["update_existing"] != false || json.Unmarshal([]byte(content), &material) != nil {
				t.Error("mixed source upload was not a create-only Codex import")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		email, _ := material["email"].(string)
		source := u.sources[email]
		if source == "" || source == "account" && !inventory.ValidProjectMarker(marker) || source == "credential" && !strings.HasPrefix(marker, "tosub2-stock-") {
			t.Error("upload lost its source-specific provenance")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if source == "account" {
			u.accounts.mu.Lock()
			guarded := u.accounts.beforeSend[email] > 0
			u.accounts.mu.Unlock()
			if !guarded {
				t.Error("account reached upstream without its final transfer guard")
			}
		}
		status := u.status[email]
		if status == 0 {
			status = http.StatusOK
		}
		u.writes = append(u.writes, mixedSourceWrite{Email: email, Source: source, Status: status})
		if status != http.StatusOK {
			w.WriteHeader(status)
			reply(map[string]string{"error": "synthetic upstream response"})
			return
		}
		if u.target == "cpa" {
			name := r.URL.Query().Get("name")
			if name == "" || u.files[name] != nil {
				t.Error("create-only CPA upload overwrote a saved file")
			}
			u.files[name] = body
			reply(map[string]string{"status": "ok"})
		} else {
			id := len(u.rows) + 1
			u.rows[email] = map[string]any{"id": id, "notes": marker, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}}
			reply(map[string]any{"code": 0, "data": map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0,
				"items": []any{map[string]any{"index": 1, "action": "created", "account_id": id}}}})
		}
	default:
		t.Errorf("unexpected mixed source request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func sortedMixedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func mixedSourceMaterial(name string) map[string]any {
	return map[string]any{"type": "oauth", "platform": "openai", "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": name + "@example.invalid", "access_token": "synthetic-access-" + name,
		"refresh_token": "synthetic-refresh-" + name, "chatgpt_user_id": "user-" + name, "chatgpt_account_id": "workspace-" + name,
		"plan_type": "plus", "expires_at": "2099-01-01T00:00:00Z",
	}}
}

func newMixedSourceUpstream(target string, accountCount int) *mixedSourceUpstream {
	a := &mixedPreparedAccounts{material: make(map[string]map[string]any), preparations: make(map[string]AccountPreparation),
		prepareCalls: make(map[string]int), busy: make(map[string]bool), failed: make(map[string]bool), active: make(map[string]bool), beforeSend: make(map[string]int)}
	u := &mixedSourceUpstream{target: target, accounts: a, sources: make(map[string]string), files: make(map[string]map[string]any),
		rows: make(map[string]map[string]any), hidden: make(map[string]bool), status: make(map[string]int)}
	for index := range accountCount {
		name := fmt.Sprintf("account-%02d", index)
		candidate := AccountCandidate{SourceID: "account:" + name, AccountID: name, JobID: "job-" + name, Email: name + "@example.invalid",
			OperationAt: time.Unix(1700000000+int64(index), 0).UTC(), AuthorizationID: "grant-" + name}
		a.candidates = append(a.candidates, candidate)
		a.material[candidate.SourceID] = mixedSourceMaterial(name)
		u.sources[candidate.Email] = "account"
	}
	return u
}

func (u *mixedSourceUpstream) connect(t *testing.T, c *Connection) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { u.serve(t, w, r) }))
	t.Cleanup(server.Close)
	c.BaseURL = server.URL
	var err error
	if u.target == "cpa" {
		c.Adapter, err = remote.NewCPA(cpa.Config{BaseURL: server.URL, APIKey: "fixture-cpa"})
	} else {
		c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func newMixedSourceFixture(t *testing.T, target, preference string, accountCount, credentialCount, need, roundLimit, totalLimit int) *mixedSourceFixture {
	t.Helper()
	x := setup(t)
	u := newMixedSourceUpstream(target, accountCount)
	a := u.accounts
	for index := range credentialCount {
		name := fmt.Sprintf("credential-%02d", index)
		body, err := json.Marshal(mixedSourceMaterial(name))
		if err != nil {
			t.Fatal(err)
		}
		batch, err := x.repo.Import(t.Context(), "mixed-import-"+name, []inventory.File{{Name: name + ".json", Data: body}})
		if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
			t.Fatal("mixed source fixture import failed", err)
		}
		u.sources[name+"@example.invalid"] = "credential"
	}
	x.svc.deps.AccountSource = a.hooks(t)
	u.connect(t, &x.c)
	p, err := x.svc.policy(target)
	if err != nil {
		t.Fatal(err)
	}
	p.Enabled, p.CountEnabled, p.QuotaEnabled, p.CleanupEnabled = true, true, false, false
	p.SourcePreference, p.TargetCount, p.RoundLimit, p.TotalLimit, p.CooldownMinutes = preference, need, roundLimit, totalLimit, 0
	p.ConfigRevision = x.c.Revision
	p, err = x.svc.Save(t.Context(), target, p)
	if err != nil {
		t.Fatal(err)
	}
	return &mixedSourceFixture{x: x, target: target, policy: p, accounts: a, upstream: u}
}

func (f *mixedSourceFixture) execute(t *testing.T, id string) Run {
	t.Helper()
	run, err := f.x.svc.Act(t.Context(), f.target, "execute", id, f.policy.Revision, f.x.c.Revision)
	if err != nil {
		t.Fatal("mixed source execution failed", err)
	}
	f.accounts.mu.Lock()
	defer f.accounts.mu.Unlock()
	if len(f.accounts.active) != 0 || f.accounts.opened != f.accounts.closed {
		t.Fatal("completed mixed source execution retained an account grant lease")
	}
	return run
}

func mixedSourceOrder(preference string) (string, string) {
	if preference == AccountsFirst {
		return "account", "credential"
	}
	return "credential", "account"
}

func mixedSourceEmail(source string, index int) string {
	return fmt.Sprintf("%s-%02d@example.invalid", source, index)
}

func (f *mixedSourceFixture) assertWrites(t *testing.T, run Run, emails []string, accepted int) {
	t.Helper()
	writes, _ := f.upstream.snapshot()
	got := make([]string, len(writes))
	for index, write := range writes {
		got[index] = write.Email
	}
	if !slices.Equal(got, emails) || run.Accepted != accepted || run.Dispatched != len(emails) || run.FinishedAt.IsZero() {
		t.Fatalf("mixed source order/budget mismatch: emails=%v accepted=%d dispatched=%d code=%s, want=%v accepted=%d", got, run.Accepted, run.Dispatched, run.Code, emails, accepted)
	}
	if run.PolicySnapshot == nil || run.PolicySnapshot.SourcePreference != f.policy.SourcePreference {
		t.Fatal("mixed source history omitted the applied source preference")
	}
	stored, err := f.x.svc.readRun(f.target, run.OperationID)
	if err != nil || stored.Accepted != run.Accepted || stored.Dispatched != run.Dispatched ||
		!reflect.DeepEqual(stored.AccountAttempts, run.AccountAttempts) || !slices.Equal(stored.Claims, run.Claims) ||
		!slices.Equal(stored.Results, run.Results) {
		t.Fatal("mixed source history lost an original account or credential receipt", err)
	}
	stock, err := f.x.repo.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range stock {
		if f.upstream.sources[item.Email] != "credential" {
			t.Fatal("account source was silently imported into the credential inventory")
		}
	}
}

func TestMixedSourcePreferenceAndFallback(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, preference := range []string{AccountsFirst, CredentialsFirst} {
			for _, scenario := range []struct {
				name                string
				first, second, need int
				skip, busy, reject  bool
				skipAfterSuccess    bool
			}{
				{name: "preferred sufficient", first: 3, second: 3, need: 2},
				{name: "preferred insufficient", first: 1, second: 3, need: 3},
				{name: "preferred empty", second: 3, need: 2},
				{name: "preferred skipped", first: 2, second: 2, need: 2, skip: true},
				{name: "preferred busy", first: 2, second: 2, need: 2, busy: true},
				{name: "preferred partial unavailable", first: 2, second: 3, need: 3, skipAfterSuccess: true},
				{name: "preferred partial refusal", first: 2, second: 3, need: 3, reject: true},
				{name: "both insufficient", first: 1, second: 1, need: 3},
			} {
				// Only the Sub2API importer has a known negative HTTP 400
				// receipt. CPA v8 keeps that response unknown; its separate
				// unknown-receipt scenario must stop instead of falling back.
				if scenario.reject && target == "cpa" {
					continue
				}
				t.Run(target+"/"+preference+"/"+scenario.name, func(t *testing.T) {
					first, second := mixedSourceOrder(preference)
					accountCount, credentialCount := scenario.first, scenario.second
					if preference == CredentialsFirst {
						accountCount, credentialCount = scenario.second, scenario.first
					}
					f := newMixedSourceFixture(t, target, preference, accountCount, credentialCount, scenario.need, 8, 20)
					firstEmail := mixedSourceEmail(first, 0)
					skippedIndex := -1
					if scenario.skip || scenario.busy || scenario.skipAfterSuccess {
						skippedIndex = 0
						if scenario.skipAfterSuccess {
							skippedIndex = 1
						}
						skippedEmail := mixedSourceEmail(first, skippedIndex)
						if first == "account" {
							id := f.accounts.candidates[skippedIndex].SourceID
							if scenario.skip || scenario.skipAfterSuccess {
								f.accounts.failed[id] = true
							} else {
								f.accounts.busy[id] = true
							}
						} else {
							f.x.svc.deps.Guard = func(_ context.Context, item inventory.Item) error {
								if item.Email == skippedEmail {
									return errors.New("synthetic candidate protection")
								}
								return nil
							}
						}
					}
					if scenario.reject {
						f.upstream.status[firstEmail] = http.StatusBadRequest
					}
					var want []string
					accepted := 0
					for index := 0; index < scenario.first && accepted < scenario.need; index++ {
						if index == skippedIndex {
							continue
						}
						want = append(want, mixedSourceEmail(first, index))
						if index != 0 || !scenario.reject {
							accepted++
						}
					}
					for index := 0; index < scenario.second && accepted < scenario.need; index++ {
						want = append(want, mixedSourceEmail(second, index))
						accepted++
					}
					run := f.execute(t, newID())
					f.assertWrites(t, run, want, accepted)
					if preference == CredentialsFirst && scenario.name == "preferred sufficient" && f.accounts.preparationCount() != 0 {
						t.Fatal("sufficient preferred credentials unnecessarily prepared an account")
					}
				})
			}
		}
	}
}

func TestMixedSourceFallbackSharesRoundAndTotalBudget(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, preference := range []string{AccountsFirst, CredentialsFirst} {
			for _, limit := range []string{"round", "total"} {
				t.Run(target+"/"+preference+"/"+limit, func(t *testing.T) {
					first, second := mixedSourceOrder(preference)
					accounts, credentials := 1, 4
					if preference == CredentialsFirst {
						accounts, credentials = credentials, accounts
					}
					roundLimit, totalLimit := 8, 8
					if limit == "round" {
						roundLimit = 2
					} else {
						totalLimit = 2
					}
					f := newMixedSourceFixture(t, target, preference, accounts, credentials, 4, roundLimit, totalLimit)
					run := f.execute(t, newID())
					f.assertWrites(t, run, []string{mixedSourceEmail(first, 0), mixedSourceEmail(second, 0)}, 2)
					if run.Code != limit+"_limit" {
						t.Fatal("fallback reset the shared budget or lost its stop reason", run.Code)
					}
				})
			}
		}
	}
}

func TestMixedSourceSavedUnlistedReservesCapacityBeforeFallback(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, preference := range []string{AccountsFirst, CredentialsFirst} {
			for _, cap := range []string{"count", "total"} {
				t.Run(target+"/"+preference+"/"+cap, func(t *testing.T) {
					first, second := mixedSourceOrder(preference)
					accounts, credentials := 1, 3
					if preference == CredentialsFirst {
						accounts, credentials = credentials, accounts
					}
					need, total := 1, 8
					want := []string{mixedSourceEmail(first, 0)}
					if cap == "total" {
						need, total = 3, 2
						want = append(want, mixedSourceEmail(second, 0))
					}
					f := newMixedSourceFixture(t, target, preference, accounts, credentials, need, 8, total)
					f.upstream.hidden[want[0]] = true
					run := f.execute(t, newID())
					f.assertWrites(t, run, want, len(want))
					if run.Observation == nil || !run.Observation.CountLow || cap == "total" && run.Code != "total_limit" {
						t.Fatal("saved-but-unlisted fixture lost its live deficit or total cap", run.Code)
					}
				})
			}
		}
	}
}

func TestMixedSourceQualitySettingsFailureDoesNotFallback(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		for _, preference := range []string{AccountsFirst, CredentialsFirst} {
			t.Run(target+"/"+preference, func(t *testing.T) {
				f := newMixedSourceFixture(t, target, preference, 2, 2, 1, 4, 8)
				f.accounts.qualityError = accountquality.ErrSettingsUnavailable
				f.x.svc.deps.Quality = func(context.Context, inventory.Item, map[string]any, func() error, func(string) error) (func() error, error) {
					return nil, accountquality.ErrSettingsUnavailable
				}
				run := f.execute(t, newID())
				writes, _ := f.upstream.snapshot()
				if len(writes) != 0 || run.Dispatched != 0 || run.Accepted != 0 || run.Code != "quality_settings_unavailable" {
					t.Fatal("global quality settings failure authorized source fallback", run.Code, run.Dispatched)
				}
				if preference == CredentialsFirst && f.accounts.preparationCount() != 0 {
					t.Fatal("global credential quality failure launched an account preparation")
				}
			})
		}
	}
}

func TestMixedSourceUnknownReceiptStopsFallbackAndSurvivesRestart(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		statuses := []int{http.StatusBadGateway}
		if target == "cpa" {
			// The v8 credentials endpoint has no proven negative HTTP 400
			// receipt. The legacy v0 auth-files contract is independent.
			statuses = append(statuses, http.StatusBadRequest)
		}
		for _, preference := range []string{AccountsFirst, CredentialsFirst} {
			for _, status := range statuses {
				t.Run(fmt.Sprintf("%s/%s/HTTP_%d", target, preference, status), func(t *testing.T) {
					first, second := mixedSourceOrder(preference)
					accounts, credentials := 1, 2
					if preference == CredentialsFirst {
						accounts, credentials = credentials, accounts
					}
					f := newMixedSourceFixture(t, target, preference, accounts, credentials, 1, 4, 8)
					firstEmail := mixedSourceEmail(first, 0)
					f.upstream.status[firstEmail] = status
					id := newID()
					original := f.execute(t, id)
					f.assertWrites(t, original, []string{firstEmail}, 0)
					if original.Pending != 1 {
						t.Fatal("unknown upload lost its pending receipt", original.Code)
					}
					if preference == AccountsFirst {
						if len(original.AccountAttempts) != 1 || original.AccountAttempts[0].Delivery.Outcome != "unknown" || len(original.Claims) != 0 || len(original.Results) != 0 {
							t.Fatal("unknown account upload became a failed candidate or entered credential fallback", original.Code)
						}
					} else if len(original.Claims) != 1 || len(original.Results) != 1 || original.Results[0].Outcome != "unknown" || len(original.AccountAttempts) != 0 || f.accounts.preparationCount() != 0 {
						t.Fatal("unknown credential upload became a failed candidate or entered account fallback", original.Code)
					}
					beforeCalls := f.accounts.preparationCount()
					_, beforeReads := f.upstream.snapshot()
					old := f.x.svc
					if err := old.Close(t.Context()); err != nil {
						t.Fatal(err)
					}
					var err error
					f.x.svc, err = New(old.dataRoot, f.x.repo, old.deps)
					if err != nil {
						t.Fatal(err)
					}
					for range 2 {
						recovered := f.execute(t, id)
						f.assertWrites(t, recovered, []string{firstEmail}, 0)
						_, reads := f.upstream.snapshot()
						if recovered.Pending != original.Pending || !reflect.DeepEqual(recovered.AccountAttempts, original.AccountAttempts) ||
							!slices.Equal(recovered.Claims, original.Claims) || !slices.Equal(recovered.Results, original.Results) ||
							!recovered.FinishedAt.Equal(original.FinishedAt) || reads != beforeReads || f.accounts.preparationCount() != beforeCalls {
							t.Fatal("completed unknown receipt was reopened after restart")
						}
					}
					// A separately reviewed future round can use an independent grant.
					// This does not test the bridge's same-grant fence with a fake hook.
					f.policy.SourcePreference = CredentialsFirst
					if preference == CredentialsFirst {
						f.policy.SourcePreference = AccountsFirst
					}
					f.policy, err = f.x.svc.Save(t.Context(), target, f.policy)
					if err != nil {
						t.Fatal(err)
					}
					next := f.execute(t, newID())
					writes, _ := f.upstream.snapshot()
					wantCalls := beforeCalls
					if second == "account" {
						wantCalls++
					}
					if next.Accepted != 1 || next.Dispatched != 1 || len(writes) != 2 || writes[1].Email != mixedSourceEmail(second, 0) || f.accounts.preparationCount() != wantCalls {
						t.Fatal("unrelated historical unknown prevented independent source replenishment", next.Code)
					}
					retained, err := f.x.svc.readRun(target, original.OperationID)
					if err != nil || !reflect.DeepEqual(retained.AccountAttempts, original.AccountAttempts) ||
						!slices.Equal(retained.Claims, original.Claims) || !slices.Equal(retained.Results, original.Results) || retained.Pending != 1 ||
						!retained.FinishedAt.Equal(original.FinishedAt) {
						t.Fatal("independent replenishment rewrote the original unknown receipt", err)
					}
				})
			}
		}
	}
}
