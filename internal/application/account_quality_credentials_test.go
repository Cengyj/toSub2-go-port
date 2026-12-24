package application

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

type credentialQualityFixture struct {
	c       *AccountQualityController
	repo    *inventory.Repository
	current atomic.Pointer[inventory.Repository]
	manager *jobs.Manager
	calls   atomic.Int32
}

func newCredentialQualityFixture(t *testing.T) *credentialQualityFixture {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	f := &credentialQualityFixture{repo: inventory.New(st.Root, protector)}
	f.current.Store(f.repo)
	f.manager = jobs.NewManager(t.Context(), 1, st, nil)
	f.manager.SetCredentialStore(credentials.NewMemoryStore())
	cfg := config.Config{OutputRoot: st.Root}
	f.c, err = NewAccountQualityController(cfg, f.manager, NewObservationSubjects(cfg, f.manager, f.current.Load))
	if err != nil {
		t.Fatal(err)
	}
	f.c.Service.Start(t.Context())
	f.c.StartManualProbes(t.Context())
	enableQualityFixture(t, f.c, nil)
	f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
		return qualitySyntheticResponse(request, true), nil
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := f.c.CloseManualProbes(ctx); err != nil {
			t.Error(err)
		}
		if err := f.c.Service.Close(ctx); err != nil {
			t.Error(err)
		}
		if err := f.manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	return f
}

func (f *credentialQualityFixture) respond(run qualityDoer) {
	f.c.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
		return qualityDoer(func(ctx context.Context, request transport.Request) (*transport.Response, error) {
			f.calls.Add(1)
			return run(ctx, request)
		}), func() {}, nil
	})
}

