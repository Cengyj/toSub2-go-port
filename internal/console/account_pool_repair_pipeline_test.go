package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/store"
)

// These tests keep the production HTTP editor, policy guards, parent journal,
// Manager, optional upload workflow and inventory repository. Only the remote
// CPA and the authentication runner are controlled by the fixture.
type accountRepairPipelineFixture struct {
	t       *testing.T
	s       *Server
	m       *jobs.Manager
	remote  *httptest.Server
	vault   *inventoryBrowserVault
	logins  atomic.Int32
	mu      sync.Mutex
	jobID   string
	rows    []map[string]any
	files   map[string]map[string]any
	events  []accountRepairPipelineEvent
	deny    bool
	unknown bool
}

type accountRepairPipelineEvent struct {
	kind  string
	child jobs.AutomaticChildState
}

func newAccountRepairPipelineFixture(t *testing.T) *accountRepairPipelineFixture {
	t.Helper()
	s, m := sharedMonitorFixture(t)
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	vault := &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
	if err := s.replenish.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.poolPipeline != nil {
		if err := s.poolPipeline.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	s.monitorVault = vault
	m.SetCredentialStore(vault)
	s.initializeInventory()
	s.initializePoolPipeline()
	f := &accountRepairPipelineFixture{t: t, s: s, m: m, vault: vault, files: make(map[string]map[string]any)}
	f.remote = httptest.NewServer(http.HandlerFunc(f.serveCPA))
	t.Cleanup(f.remote.Close)
	t.Cleanup(func() {
		f.s.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.m.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", f.remote.URL)
	return f
}

func (f *accountRepairPipelineFixture) record(kind string) {
	f.mu.Lock()
	m, id := f.m, f.jobID
	f.mu.Unlock()
	event := accountRepairPipelineEvent{kind: kind}
	if id != "" {
		if job, ok := m.Get(id); ok && job.Automation.ChildID != "" {
			event.child, _ = m.AutomaticChild(context.Background(), job.Automation)
		}
	}
	f.mu.Lock()
	f.events = append(f.events, event)
	f.mu.Unlock()
}

func (f *accountRepairPipelineFixture) ledger() []accountRepairPipelineEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]accountRepairPipelineEvent(nil), f.events...)
}

func (f *accountRepairPipelineFixture) count(kind string) int {
	n := 0
	for _, event := range f.ledger() {
		if event.kind == kind {
			n++
		}
	}
	return n
}

