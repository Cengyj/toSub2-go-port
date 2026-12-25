package console

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/transport"
)

const poolSourceMarker = "tosub2-upload-v1-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newPoolAccountSourceFixture(t *testing.T, target string) (*Server, replenish.AccountSourceRequest, *atomic.Int32) {
	t.Helper()
	s := newManualInventoryTestServer(t)
	t.Cleanup(func() { _ = s.jobs.Shutdown(context.Background()) })
	connectSharedMonitors(t, s, "https://sub2-source.example.invalid", "https://cpa-source.example.invalid")
	connection := s.inventoryConnection(target)
	request := replenish.AccountSourceRequest{Target: target, OperationID: "account-source-parent", PolicyRevision: 7,
		ConfigRevision: connection.Revision, BaseURL: connection.BaseURL, Limit: 4}
	// Only parent-policy admission and the upstream OAuth response are fixture
	// boundaries. Job admission, execution, result finalization and child
	// receipts all run through the real manager and private storage.
	s.jobs.SetAutomaticChildGuard(func(ctx context.Context, ref jobs.AutomationRef) (func(), error) {
		if ref != poolAccountRef(request, ref.ChildID) {
			return nil, jobs.ErrAutomaticChildChanged
		}
		return func() {}, ctx.Err()
	})
	calls := new(atomic.Int32)
	s.jobs.SetRunner(func(ctx context.Context, job *jobs.Job, _ func(jobs.JobEvent)) error {
		calls.Add(1)
		if job.Automation.Purpose != jobs.AutomaticPurposeReplenishAccount || job.UploadAfterRelogin || job.UploadAfterTOTP || job.ResetTOTP || job.Input["sub2apiConfig"] != nil || job.Input["cpaConfig"] != nil {
			return errors.New("deferred account login retained a separate automatic action")
		}
		return runPoolSourceAccount(ctx, s, job)
	})
	return s, request, calls
}

func runPoolSourceAccount(ctx context.Context, s *Server, job *jobs.Job) error {
	return runPoolSourceAccountCommit(ctx, s, job, nil)
}