func (f *credentialQualityFixture) importGrant(t *testing.T, format, workspace, token, batch string, expires time.Time) inventory.Item {
	t.Helper()
	grant := map[string]any{"client_id": protocol.DefaultCodexClientID, "email": "quality-stock@example.invalid", "chatgpt_user_id": "quality-owner", "chatgpt_account_id": workspace, "access_token": token, "refresh_token": "synthetic-refresh-" + token}
	var document map[string]any
	if format == "cpa" {
		document = map[string]any{"type": "codex", "client_id": protocol.DefaultCodexClientID, "email": grant["email"], "chatgpt_user_id": grant["chatgpt_user_id"], "account_id": workspace, "access_token": token, "refresh_token": grant["refresh_token"], "expired": expires.Format(time.RFC3339)}
	} else {
		grant["expires_at"] = expires.Format(time.RFC3339)
		document = map[string]any{"platform": "openai", "type": "oauth", "credentials": grant}
	}
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := f.repo.Import(t.Context(), batch, []inventory.File{{Name: "credential.json", Data: raw}})
	if err != nil || len(receipt.Results) != 1 || receipt.Results[0].Status != "saved" {
		t.Fatalf("inventory fixture import: %+v %v", receipt, err)
	}
	item, err := f.repo.Get(t.Context(), receipt.Results[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func (f *credentialQualityFixture) score(t *testing.T, item inventory.Item) accountquality.Snapshot {
	t.Helper()
	id := CredentialSubjectID(item.ID)
	receipt, err := f.c.Service.RefreshWithAuthorizations(t.Context(), []string{id}, false, nil, map[string]string{id: inventory.QueryRevision(item)})
	if err != nil || len(receipt.Accepted) != 1 || receipt.Accepted[0] != id {
		t.Fatalf("typed quality request admission: %+v %v", receipt, err)
	}
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		queued, active := f.c.Service.Activity()
		if queued+active == 0 {
			rows, _, err := f.c.SnapshotsChecked([]string{id})
			if err != nil || rows[id].LastResult == nil {
				t.Fatalf("typed score failed: %+v %v", rows[id], err)
			}
			return rows[id]
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("typed score did not finish")
		}
	}
}

func waitCredentialManual(t *testing.T, c *AccountQualityController) {
	t.Helper()
	c.manual.mu.Lock()
	done := c.manual.done
	c.manual.mu.Unlock()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("typed manual request did not finish")
	}
}

func TestCredentialQualityReadOnlyModelScoreAndManual(t *testing.T) {
	for _, format := range []string{"sub2api", "cpa"} {
		t.Run(format, func(t *testing.T) {
			f := newCredentialQualityFixture(t)
			item := f.importGrant(t, format, "quality-workspace", "synthetic-stock-access", "initial", time.Now().Add(time.Hour))
			changes, err := f.repo.Activate(t.Context(), []inventory.Selection{{ID: item.ID, Revision: item.Revision}}, false)
			if err != nil || len(changes) != 1 || changes[0].State != "paused" {
				t.Fatal("pause fixture", changes, err)
			}
			item, _ = f.repo.Get(t.Context(), item.ID)
			before, _ := f.repo.Material(t.Context(), item.ID, item.Generation)
			id, revision := CredentialSubjectID(item.ID), inventory.QueryRevision(item)
			accounts, err := f.c.listAccounts()
			if err != nil || len(accounts) != 1 || accounts[0].Key != id || !accounts[0].CanCheck {
				t.Fatal("paused credential did not remain independently queryable", accounts, err)
			}
			f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
				if request.Headers.Get("Authorization") != "Bearer synthetic-stock-access" || request.Headers.Get("Chatgpt-Account-Id") != item.Workspace || !request.SingleAttempt || request.Headers.Get("Cookie") != "" {
					t.Fatal("model request did not use the saved credential identity")
				}
				if request.Method != http.MethodGet || !strings.Contains(request.URL, "/codex/models?") {
					t.Fatal("model catalog started a different workflow")
				}
				return qualityModelResponse(), nil
			})
			catalog, err := f.c.AccountModelsWithAuthorization(t.Context(), id, revision)
			if err != nil || catalog.AuthorizationRevision != revision || len(catalog.Models) != 1 {
				t.Fatal("credential model catalog", catalog, err)
			}
			f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
				if request.Method != http.MethodPost || request.URL != "https://chatgpt.com/backend-api/codex/responses" || request.Headers.Get("Chatgpt-Account-Id") != item.Workspace {
					t.Fatal("credential score attempted login, refresh, or another workspace")
				}
				return qualitySyntheticResponse(request, true), nil
			})
			score := f.score(t, item)
			if score.AuthorizationRevision != revision || score.ResultAuthorizationRevision != revision || score.Stale {
				t.Fatal("score lost its authorization generation", score)
			}
			f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
				return manualResponse(request, manualAnimation), nil
			})
			started, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "credential-manual-01", modelprobe.PelicanTask, nil, revision)
			if err != nil || started.ID != id || started.AuthorizationRevision != revision {
				t.Fatal("typed manual admission", started, err)
			}
			waitCredentialManual(t, f.c)
			record, err := f.c.ManualProbeChecked(id)
			if err != nil || record.State != "success" || record.HTML != manualAnimation || record.AuthorizationRevision != revision {
				t.Fatal("typed manual result", record, err)
			}
			if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, started.RequestID, modelprobe.PelicanTask, nil, revision); err != nil || f.calls.Load() != 3 {
				t.Fatal("manual receipt replayed a request", err, f.calls.Load())
			}
			afterItem, _ := f.repo.Get(t.Context(), item.ID)
			afterMaterial, _ := f.repo.Material(t.Context(), item.ID, item.Generation)
			rows, _, err := f.c.SnapshotsChecked([]string{id})
			if err != nil || !reflect.DeepEqual(rows[id].LastResult, score.LastResult) || rows[id].HTTPObservation == nil || rows[id].HTTPObservation.Source != "pelican" || !reflect.DeepEqual(item, afterItem) || !reflect.DeepEqual(before, afterMaterial) || len(f.manager.List()) != 0 {
				t.Fatal("credential observations mutated inventory, jobs, or scored evidence", err)
			}
		})
	}
}