func (f *accountRepairPipelineFixture) serveCPA(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer shared-cpa-test-key" {
		f.t.Error("pipeline used an unexpected management credential")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	switch r.Method + " " + r.URL.Path {
	case "GET /v0/management/auth-files":
		f.record("repair-list")
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.deny {
			w.WriteHeader(http.StatusUnauthorized)
			write(map[string]string{"error": "synthetic management authorization rejected"})
			return
		}
		write(map[string]any{"files": f.rows})
	case "GET /v0/management/auth-files/download", "GET /v8/management/credentials/download":
		f.mu.Lock()
		defer f.mu.Unlock()
		file, ok := f.files[r.URL.Query().Get("name")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			write(map[string]string{"error": "file not found"})
			return
		}
		write(file)
	case "POST /v0/management/auth-files", "POST /v8/management/credentials":
		kind := "repair-upload"
		if strings.HasPrefix(r.URL.Path, "/v8/") {
			kind = "create"
		}
		f.record(kind)
		var file map[string]any
		if json.NewDecoder(r.Body).Decode(&file) != nil || r.URL.Query().Get("name") == "" {
			f.t.Error("invalid CPA upload")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		name := r.URL.Query().Get("name")
		f.files[name] = file
		if kind == "repair-upload" {
			for _, row := range f.rows {
				if row["name"] == name {
					row["status"], row["status_message"] = "active", ""
				}
			}
			if f.unknown {
				write(map[string]any{})
				return
			}
		}
		write(map[string]string{"status": "ok"})
	case "GET /v8/management/credentials":
		f.record("inventory-list")
		f.mu.Lock()
		defer f.mu.Unlock()
		rows := make([]map[string]any, 0, len(f.rows)+len(f.files))
		seen := make(map[string]bool)
		for i, row := range f.rows {
			name := row["name"].(string)
			seen[name] = true
			claims, _ := row["id_token"].(map[string]any)
			rows = append(rows, map[string]any{"name": name, "id": name, "type": "codex", "auth_index": fmt.Sprintf("repair-%d", i),
				"source": "file", "runtime_only": false, "account_type": "oauth", "email": row["email"], "id_token": claims,
				"status": row["status"], "disabled": false, "unavailable": false})
		}
		for name, file := range f.files {
			if seen[name] {
				continue
			}
			rows = append(rows, map[string]any{"name": name, "id": name, "type": "codex", "auth_index": "stock-" + poolRepairDigest(name)[:12],
				"source": "file", "runtime_only": false, "account_type": "oauth", "email": file["email"], "note": file["note"],
				"id_token": map[string]any{"chatgpt_account_id": file["account_id"], "plan_type": "plus"},
				"status":   "active", "disabled": false, "unavailable": false})
		}
		write(map[string]any{"files": rows, "total": len(rows), "page": 1, "page_size": 100, "has_more": false, "observed_at": time.Now().UTC()})
	case "POST /v8/management/requests/api-call":
		f.record("inventory-probe")
		var request struct {
			Index  string            `json:"auth_index"`
			Header map[string]string `json:"header"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			f.t.Error("invalid forwarded inventory probe")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		status := http.StatusOK
		var user string
		f.mu.Lock()
		for i, row := range f.rows {
			if request.Index == fmt.Sprintf("repair-%d", i) {
				user = "user-" + strings.TrimSuffix(row["email"].(string), "@example.test")
				if row["status"] != "active" {
					status = http.StatusUnauthorized
				}
			}
		}
		for name, file := range f.files {
			if request.Index == "stock-"+poolRepairDigest(name)[:12] {
				user, _ = file["chatgpt_user_id"].(string)
			}
		}
		f.mu.Unlock()
		if user == "" || request.Header["Chatgpt-Account-Id"] == "" {
			f.t.Error("forwarded usage could not identify its exact authorization")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		usage, _ := json.Marshal(map[string]any{"account_id": request.Header["Chatgpt-Account-Id"], "user_id": user,
			"rate_limit": map[string]any{"allowed": true,
				"primary_window":   map[string]any{"limit_window_seconds": 18000, "used_percent": 0, "reset_after_seconds": 1800},
				"secondary_window": map[string]any{"limit_window_seconds": 604800, "used_percent": 0, "reset_after_seconds": 3600},
			}})
		write(map[string]any{"status_code": status, "header": map[string][]string{"Date": {time.Now().UTC().Format(http.TimeFormat)}},
			"body": string(usage)})
	default:
		f.t.Error("unexpected pipeline remote request", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *accountRepairPipelineFixture) account(id string) *jobs.Job {
	f.t.Helper()
	job, row := cpaRepairFixture(f.t, f.s, f.m, id)
	if err := f.vault.Save(job.Email, credentials.Credentials{Password: "synthetic-password"}); err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	f.rows = append(f.rows, row)
	f.files[row["name"].(string)] = map[string]any{"type": "codex", "email": job.Email, "account_id": "account-" + id, "note": row["note"]}
	f.mu.Unlock()
	return job
}

func (f *accountRepairPipelineFixture) apply(replenishEnabled bool) {
	f.t.Helper()
	body := pipelinePoolPolicyBody(f.t, f.s, "cpa", true)
	a := body["automationPolicy"].(poolAutomationPolicy)
	a.AutoReloginEnabled, a.ReloginFirst, a.CooldownMinutes = true, true, 0
	a.ExcludedPlanTypes = []string{"free"}
	p := body["inventoryPolicy"].(replenish.Policy)
	p.Enabled, p.CountEnabled, p.QuotaEnabled, p.CleanupEnabled = replenishEnabled, true, false, false
	p.TargetCount, p.RoundLimit, p.TotalLimit, p.CooldownMinutes = 2, 1, 10, 0
	p.PreUploadReview.Enabled = false
	p.SourcePreference = replenish.CredentialsFirst
	body["automationPolicy"], body["inventoryPolicy"] = a, p
	applyUnifiedPool(f.t, f.s, body)
	if f.s.poolMonitor.Version != 3 || f.s.poolPipeline == nil || f.s.poolPipelineInitErr != nil {
		f.t.Fatal("fixture did not enter the production v3 pipeline", f.s.poolPipelineInitErr)
	}
}

func (f *accountRepairPipelineFixture) tick() {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 5*time.Second)
	defer cancel()
	if err := f.s.poolPipeline.Tick(ctx); err != nil {
		f.t.Fatal("pipeline tick", err)
	}
}

func (f *accountRepairPipelineFixture) child(jobID string) jobs.AutomaticChildState {
	f.t.Helper()
	job, ok := f.m.Get(jobID)
	if !ok || job.Automation.ChildID == "" {
		f.t.Fatal("pipeline did not admit a real automatic child", jobID)
	}
	state, err := f.m.AutomaticChild(f.t.Context(), job.Automation)
	if err != nil {
		f.t.Fatal("automatic child receipt", err)
	}
	return state
}

func (f *accountRepairPipelineFixture) await(jobID string, done func(jobs.AutomaticChildState) bool) jobs.AutomaticChildState {
	f.t.Helper()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		state := f.child(jobID)
		if done(state) {
			return state
		}
		select {
		case <-deadline:
			f.t.Fatalf("automatic child did not reach expected state: %+v", state)
		case <-ticker.C:
		}
	}
}

func (f *accountRepairPipelineFixture) wrapRunner(operation jobs.Runner) {
	f.m.SetRunner(application.ReloginUploadRunner(f.m, func(ctx context.Context, job *jobs.Job, emit func(jobs.JobEvent)) error {
		f.logins.Add(1)
		f.record("login")
		return operation(ctx, job, emit)
	}, func(ctx context.Context, job *jobs.Job, _ func(jobs.JobEvent)) error {
		return application.UploadSavedAuthorizationAtOrigin(ctx, f.s.cfg.OutputRoot, "https://chatgpt.com", f.m, job, nil)
	}))
}

func (f *accountRepairPipelineFixture) saveFreshGrant(ctx context.Context, job *jobs.Job) error {
	data, err := json.Marshal(map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{
		"platform": "openai", "type": "oauth", "credentials": map[string]any{
			"email": job.Email, "client_id": protocol.DefaultCodexClientID, "access_token": "synthetic-fresh-access", "refresh_token": "synthetic-fresh-refresh",
			"chatgpt_account_id": "account-" + job.ID, "chatgpt_user_id": "user-" + job.ID, "plan_type": "plus", "expires_at": "2099-01-01T00:00:00Z",
		},
	}}})
	if err != nil {
		return err
	}
	if err := privatefile.Write(ctx, filepath.Join(f.s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"), data); err != nil {
		return err
	}
	f.m.UpdateResult(job.ID, true, "synthetic fresh authorization saved")
	return nil
}

func (f *accountRepairPipelineFixture) assertWaitingPreventsHandoff(jobID string) {
	f.t.Helper()
	f.tick()
	state := f.child(jobID)
	if state.ExecutionDone || state.Settled || f.count("inventory-list") != 0 || f.count("create") != 0 {
		f.t.Fatalf("unfinished child handed off to inventory: child=%+v ledger=%+v", state, f.ledger())
	}
	before, err := os.ReadFile(f.s.poolMonitorFile())
	if err != nil {
		f.t.Fatal(err)
	}
	switchTarget := pipelinePoolPolicyBody(f.t, f.s, "sub2api", true)
	reply := frontendRequest(f.s, http.MethodPost, "/api/pool-monitor", switchTarget, f.s.token)
	after, readErr := os.ReadFile(f.s.poolMonitorFile())
	if reply.Code != http.StatusConflict || readErr != nil || !bytes.Equal(before, after) {
		f.t.Fatalf("unfinished child allowed policy replacement: HTTP %d %s", reply.Code, reply.Body)
	}
	current := f.child(jobID)
	if current.Ref != state.Ref || current.ExecutionDone || current.Settled {
		f.t.Fatal("refused save changed or canceled the child", current)
	}
}

func (f *accountRepairPipelineFixture) assertFreshInspectionAndOneCreate(terminal jobs.AutomaticChildState) {
	f.t.Helper()
	firstList, firstProbe, firstCreate := -1, -1, -1
	for i, event := range f.ledger() {
		if event.kind == "inventory-list" || event.kind == "inventory-probe" || event.kind == "create" {
			if !event.child.ExecutionDone || !event.child.Settled || !event.child.PersistenceConfirmed || event.child.NeedsReview || event.child.Ref != terminal.Ref {
				f.t.Fatal("inventory ran before the exact child terminal receipt", event)
			}
		}
		if event.kind == "inventory-list" && firstList < 0 {
			firstList = i
		}
		if event.kind == "inventory-probe" && firstProbe < 0 {
			firstProbe = i
		}
		if event.kind == "create" && firstCreate < 0 {
			firstCreate = i
		}
	}
	if firstList < 0 || firstProbe <= firstList || firstCreate <= firstProbe || f.count("create") != 1 {
		f.t.Fatalf("actual terminal did not lead to fresh complete inspection before replenishment: ledger=%+v", f.ledger())
	}
	document, err := f.s.poolPipeline.readDocument(f.t.Context())
	if err != nil || document.Current != nil || document.Last == nil || document.Last.Maintenance.OperationID == "" {
		f.t.Fatal("pipeline did not retain its completed maintenance receipt", err, document)
	}
	run, err := f.s.replenish.RunReceipt(f.t.Context(), "cpa", document.Last.Maintenance.OperationID)
	if err != nil || run.InitialObservation == nil || !run.InitialObservation.Complete || !run.InitialObservation.CountComplete ||
		run.Observation == nil || !run.Observation.Complete || !run.Observation.CountComplete ||
		run.InitialObservation.At.Before(terminal.FinishedAt) || run.Accepted != 1 {
		f.t.Fatalf("supplement used an incomplete or preterminal observation: err=%v receipt=%+v", err, run)
	}
}

func TestAccountPoolRepairPipelineManagement401StopsWholeCycle(t *testing.T) {
	f := newAccountRepairPipelineFixture(t)
	job := f.account("pipeline-management-401")
	importManualSub2Credential(t, f.s, "management-401-stock")
	f.mu.Lock()
	f.jobID, f.deny = job.ID, true
	f.mu.Unlock()
	f.wrapRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error { return errors.New("unexpected login") })
	f.apply(true)
	f.m.Start()
	f.tick()
	f.tick()
	current, _ := f.m.Get(job.ID)
	document, err := f.s.poolPipeline.readDocument(t.Context())
	if err != nil || document.Current != nil || document.Last == nil || document.Last.Code != "repair_observation_failed" ||
		current.Automation.ChildID != "" || f.logins.Load() != 0 || f.count("repair-list") != 1 || f.count("inventory-list") != 0 || f.count("create") != 0 {
		t.Fatalf("management 401 became an account failure or continued the cycle: err=%v document=%+v ledger=%+v", err, document, f.ledger())
	}
}

func TestAccountPoolRepairPipelineOnlyEligibleAccountsReceiveLoginChildren(t *testing.T) {
	f := newAccountRepairPipelineFixture(t)
	ready := f.account("pipeline-eligible")
	manual := f.account("pipeline-manual")
	f.m.RecordAuthorization(manual.ID, false, "manual authorization", nil)
	missing := f.account("pipeline-no-login-material")
	if err := f.vault.Delete(missing.Email); err != nil {
		t.Fatal(err)
	}
	f.m.UpdateStoredCredentials(missing.ID, credentials.Credentials{})
	sharedEmail := f.account("pipeline-credential")
	stock := importManualSub2Credential(t, f.s, "pipeline-credential")
	before, err := f.s.inventory.Get(t.Context(), stock.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.jobID = ready.ID
	// The remote credential shares an email with a real account but belongs
	// to another workspace. It must not borrow that account's login material.
	for _, row := range f.rows {
		if row["email"] == sharedEmail.Email {
			row["id_token"] = map[string]any{"chatgpt_account_id": "manual-shared", "plan_type": "plus"}
		}
	}
	f.mu.Unlock()
	f.wrapRunner(func(_ context.Context, job *jobs.Job, _ func(jobs.JobEvent)) error {
		if job.ID != ready.ID {
			t.Error("credential or ineligible account reached login", job.ID)
		}
		return errors.New("synthetic login rejected")
	})
	f.apply(false)
	f.tick()
	for _, id := range []string{manual.ID, missing.ID, sharedEmail.ID} {
		job, _ := f.m.Get(id)
		if job.Automation.ChildID != "" || job.Status == jobs.StatusQueued {
			t.Fatal("ineligible source became an automatic login child", id)
		}
	}
	if got := f.child(ready.ID); got.Status != "queued" || got.ExecutionDone || got.Settled {
		t.Fatal("eligible single-item 401 did not create an unfinished child", got)
	}
	f.m.Start()
	f.await(ready.ID, func(state jobs.AutomaticChildState) bool { return state.ExecutionDone })
	f.tick()
	after, err := f.s.inventory.Get(t.Context(), stock.ID)
	if err != nil || !reflect.DeepEqual(before, after) || f.logins.Load() != 1 || f.count("repair-upload") != 0 || f.count("create") != 0 {
		t.Fatal("repair qualification changed a pure credential or repeated login", err, f.ledger())
	}
}

func TestAccountPoolRepairPipelineWaitsForRealTerminalBeforeFreshInspection(t *testing.T) {
	for _, stage := range []string{"queued", "waiting-input", "finalizing", "canceled-draining", "succeeded"} {
		t.Run(stage, func(t *testing.T) {
			f := newAccountRepairPipelineFixture(t)
			job := f.account("pipeline-" + stage)
			importManualSub2Credential(t, f.s, "stock-"+stage)
			f.mu.Lock()
			f.jobID = job.ID
			f.mu.Unlock()
			entered, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			t.Cleanup(finish)
			f.wrapRunner(func(ctx context.Context, active *jobs.Job, emit func(jobs.JobEvent)) error {
				switch stage {
				case "waiting-input":
					emit(jobs.JobEvent{Status: jobs.StatusWaitingInput, Stage: "email_otp", Prompt: "synthetic input required"})
				case "finalizing":
					emit(jobs.JobEvent{Status: jobs.StatusSucceeded, Stage: "complete"})
				}
				close(entered)
				if stage == "canceled-draining" {
					<-ctx.Done()
					close(canceled)
					<-release
					return ctx.Err()
				}
				select {
				case <-release:
					if stage == "succeeded" {
						return f.saveFreshGrant(ctx, active)
					}
					return errors.New("synthetic runner finalization failed")
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			f.apply(true)
			f.tick()
			if stage != "queued" {
				f.m.Start()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("real worker did not enter the blocked runner")
				}
				if stage == "canceled-draining" {
					if !f.m.Cancel(job.ID) {
						t.Fatal("running child cancellation was rejected")
					}
					select {
					case <-canceled:
					case <-time.After(5 * time.Second):
						t.Fatal("worker did not receive cancellation")
					}
				}
			}
			f.assertWaitingPreventsHandoff(job.ID)
			state := f.child(job.ID)
			if stage == "waiting-input" && state.Status != "waiting_input" || stage == "finalizing" && state.Status != "finalizing" || stage == "queued" && state.Status != "queued" {
				t.Fatal("worker observation collapsed a nonterminal stage", stage, state)
			}
			if stage == "queued" && !f.m.Cancel(job.ID) {
				t.Fatal("queued child cancellation was rejected")
			}
			finish()
			terminal := f.await(job.ID, func(state jobs.AutomaticChildState) bool { return state.ExecutionDone && state.PersistenceConfirmed })
			if !terminal.Settled || terminal.NeedsReview || terminal.FinishedAt.IsZero() {
				t.Fatal("definite terminal outcome was not durably settled", terminal)
			}
			f.tick()
			f.assertFreshInspectionAndOneCreate(terminal)
			f.tick()
			if f.count("create") != 1 || f.logins.Load() > 1 {
				t.Fatal("settled cycle was replayed", f.ledger())
			}
		})
	}
}

func TestAccountPoolRepairPipelineRestartSettlesOldQueueWithoutRelogin(t *testing.T) {
	for _, stage := range []string{"queued", "interrupted"} {
		t.Run(stage, func(t *testing.T) {
			f := newAccountRepairPipelineFixture(t)
			job := f.account("restart-" + stage)
			importManualSub2Credential(t, f.s, "restart-stock-"+stage)
			f.mu.Lock()
			f.jobID = job.ID
			f.mu.Unlock()
			entered := make(chan struct{})
			f.wrapRunner(func(ctx context.Context, _ *jobs.Job, _ func(jobs.JobEvent)) error {
				close(entered)
				<-ctx.Done()
				return ctx.Err()
			})
			f.apply(true)
			f.tick()
			queued := f.child(job.ID)
			if stage == "interrupted" {
				f.m.Start()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("worker did not start before service interruption")
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				err := f.m.Shutdown(ctx)
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				interrupted := f.child(job.ID)
				if interrupted.Status != "interrupted" || !interrupted.ExecutionDone || !interrupted.PersistenceConfirmed {
					t.Fatal("real shutdown did not publish a durable interrupted result", interrupted)
				}
			}
			reads, logins := f.count("repair-list"), f.logins.Load()
			f.restart()
			terminal := f.child(job.ID)
			if terminal.Ref != queued.Ref || !terminal.ExecutionDone || !terminal.Settled || !terminal.PersistenceConfirmed || terminal.NeedsReview ||
				stage == "queued" && terminal.Status != "skipped" || stage == "interrupted" && terminal.Status != "interrupted" {
				t.Fatal("restart replayed or misattributed the prior child", terminal)
			}
			f.tick()
			f.assertFreshInspectionAndOneCreate(terminal)
			f.tick()
			if f.count("repair-list") != reads || f.logins.Load() != logins || f.count("repair-upload") != 0 || f.count("create") != 1 {
				t.Fatal("restart replayed discovery, login or upload", f.ledger())
			}
		})
	}
}

func (f *accountRepairPipelineFixture) restart() {
	f.t.Helper()
	f.s.Close()
	if err := f.m.Shutdown(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	st, err := store.New(f.s.cfg.OutputRoot)
	if err != nil {
		f.t.Fatal(err)
	}
	m := jobs.NewManager(context.Background(), 1, st, nil)
	m.SetCredentialStore(f.vault)
	if err := m.Restore(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	s := NewServer(f.s.cfg, m, embed.FS{}, nil, f.vault)
	f.mu.Lock()
	f.m, f.s = m, s
	f.mu.Unlock()
	f.wrapRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		return errors.New("unexpected replay after restart")
	})
	m.Start()
}

func TestAccountPoolRepairPipelineUnknownUploadSurvivesRestartWithoutReplay(t *testing.T) {
	f := newAccountRepairPipelineFixture(t)
	job := f.account("pipeline-unknown-upload")
	stock := importManualSub2Credential(t, f.s, "unknown-receipt-stock")
	f.mu.Lock()
	f.jobID, f.unknown = job.ID, true
	f.mu.Unlock()
	f.wrapRunner(func(ctx context.Context, active *jobs.Job, _ func(jobs.JobEvent)) error {
		return f.saveFreshGrant(ctx, active)
	})
	f.apply(true)
	f.tick()
	f.m.Start()
	state := f.await(job.ID, func(state jobs.AutomaticChildState) bool { return state.ExecutionDone && state.PersistenceConfirmed })
	if state.Status != "succeeded" || state.UploadStatus != "unknown" || !state.AuthorizationSaved || state.Settled || !state.NeedsReview {
		t.Fatal("unknown optional upload was confused with a failed or completed authorization", state)
	}
	f.tick()
	before, err := application.ReadCommittedAuthorization(t.Context(), f.s.cfg.OutputRoot, job.ID, 16<<20)
	if err != nil {
		t.Fatal(err)
	}
	original, err := f.s.inventory.Get(t.Context(), stock.ID)
	if err != nil {
		t.Fatal(err)
	}
	reads := f.count("repair-list")
	f.restart()
	for range 3 {
		f.tick()
	}
	restored := f.child(job.ID)
	after, readErr := application.ReadCommittedAuthorization(t.Context(), f.s.cfg.OutputRoot, job.ID, 16<<20)
	current, inventoryErr := f.s.inventory.Get(t.Context(), stock.ID)
	if readErr != nil || inventoryErr != nil || !bytes.Equal(before, after) || !reflect.DeepEqual(original, current) || restored.Ref != state.Ref ||
		!restored.NeedsReview || restored.Settled || restored.UploadStatus != "unknown" || f.logins.Load() != 1 || f.count("repair-upload") != 1 ||
		f.count("repair-list") != reads || f.count("inventory-list") != 0 || f.count("create") != 0 {
		t.Fatalf("unknown delivery replayed or lost durable state: child=%+v read=%v inventory=%v ledger=%+v", restored, readErr, inventoryErr, f.ledger())
	}
	body := pipelinePoolPolicyBody(t, f.s, "sub2api", false)
	if reply := frontendRequest(f.s, http.MethodPost, "/api/pool-monitor", body, f.s.token); reply.Code != http.StatusConflict {
		t.Fatalf("unknown receipt was orphaned by a new selection: HTTP %d %s", reply.Code, reply.Body)
	}
	status := f.s.poolPipeline.Status()
	reply := frontendRequest(f.s, http.MethodPost, "/api/pool-monitor/resolve", map[string]any{
		"cycleId": status.CycleID, "revision": status.Revision, "action": "finish-waiting",
	}, f.s.token)
	var resolution struct {
		Outcome  string             `json:"outcome"`
		Pipeline poolPipelineStatus `json:"pipeline"`
	}
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &resolution) != nil || resolution.Outcome != "waiting_ended" ||
		resolution.Pipeline.CycleID != status.CycleID || resolution.Pipeline.SaveBlocked {
		t.Fatalf("explicit resolution did not publish the finished wait: HTTP %d %s", reply.Code, reply.Body)
	}
	resolvedChild := f.child(job.ID)
	if resolvedChild.Ref != state.Ref || resolvedChild.Settled || !resolvedChild.NeedsReview || resolvedChild.UploadStatus != "unknown" {
		t.Fatal("ending the parent wait changed the unknown child receipt", resolvedChild)
	}
	// An explicit end of waiting allows a new selection, but has no authority
	// to clear the old authorization's upload fence or repeat its authentication.
	applyUnifiedPool(t, f.s, body)
	f.restart()
	journalPath := filepath.Join(f.s.cfg.OutputRoot, "pool-pipeline-v1", "state.json")
	journalBefore, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		f.tick()
	}
	journalAfter, err := os.ReadFile(journalPath)
	if err != nil || !bytes.Equal(journalBefore, journalAfter) {
		t.Fatal("idle ticks rewrote the resolved pipeline journal", err)
	}
	resolvedChild = f.child(job.ID)
	after, readErr = application.ReadCommittedAuthorization(t.Context(), f.s.cfg.OutputRoot, job.ID, 16<<20)
	current, inventoryErr = f.s.inventory.Get(t.Context(), stock.ID)
	if readErr != nil || inventoryErr != nil || !bytes.Equal(before, after) || !reflect.DeepEqual(original, current) || resolvedChild.Ref != state.Ref ||
		resolvedChild.Settled || !resolvedChild.NeedsReview || resolvedChild.UploadStatus != "unknown" || f.logins.Load() != 1 || f.count("repair-upload") != 1 ||
		f.count("repair-list") != reads || f.count("inventory-list") != 0 || f.count("create") != 0 {
		t.Fatal("explicitly resolved unknown child was replayed or lost after cold restart", resolvedChild, readErr, inventoryErr, f.ledger())
	}
}