func runPoolSourceAccountCommit(ctx context.Context, s *Server, job *jobs.Job, commit func() error) error {
	if job.Automation.Purpose == jobs.AutomaticPurposeReplenishAccount {
		before, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := s.jobs.BeginReplenishExport(job, before); err != nil {
			return err
		}
	}
	claims, err := json.Marshal(map[string]any{"email": job.Email, "client_id": protocol.DefaultCodexClientID, "aud": protocol.DefaultCodexClientID,
		"exp": time.Now().Add(24 * time.Hour).Unix(), "jti": job.OAuthResultID,
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "synthetic-source-workspace", "chatgpt_user_id": "member-" + job.ID, "chatgpt_plan_type": "plus"}})
	if err != nil {
		return err
	}
	token := "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".synthetic"
	grant := protocol.SavedOAuthGrant{Version: 1, Email: job.Email, AuthorizationMethod: jobs.AuthorizationMethodChatGPT,
		AuthBase: "https://auth.openai.com", ChatGPTBase: "https://chatgpt.com", ClientID: protocol.DefaultCodexClientID, RedirectURI: protocol.DefaultCodexRedirectURI,
		Tokens: protocol.TokenSet{AccessToken: token, IDToken: token, RefreshToken: "synthetic-refresh-" + job.OAuthResultID, ExpiresIn: 86400}}
	grantPath := jobs.OAuthGrantPath(s.cfg.OutputRoot, job)
	if err := protocol.WriteSavedOAuthGrant(grantPath, grant); err != nil {
		return err
	}
	result, err := protocol.FinalizeSavedOAuthGrant(ctx, grant, protocol.FlowOptions{Email: job.Email, AuthorizationMethod: jobs.AuthorizationMethodChatGPT,
		GrantPath: grantPath, OutputPath: filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json"), CommitExport: commit})
	if err != nil {
		return err
	}
	s.jobs.RecordAuthorization(job.ID, true, "synthetic automated login", map[string]bool{"password": true})
	if job.Automation.Purpose == jobs.AutomaticPurposeReplenishAccount {
		return s.jobs.UpdateReplenishResult(job, result.VerifiedExport(), "synthetic issued grant finalized")
	}
	s.jobs.UpdateResult(job.ID, true, "synthetic issued grant finalized")
	return nil
}

func importPoolSourceAccount(t *testing.T, s *Server, id string, input map[string]any) *jobs.Job {
	t.Helper()
	if input == nil {
		input = map[string]any{"password": "synthetic-source-password"}
	}
	job, err := s.jobs.Submit(jobs.Spec{ID: id, Email: id + "@example.test", ImportOnly: true, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func preparePoolSourceAccount(t *testing.T, s *Server, request replenish.AccountSourceRequest, candidate replenish.AccountCandidate, child string) replenish.AccountPreparation {
	t.Helper()
	prepared, err := s.preparePoolAccount(t.Context(), request, candidate, child)
	if err != nil || prepared.ChildID != child || prepared.Settled {
		t.Fatalf("new account preparation was not queued: status=%s err=%v", prepared.Status, err)
	}
	s.jobs.Start()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		prepared, err = s.preparePoolAccount(t.Context(), request, candidate, child)
		if err != nil {
			t.Fatal("same child could not be queried", err)
		}
		if prepared.Settled {
			if !prepared.AuthorizationSaved || prepared.NeedsReview || prepared.AuthorizationID == "" {
				t.Fatalf("child did not durably save the issued authorization: status=%s code=%s", prepared.Status, prepared.Code)
			}
			return prepared
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("real account child did not settle: status=%s code=%s", prepared.Status, prepared.Code)
	return replenish.AccountPreparation{}
}

func poolSourceDelivery(t *testing.T, s *Server, request replenish.AccountSourceRequest, prepared replenish.AccountPreparation, lease *replenish.AccountGrantLease, outcome string) replenish.AccountDelivery {
	t.Helper()
	d, err := s.inventoryConnection(request.Target).Adapter.(inventoryremote.AccountPreparer).PrepareAccount(lease.Account, prepared.ChildID, poolSourceMarker)
	if err != nil {
		t.Fatal("committed real account grant was not dispatchable", err)
	}
	delivery := replenish.AccountDelivery{ParentOperationID: request.OperationID, PolicyRevision: request.PolicyRevision, ConfigRevision: request.ConfigRevision,
		SourceID: prepared.Candidate.SourceID, AccountID: prepared.Candidate.AccountID, JobID: prepared.JobID, OperationID: prepared.ChildID,
		Target: request.Target, Instance: request.BaseURL, Marker: poolSourceMarker, Digest: d.Digest, RemoteID: d.RemoteID,
		Email: d.Email, UserID: d.UserID, WorkspaceID: d.AccountID, Outcome: outcome, Code: "synthetic_" + outcome}
	if outcome == "saved" {
		if delivery.RemoteID == "" {
			delivery.RemoteID = "42"
		}
		delivery.UploadedAt = time.Now().UTC()
	}
	return delivery
}

func TestPoolAccountSourceImportedAccountUsesRealChildAndCommittedGrant(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			s, request, calls := newPoolAccountSourceFixture(t, target)
			job := importPoolSourceAccount(t, s, "new-source", nil)
			if job.LastAuthAutomated || job.ResultSaved || job.Status != jobs.StatusImported || s.accountAutoRepairEligible(t.Context(), job) {
				t.Fatal("fixture was not an untouched import")
			}
			rows, err := s.poolAccountCandidates(t.Context(), request)
			if err != nil || len(rows) != 1 || rows[0].JobID != job.ID || rows[0].OperationAt.IsZero() {
				t.Fatal("new imported account was excluded from replenishment", err)
			}
			prepared := preparePoolSourceAccount(t, s, request, rows[0], "first-child")
			for range 2 {
				repeated, err := s.preparePoolAccount(t.Context(), request, rows[0], prepared.ChildID)
				if err != nil || repeated != prepared || calls.Load() != 1 {
					t.Fatal("same preparation logged in twice or changed its saved result", err)
				}
			}
			lease, err := s.acquirePoolAccount(t.Context(), request, prepared)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			if _, err := s.jobs.ReserveAccountQuery(t.Context(), job.ID); !errors.Is(err, jobs.ErrAccountQueryBusy) {
				t.Fatal("prepared grant did not own the real account", err)
			}
			if err := lease.BeforeSend(t.Context()); !errors.Is(err, jobs.ErrAutomaticChildChanged) {
				t.Fatal("send bypassed the required quality-policy gate", err)
			}
			guard, err := lease.Quality(t.Context(), func() error { return nil })
			if err != nil || guard() != nil || lease.BeforeSend(t.Context()) != nil {
				t.Fatal("valid committed grant could not enter delivery", err)
			}
			delivery := poolSourceDelivery(t, s, request, prepared, lease, "saved")
			if err := lease.Complete(t.Context(), delivery); err != nil {
				t.Fatal("matching durable receipt was rejected", err)
			}
			if err := lease.Complete(t.Context(), delivery); err != nil {
				t.Fatal("same receipt was not idempotent", err)
			}
			lease.Release()
			if err := s.inventory.CheckAutomaticUpload(t.Context(), lease.Account); !errors.Is(err, inventory.ErrGrantOwned) {
				t.Fatal("confirmed same grant could be automatically resent", err)
			}
			stock, err := s.inventory.List(t.Context(), inventory.Query{})
			if err != nil || stock.Total != 0 {
				t.Fatal("account bridge created a fake inventory item", err)
			}
			// There is no parent delivery or project marker in this bridge
			// fixture. Only the confirmed legacy identity is available.
			rows, err = s.poolAccountCandidates(t.Context(), request)
			if err != nil || len(rows) != 0 || calls.Load() != 1 {
				t.Fatal("confirmed identity was still eligible for replenishment", err)
			}
			if err := s.inventory.CheckAutomaticLogin(t.Context(), lease.Account); err != nil {
				t.Fatal("replenishment history blocked a separate repair login", err)
			}
		})
	}
}

func TestPoolAccountSourceCandidatesKeepCredentialOnlyAndManualOnlySeparate(t *testing.T) {
	s, request, _ := newPoolAccountSourceFixture(t, "cpa")
	importPoolSourceAccount(t, s, "password-account", nil)
	importPoolSourceAccount(t, s, "mail-account", map[string]any{"mailApiUrl": "https://mail.example.invalid/code"})
	importPoolSourceAccount(t, s, "manual-only", map[string]any{})
	importManualSub2Credential(t, s, "pure-credential")
	old := importPoolSourceAccount(t, s, "duplicate-old", nil)
	// A queued replacement owns the email even if the older row has a password.
	if _, err := s.jobs.Submit(jobs.Spec{ID: "duplicate-new", Email: old.Email}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.poolAccountCandidates(t.Context(), request)
	if err != nil || len(rows) != 2 {
		t.Fatalf("unexpected candidates: count=%d err=%v", len(rows), err)
	}
	for _, row := range rows {
		if row.JobID != "password-account" && row.JobID != "mail-account" || row.SourceID != "account:"+row.JobID {
			t.Fatal("pure credential, manual-only or older same-email account entered automated login")
		}
	}
}

func replacePoolSourceAccount(t *testing.T, s *Server, email string) {
	t.Helper()
	if _, err := s.jobs.Submit(jobs.Spec{ID: "duplicate-new", Email: email, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
}

func TestPoolAccountSourceRechecksLatestEmail(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		for _, change := range []string{"before-prepare", "before-acquire", "unrelated"} {
			t.Run(target+"/"+change, func(t *testing.T) {
				s, request, calls := newPoolAccountSourceFixture(t, target)
				old := importPoolSourceAccount(t, s, "duplicate-old", nil)
				rows, err := s.poolAccountCandidates(t.Context(), request)
				if err != nil || len(rows) != 1 || rows[0].JobID != old.ID {
					t.Fatal("original candidate missing", err)
				}
				email := old.Email
				if target == "sub2api" {
					email = " " + strings.ToUpper(email) + " "
				}
				if change == "unrelated" {
					email = "other@example.test"
				}
				const child = "original-child"
				if change == "before-prepare" {
					replacePoolSourceAccount(t, s, email)
					p, err := s.preparePoolAccount(t.Context(), request, rows[0], child)
					if !errors.Is(err, replenish.ErrAccountNotStarted) || !errors.Is(err, jobs.ErrAutomaticChildChanged) ||
						p != (replenish.AccountPreparation{}) || calls.Load() != 0 || s.jobs.ActivitySnapshot().Queued != 0 {
						t.Fatal("superseded account entered preparation", err, s.jobs.ActivitySnapshot().Queued)
					}
					if _, err := s.jobs.AutomaticChild(t.Context(), poolAccountRef(request, child)); !errors.Is(err, jobs.ErrAutomaticChildNotFound) {
						t.Fatal("refusal created an admission intent", err)
					}
					return
				}
				p := preparePoolSourceAccount(t, s, request, rows[0], child)
				replacePoolSourceAccount(t, s, email)
				history, err := s.preparePoolAccount(t.Context(), request, rows[0], child)
				if err != nil || history != p || calls.Load() != 1 {
					t.Fatal("re-reading a terminal receipt changed its result or replayed preparation", err)
				}
				lease, err := s.acquirePoolAccount(t.Context(), request, p)
				if lease != nil {
					lease.Release()
				}
				if change == "before-acquire" {
					if !errors.Is(err, jobs.ErrAutomaticChildChanged) || lease != nil {
						t.Fatal("a historical grant authorized another delivery", err)
					}
				} else if err != nil || lease == nil {
					t.Fatal("unrelated import blocked a current account", err)
				}
				if !s.jobs.ActivitySnapshot().Drained || calls.Load() != 1 {
					t.Fatal("ownership check leaked a reservation or started extra work")
				}
			})
		}
	}
}

func TestPoolAccountSourceUnknownAndMismatchedReceiptBlockNextLogin(t *testing.T) {
	for _, outcome := range []string{"unknown", "release", "wrong-child", "wrong-digest", "wrong-remote"} {
		t.Run(outcome, func(t *testing.T) {
			s, request, calls := newPoolAccountSourceFixture(t, "cpa")
			job := importPoolSourceAccount(t, s, "unknown-source", nil)
			prepared := preparePoolSourceAccount(t, s, request, accountSourceCandidate(job), "unknown-child")
			lease, err := s.acquirePoolAccount(t.Context(), request, prepared)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			if _, err := lease.Quality(t.Context(), nil); err != nil || lease.BeforeSend(t.Context()) != nil {
				t.Fatal("could not start fixture delivery", err)
			}
			delivery := poolSourceDelivery(t, s, request, prepared, lease, "unknown")
			switch outcome {
			case "release":
				lease.Release()
			case "wrong-child", "wrong-digest":
				if outcome == "wrong-child" {
					delivery.OperationID = "another-child"
				} else {
					delivery.Digest = strings.Repeat("a", 64)
				}
				delivery.Outcome = "rejected"
				if err := lease.Complete(t.Context(), delivery); !errors.Is(err, jobs.ErrAutomaticChildChanged) {
					t.Fatal("mismatched receipt released another operation's ownership", err)
				}
			case "wrong-remote":
				delivery = poolSourceDelivery(t, s, request, prepared, lease, "saved")
				delivery.RemoteID = "different-file.json"
				if err := lease.Complete(t.Context(), delivery); !errors.Is(err, jobs.ErrAutomaticChildChanged) {
					t.Fatal("a receipt for another CPA file settled this grant", err)
				}
			default:
				if err := lease.Complete(t.Context(), delivery); err != nil {
					t.Fatal(err)
				}
			}
			lease.Release()
			rows, err := s.poolAccountCandidates(t.Context(), request)
			if err != nil || len(rows) != 0 || calls.Load() != 1 {
				t.Fatal("unknown transfer allowed another account login", err)
			}
			current, _ := s.jobs.Get(job.ID)
			if _, err := s.preparePoolAccount(t.Context(), request, accountSourceCandidate(current), "another-child"); err == nil || calls.Load() != 1 {
				t.Fatal("direct preparation bypassed the unresolved transfer")
			}
		})
	}
}

func TestPoolAccountSourceFinalGateBindsGrantPolicyAndConnection(t *testing.T) {
	for _, change := range []string{"grant", "quality", "connection", "operation", "newer-owner"} {
		t.Run(change, func(t *testing.T) {
			s, request, _ := newPoolAccountSourceFixture(t, "cpa")
			job := importPoolSourceAccount(t, s, "stale-source", nil)
			prepared := preparePoolSourceAccount(t, s, request, accountSourceCandidate(job), "stale-child")
			lease, err := s.acquirePoolAccount(t.Context(), request, prepared)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			if _, err := lease.Quality(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "grant":
				lease.Account["credentials"].(map[string]any)["access_token"] = "synthetic-replaced-token"
			case "quality":
				settings, _ := s.quality.Service.Settings()
				settings.Model = "synthetic-new-model"
				if _, err := s.quality.Service.Update(t.Context(), settings); err != nil {
					t.Fatal(err)
				}
			case "connection":
				connectSharedMonitors(t, s, "https://sub2-source.example.invalid", "https://changed-cpa.example.invalid")
			case "operation":
				if _, err := s.jobs.QueueOperation(job.ID, "relogin", map[string]any{"uploadAfterRelogin": false}); err != nil {
					t.Fatal(err)
				}
			case "newer-owner":
				replacePoolSourceAccount(t, s, job.Email)
			}
			if err := lease.BeforeSend(t.Context()); err == nil {
				t.Fatal("changed authorization, operation or saved policy entered delivery")
			}
		})
	}
}

func TestPoolAccountSourceReusesScoredQualityGate(t *testing.T) {
	s, request, _ := newPoolAccountSourceFixture(t, "sub2api")
	s.StartAccountQuality(t.Context())
	job := importPoolSourceAccount(t, s, "quality-source", nil)
	prepared := preparePoolSourceAccount(t, s, request, accountSourceCandidate(job), "quality-child")
	settings, err := s.quality.Service.Settings()
	if err != nil {
		t.Fatal(err)
	}
	settings.Enabled, settings.BeforeUpload, settings.Model = true, true, "synthetic-model"
	settings.CooldownSeconds = 0
	if _, err := s.quality.Service.Update(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	var probes atomic.Int32
	s.quality.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
		return qualityCredentialAPIDoer(func(_ context.Context, request transport.Request) (*transport.Response, error) {
			probes.Add(1)
			if request.Method != http.MethodPost || !strings.Contains(request.URL, "/responses") {
				return nil, errors.New("quality probe used an unexpected endpoint")
			}
			body := `{"type":"response.completed","response":{"id":"synthetic-quality","object":"response","status":"completed","model":"synthetic-model","output":[{"id":"synthetic-message","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"21"}]}]}}`
			return &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: []byte("data: " + body + "\n\n")}, nil
		}), func() {}, nil
	})
	lease, err := s.acquirePoolAccount(t.Context(), request, prepared)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	guard, err := lease.Quality(t.Context(), nil)
	if err != nil || guard() != nil || probes.Load() != 1 {
		rows, _ := s.quality.Service.Snapshots([]string{job.ID})
		t.Fatalf("real account scored quality gate was not reused: probes=%d attempt=%+v err=%v", probes.Load(), rows[job.ID].LastAttempt, err)
	}
	rows, _ := s.quality.Service.Snapshots([]string{job.ID})
	if rows[job.ID].LastAttempt.Status != "success" {
		t.Fatal("quality result did not reach the existing account history")
	}
	settings, _ = s.quality.Service.Settings()
	settings.Enabled = false
	if _, err := s.quality.Service.Update(t.Context(), settings); err != nil {
		t.Fatal(err)
	}
	if err := guard(); !errors.Is(err, accountquality.ErrSuperseded) {
		t.Fatal("old scored decision survived a changed quality policy", err)
	}
}

func TestPoolAccountSourceConcurrentSendAndReceiptAreSingleUse(t *testing.T) {
	s, request, _ := newPoolAccountSourceFixture(t, "cpa")
	job := importPoolSourceAccount(t, s, "concurrent-source", nil)
	prepared := preparePoolSourceAccount(t, s, request, accountSourceCandidate(job), "concurrent-child")
	lease, err := s.acquirePoolAccount(t.Context(), request, prepared)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if _, err := lease.Quality(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	var sends atomic.Int32
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			if err := lease.BeforeSend(t.Context()); err == nil {
				sends.Add(1)
			} else if !errors.Is(err, jobs.ErrAutomaticChildChanged) {
				t.Error("unexpected concurrent send admission", err)
			}
		})
	}
	workers.Wait()
	if sends.Load() != 1 {
		t.Fatal("concurrent calls admitted multiple physical sends", sends.Load())
	}
	delivery := poolSourceDelivery(t, s, request, prepared, lease, "saved")
	for range 8 {
		workers.Go(func() {
			if err := lease.Complete(t.Context(), delivery); err != nil {
				t.Error("concurrent identical receipt did not settle idempotently", err)
			}
		})
	}
	workers.Wait()
	lease.Release()
	if err := s.inventory.CheckAutomaticUpload(t.Context(), lease.Account); !errors.Is(err, inventory.ErrGrantOwned) {
		t.Fatal("concurrent receipt settlement lost the grant fence", err)
	}
}