func TestCredentialQualitySeparatesWorkspaceCooldownAndHistory(t *testing.T) {
	f := newCredentialQualityFixture(t)
	a := f.importGrant(t, "sub2api", "workspace-a", "synthetic-a", "a", time.Now().Add(time.Hour))
	b := f.importGrant(t, "sub2api", "workspace-b", "synthetic-b", "b", time.Now().Add(time.Hour))
	enableQualityFixture(t, f.c, func(s *accountquality.Settings) { s.CooldownSeconds = 60 })
	first, second := f.score(t, a), f.score(t, b)
	if first.ID == second.ID || first.NextAllowedAt == nil || second.NextAllowedAt == nil || f.calls.Load() != 2 {
		t.Fatal("same-email workspaces shared a score or cooldown")
	}
	accounts, err := f.c.listAccounts()
	if err != nil || len(accounts) != 2 || accounts[0].Key == accounts[1].Key || accounts[0].Key != accounts[0].ID || accounts[1].Key != accounts[1].ID {
		t.Fatal("credential deduplication collapsed workspaces", accounts, err)
	}
}

func TestCredentialQualityGenerationAndMetadataFences(t *testing.T) {
	f := newCredentialQualityFixture(t)
	item := f.importGrant(t, "sub2api", "workspace", "synthetic-g1", "g1", time.Now().Add(time.Hour))
	id, revision := CredentialSubjectID(item.ID), inventory.QueryRevision(item)
	f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
		return manualResponse(request, manualDrawing), nil
	})
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "generation-manual-01", modelprobe.PelicanTask, nil, revision); err != nil {
		t.Fatal(err)
	}
	waitCredentialManual(t, f.c)
	expires := time.Now().Add(48 * time.Hour)
	edited, err := f.repo.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &expires)
	if err != nil || inventory.QueryRevision(edited) != revision || f.c.ManualProbe(id).State != "success" {
		t.Fatal("metadata edit discarded authorization-bound receipt", err)
	}
	removed, err := f.repo.Remove(t.Context(), []inventory.Selection{{ID: edited.ID, Revision: edited.Revision}})
	if err != nil || len(removed) != 1 || removed[0].Code != "LOCAL_REMOVED" {
		t.Fatal("replacement fixture did not remove the prior local material", removed, err)
	}
	replacement := f.importGrant(t, "sub2api", "workspace", "synthetic-g2", "g2", time.Now().Add(time.Hour))
	if replacement.ID != item.ID || replacement.Generation <= item.Generation {
		t.Fatal("replacement fixture did not advance the same credential")
	}
	record := f.c.ManualProbe(id)
	if !record.Stale || record.HTML != "" || record.SVG != "" || record.AuthorizationRevision != revision || record.ErrorCode != "superseded" {
		t.Fatal("old generation was displayed as a current drawing", record)
	}
	currentRevision := inventory.QueryRevision(replacement)
	current, err := f.c.ManualProbeWithAuthorization(id, "", currentRevision)
	if err != nil || current.State != "idle" || current.Stale || current.AuthorizationRevision != currentRevision ||
		current.RequestID != "" || current.HTML != "" || current.SVG != "" || current.NextAllowedAt == nil || record.NextAllowedAt == nil || !current.NextAllowedAt.Equal(*record.NextAllowedAt) {
		t.Fatalf("ordinary read blocked by a completed prior generation: state=%s stale=%t err=%v", current.State, current.Stale, err)
	}
	original, err := f.c.ManualProbeWithAuthorization(id, "generation-manual-01", revision)
	if err != nil || !reflect.DeepEqual(original, record) {
		t.Fatal("ordinary read replaced the original receipt", err)
	}
	if _, err := f.c.ManualProbeWithAuthorization(id, "generation-manual-01", currentRevision); !errors.Is(err, accountquality.ErrSuperseded) {
		t.Fatal("original receipt was rebound to the new generation", err)
	}
	f.current.Store(nil)
	unavailable, err := f.c.ManualProbeWithAuthorization(id, "", currentRevision)
	f.current.Store(f.repo)
	if !errors.Is(err, accountquality.ErrAccountsUnavailable) || !unavailable.Stale || unavailable.HTML != "" || unavailable.SVG != "" {
		t.Fatal("unavailable inventory was mistaken for a new idle generation", err)
	}
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "generation-manual-02", modelprobe.PelicanTask, nil, revision); !errors.Is(err, accountquality.ErrSuperseded) {
		t.Fatal("stale UI intent dispatched against a new credential", err)
	}
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "generation-manual-01", modelprobe.PelicanTask, nil, inventory.QueryRevision(replacement)); !errors.Is(err, accountquality.ErrSuperseded) {
		t.Fatal("old receipt replayed under a new generation", err)
	}
	if _, err := f.c.AccountModelsWithAuthorization(t.Context(), id, revision); err == nil {
		t.Fatal("old model selection queried a new grant")
	}
	if f.calls.Load() != 1 {
		t.Fatal("stale commands reached the network", f.calls.Load())
	}
	canceled, err := f.c.CancelManualProbeWithAuthorization(t.Context(), id, "generation-manual-01", revision)
	if err != nil || !canceled.Stale || canceled.SVG != "" || canceled.HTML != "" {
		t.Fatal("old exact receipt cancellation exposed a stale drawing", canceled, err)
	}
}

func TestCredentialQualityUnavailableInventoryPreservesHistory(t *testing.T) {
	f := newCredentialQualityFixture(t)
	item := f.importGrant(t, "sub2api", "workspace", "synthetic-history", "history", time.Now().Add(time.Hour))
	id := CredentialSubjectID(item.ID)
	before := f.score(t, item)
	f.current.Store(nil)
	rows, _, err := f.c.SnapshotsChecked([]string{id})
	if !errors.Is(err, accountquality.ErrAccountsUnavailable) || rows[id].LastResult == nil || !rows[id].Stale || rows[id].CanCheck || !reflect.DeepEqual(before.LastResult, rows[id].LastResult) {
		t.Fatal("inventory read failure erased or promoted score", rows[id], err)
	}
	if _, err := f.c.AccountModelsWithAuthorization(t.Context(), id, inventory.QueryRevision(item)); err == nil {
		t.Fatal("models used an unavailable inventory")
	}
	f.current.Store(f.repo)
	rows, _, err = f.c.SnapshotsChecked([]string{id})
	if err != nil || rows[id].Stale || !reflect.DeepEqual(before.LastResult, rows[id].LastResult) || f.calls.Load() != 1 {
		t.Fatal("inventory recovery did not retain the original observation", rows[id], err)
	}
}

func TestCredentialQualityRejectsLateResultsAfterInventoryUnavailable(t *testing.T) {
	for _, operation := range []string{"models", "manual"} {
		t.Run(operation, func(t *testing.T) {
			f := newCredentialQualityFixture(t)
			item := f.importGrant(t, "sub2api", "workspace", "synthetic-late", "late", time.Now().Add(time.Hour))
			id, revision := CredentialSubjectID(item.ID), inventory.QueryRevision(item)
			f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
				f.current.Store(nil)
				if operation == "models" {
					return qualityModelResponse(), nil
				}
				return manualResponse(request, manualDrawing), nil
			})
			if operation == "models" {
				_, err := f.c.AccountModelsWithAuthorization(t.Context(), id, revision)
				requireQualityModelsError(t, err, "superseded")
			} else {
				if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "late-manual-01", modelprobe.PelicanTask, nil, revision); err != nil {
					t.Fatal(err)
				}
				waitCredentialManual(t, f.c)
				f.current.Store(f.repo)
				record, err := f.c.ManualProbeChecked(id)
				if err != nil || record.State == "success" || record.HTML != "" || record.SVG != "" || record.ErrorCode != "superseded" {
					t.Fatal("late drawing did not retain the invalidated ownership fence", record, err)
				}
			}
			if f.calls.Load() != 1 || len(f.manager.List()) != 0 {
				t.Fatal("late failure retried or created an account")
			}
		})
	}
}