func TestPoolAccountSourceInspectCannotAdmitMissingOrPausedChild(t *testing.T) {
	s, request, calls := newPoolAccountSourceFixture(t, "cpa")
	job := importPoolSourceAccount(t, s, "inspect-source", nil)
	prepared := replenish.AccountPreparation{Candidate: accountSourceCandidate(job), ChildID: "inspect-child", JobID: job.ID}
	if _, err := s.inspectPoolAccount(t.Context(), request, prepared); !errors.Is(err, jobs.ErrAutomaticChildNotFound) || calls.Load() != 0 {
		t.Fatal("inspect created a missing child or invented terminal evidence", err)
	}
	if inactive, err := s.inactivePoolAccount(t.Context(), request, prepared); err != nil || !inactive {
		t.Fatal("missing child no-live proof could not be read", err)
	}
	queued, err := s.preparePoolAccount(t.Context(), request, prepared.Candidate, prepared.ChildID)
	if err != nil || queued.ExecutionDone || queued.Settled {
		t.Fatal("queued child was considered settled", err)
	}
	connectSharedMonitors(t, s, "https://sub2-source.example.invalid", "https://changed-cpa.example.invalid")
	observed, err := s.inspectPoolAccount(t.Context(), request, prepared)
	if err != nil || observed.Status != jobs.StatusQueued || observed.ExecutionDone || observed.Settled || calls.Load() != 0 {
		t.Fatal("local inspect depended on a live target or changed the queued child", err)
	}
	if inactive, err := s.inactivePoolAccount(t.Context(), request, prepared); err != nil || inactive {
		t.Fatal("queued child was considered physically inactive", err)
	}
}

func TestPoolAccountSourceReceiptSurvivesSwitchAndRequestCancellation(t *testing.T) {
	for _, outcome := range []string{"saved", "rejected"} {
		t.Run(outcome, func(t *testing.T) {
			s, request, _ := newPoolAccountSourceFixture(t, "cpa")
			job := importPoolSourceAccount(t, s, "receipt-source", nil)
			prepared := preparePoolSourceAccount(t, s, request, accountSourceCandidate(job), "receipt-child")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lease, err := s.acquirePoolAccount(ctx, request, prepared)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			if _, err := lease.Quality(ctx, nil); err != nil || lease.BeforeSend(ctx) != nil {
				t.Fatal("fixture transfer did not enter send", err)
			}
			delivery := poolSourceDelivery(t, s, request, prepared, lease, outcome)
			connectSharedMonitors(t, s, "https://sub2-source.example.invalid", "https://changed-cpa.example.invalid")
			cancel()
			if err := lease.Complete(ctx, delivery); err != nil {
				t.Fatal("observed network outcome was discarded by a later switch/cancel", err)
			}
			lease.Release()
			err = s.inventory.CheckAutomaticUpload(t.Context(), lease.Account)
			if outcome == "saved" && !errors.Is(err, inventory.ErrGrantOwned) || outcome == "rejected" && err != nil {
				t.Fatal("retained receipt did not preserve its ownership outcome", err)
			}
		})
	}
}