func TestCredentialQualityHTTP401NeverFallsBack(t *testing.T) {
	f := newCredentialQualityFixture(t)
	item := f.importGrant(t, "sub2api", "workspace", "synthetic-rejected", "rejected", time.Now().Add(time.Hour))
	id := CredentialSubjectID(item.ID)
	f.respond(func(context.Context, transport.Request) (*transport.Response, error) {
		return &transport.Response{StatusCode: http.StatusUnauthorized}, nil
	})
	_, err := f.c.AccountModelsWithAuthorization(t.Context(), id, inventory.QueryRevision(item))
	requireQualityModelsError(t, err, "unauthorized")
	if f.calls.Load() != 1 || len(f.manager.List()) != 0 {
		t.Fatal("401 triggered refresh, login, or another request")
	}
}

func TestCredentialQualityManualOwnsLifecycleThroughTransportCleanup(t *testing.T) {
	f := newCredentialQualityFixture(t)
	item := f.importGrant(t, "sub2api", "workspace", "synthetic-cleanup", "cleanup", time.Now().Add(time.Hour))
	id, revision := CredentialSubjectID(item.ID), inventory.QueryRevision(item)
	closing, releaseClose := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-releaseClose:
		default:
			close(releaseClose)
		}
	}()
	f.c.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
		return qualityDoer(func(_ context.Context, request transport.Request) (*transport.Response, error) {
			return manualResponse(request, manualDrawing), nil
		}), func() { close(closing); <-releaseClose }, nil
	})
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "cleanup-manual-01", modelprobe.PelicanTask, nil, revision); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closing:
	case <-time.After(3 * time.Second):
		t.Fatal("transport did not reach cleanup")
	}
	if f.c.Activity() != 1 || f.c.ManualProbe(id).State != "running" {
		t.Fatal("manual request became idle before cleanup and lease release")
	}
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "cleanup-manual-02", modelprobe.PelicanTask, nil, revision); !errors.Is(err, accountquality.ErrBusy) {
		t.Fatal("new request replaced the pending cleanup lifecycle", err)
	}
	if lease, err := f.repo.AcquireQuery(t.Context(), item.ID, 0, 0); !errors.Is(err, inventory.ErrConflict) {
		if lease != nil {
			lease.Release()
		}
		t.Fatal("transport cleanup released credential ownership early", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := f.c.CloseManualProbes(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shutdown omitted an unfinished manual cleanup", err)
	}
	close(releaseClose)
	waitCredentialManual(t, f.c)
	if f.c.Activity() != 0 || f.c.ManualProbe(id).State != "success" {
		t.Fatal("finished cleanup retained activity or lost validated result")
	}
}

func TestCredentialQualityManualReplayHidesUnavailableSameGeneration(t *testing.T) {
	f := newCredentialQualityFixture(t)
	item := f.importGrant(t, "sub2api", "workspace", "synthetic-replay", "replay", time.Now().Add(time.Hour))
	id, revision := CredentialSubjectID(item.ID), inventory.QueryRevision(item)
	f.respond(func(_ context.Context, request transport.Request) (*transport.Response, error) {
		return manualResponse(request, manualDrawing), nil
	})
	if _, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "unavailable-replay-01", modelprobe.PelicanTask, nil, revision); err != nil {
		t.Fatal(err)
	}
	waitCredentialManual(t, f.c)
	claimed, err := f.repo.ClaimSelected(t.Context(), "cpa", "https://quality-target.example.invalid", 1, 1, "claim-after-manual", inventory.Selection{ID: item.ID, Revision: item.Revision})
	if err != nil || claimed.State != "claimed" || inventory.QueryRevision(claimed) != revision {
		t.Fatal("same-generation claimed fixture failed", claimed.State, err)
	}
	read, err := f.c.ManualProbeChecked(id)
	if err != nil || !read.Stale || read.SVG != "" || read.HTML != "" {
		t.Fatal("read exposed an unavailable grant's drawing", read, err)
	}
	replayed, err := f.c.StartManualProbeWithAuthorization(t.Context(), id, "unavailable-replay-01", modelprobe.PelicanTask, nil, revision)
	if err != nil || !replayed.Stale || replayed.SVG != "" || replayed.HTML != "" || replayed.ErrorCode != "superseded" || f.calls.Load() != 1 {
		t.Fatal("idempotent POST bypassed unavailable-grant display protection", replayed, err, f.calls.Load())
	}
}