func TestPoolAccountSourceManualExecuteWhileMonitorDisabledAndPreviewNeverLogsIn(t *testing.T) {
	for _, scenario := range []string{"sub2api", "cpa", "concurrent-save", "denied-before-queue", "maintenance", "canceled-before-prepare", "replaced-before-queue", "replaced-before-delivery"} {
		t.Run(scenario, func(t *testing.T) {
			target := "sub2api"
			if scenario == "cpa" {
				target = scenario
			}
			s, _, logins := newPoolAccountSourceFixture(t, target)
			var writes atomic.Int32
			var remoteMu sync.Mutex
			var savedFile map[string]any
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				remoteMu.Lock()
				defer remoteMu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					writeScopedList(w)
				case "GET /v8/management/credentials":
					_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC(), "files": []any{}})
				case "GET /v8/management/credentials/download":
					if savedFile == nil {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"error":"file not found"}`))
					} else {
						_ = json.NewEncoder(w).Encode(savedFile)
					}
				case "POST /api/v1/admin/accounts/import/codex-session", "POST /v8/management/credentials":
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					marker, _ := body["note"].(string)
					if target == "sub2api" {
						marker, _ = body["notes"].(string)
						if body["update_existing"] != false {
							t.Error("automatic account source attempted an update")
						}
					}
					if !inventory.ValidProjectMarker(marker) {
						t.Error("real account bridge lost its independent project marker")
					}
					savedFile = body
					writes.Add(1)
					if target == "sub2api" {
						writeScopedReceipt(w, "created", 42)
					} else {
						_, _ = w.Write([]byte(`{"status":"ok"}`))
					}
				default:
					t.Error("unexpected isolated management request", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer remote.Close()
			connectSharedMonitors(t, s, remote.URL, remote.URL)
			s.poolMonitorGate.Store(&poolMonitorGate{})
			s.initializePoolMonitor()
			body := pipelinePoolPolicyBody(t, s, target, false)
			policy := body["inventoryPolicy"].(replenish.Policy)
			policy.Enabled, policy.CountEnabled, policy.QuotaEnabled, policy.CleanupEnabled = true, true, false, false
			policy.SourcePreference, policy.TargetCount, policy.RoundLimit, policy.TotalLimit, policy.CooldownMinutes = replenish.AccountsFirst, 1, 1, 3, 0
			body["inventoryPolicy"] = policy
			applyPoolV3(t, s, body)
			// Exercise the production parent/child guard, including its manual
			// intent exception while the automatic monitor switch is off.
			guard := s.guardPoolPipelineChild
			wantStop := ""
			switch scenario {
			case "concurrent-save":
				var first atomic.Bool
				guard = func(ctx context.Context, ref jobs.AutomationRef) (func(), error) {
					if first.CompareAndSwap(false, true) {
						// A save can take the policy lock, then lose the
						// target lock to this run. Neither policy changes.
						writer, err := s.holdPoolConnectionWriter()
						if err != nil {
							t.Fatal(err)
						}
						defer writer()
						release, err := s.replenish.TryHoldControlUpdate(ctx)
						if release != nil {
							release()
						}
						if !errors.Is(err, replenish.ErrBusy) {
							t.Fatal("save crossed the running target", err)
						}
					}
					return s.guardPoolPipelineChild(ctx, ref)
				}
			case "denied-before-queue":
				wantStop = "account_guard_blocked"
				guard = func(context.Context, jobs.AutomationRef) (func(), error) {
					return nil, jobs.ErrAutomaticChildChanged
				}
			case "maintenance":
				wantStop = "paused"
				guard = func(context.Context, jobs.AutomationRef) (func(), error) {
					return nil, maintenance.ErrPaused
				}
			}
			s.jobs.SetAutomaticChildGuard(guard)
			job := importPoolSourceAccount(t, s, "manual-execute-source", nil)
			policy, err := s.replenish.ExportPolicy(target)
			if err != nil || s.poolMonitor.Enabled {
				t.Fatal("isolated policy fixture did not disable monitoring", err)
			}
			connection := s.inventoryConnection(target)
			preview, err := s.replenish.Act(t.Context(), target, "preview", "account-preview", policy.Revision, connection.Revision)
			if err != nil || logins.Load() != 0 || writes.Load() != 0 || len(preview.AccountAttempts) != 0 {
				t.Fatal("read-only preview started account preparation", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			service := s.replenish
			if scenario == "canceled-before-prepare" || scenario == "replaced-before-queue" {
				wantStop = "paused"
				if scenario == "replaced-before-queue" {
					wantStop = "account_guard_blocked"
				}
				hooks := s.accountSourceHooks()
				hooks.Prepare = func(c context.Context, req replenish.AccountSourceRequest, a replenish.AccountCandidate, id string) (replenish.AccountPreparation, error) {
					if scenario == "replaced-before-queue" {
						replacePoolSourceAccount(t, s, a.Email)
					} else {
						cancel() // after the parent's final check, before Queue
					}
					return s.preparePoolAccount(c, req, a, id)
				}
				service, err = replenish.New(s.cfg.OutputRoot, s.inventory, replenish.Dependencies{
					Connection: s.inventoryConnection, AccountSource: hooks, UnifiedPolicy: s.unifiedInventoryPolicy, UnifiedTarget: s.unifiedInventoryTarget,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer service.Close(t.Context())
			}
			run, err := service.Act(ctx, target, "execute", "manual-account-parent", policy.Revision, connection.Revision)
			if wantStop != "" {
				indexed, indexErr := service.HasAccountWait(target, run.OperationID)
				if err != nil || indexErr != nil || indexed || !run.Settled() || run.Code != wantStop ||
					len(run.AccountAttempts) != 0 || logins.Load() != 0 || writes.Load() != 0 || s.jobs.ActivitySnapshot().Queued != 0 {
					t.Fatal("definite refusal left an orphan wait or issued work", run.Code, err, indexErr)
				}
				return
			}
			if err != nil || run.Code != "waiting_account" || len(run.AccountAttempts) != 1 || writes.Load() != 0 {
				t.Fatalf("manual execution did not admit real account while monitor was off: code=%s err=%v", run.Code, err)
			}
			s.jobs.Start()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				state, err := s.jobs.AutomaticChild(t.Context(), jobs.AutomationRef{CycleID: run.OperationID, ChildID: run.AccountAttempts[0].ChildID,
					Purpose: jobs.AutomaticPurposeReplenishAccount, Target: target, ConfigRevision: run.ConfigRevision, PolicyRevision: run.PolicyRevision})
				if err != nil {
					t.Fatal(err)
				}
				if state.Settled {
					if scenario == "replaced-before-delivery" {
						replacePoolSourceAccount(t, s, job.Email)
					}
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			run, err = s.replenish.Continue(t.Context(), target, run.OperationID)
			if scenario == "replaced-before-delivery" {
				if err != nil || !run.Settled() || run.Dispatched != 0 || run.Accepted != 0 || writes.Load() != 0 || logins.Load() != 1 ||
					len(run.AccountAttempts) != 1 || run.AccountAttempts[0].Delivery.Outcome != "not_sent" ||
					run.AccountAttempts[0].Delivery.Code != "identity_conflict" || run.AccountAttempts[0].TransferPending {
					t.Fatal("newer same-email record did not block old delivery", run.Code, run.Dispatched, writes.Load(), err)
				}
				saved, err := service.RunReceipt(t.Context(), target, run.OperationID)
				if err != nil || len(saved.AccountAttempts) != 1 || saved.AccountAttempts[0].Delivery != run.AccountAttempts[0].Delivery {
					t.Fatal("identity conflict did not survive receipt readback", err)
				}
				return
			}
			if err != nil || run.Accepted != 1 || run.Dispatched != 1 || writes.Load() != 1 || logins.Load() != 1 || len(run.AccountAttempts) != 1 || run.AccountAttempts[0].JobID != job.ID {
				t.Fatalf("real parent/child/adapter bridge did not complete one delivery: code=%s sent=%d accepted=%d writes=%d logins=%d err=%v", run.Code, run.Dispatched, run.Accepted, writes.Load(), logins.Load(), err)
			}
			if run.AccountAttempts[0].TransferPending || run.AccountAttempts[0].Delivery.Outcome != "saved" {
				t.Fatal("remote receipt did not settle local transfer ownership")
			}
		})
	}
}
