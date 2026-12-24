package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

func TestExplicitRecoveryUsesOriginalRunResponseBeforeUnknownFallback(t *testing.T) {
	for _, priorState := range []string{"intent", "unknown"} {
		for _, action := range []string{"manual-upload", "execute"} {
			for _, outcome := range []string{"saved", "rejected"} {
				t.Run(action+"/"+outcome+"/"+priorState, func(t *testing.T) {
					x := setup(t)
					stock := x.add(t, 1, true)[0]
					namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
					if err != nil {
						t.Fatal(err)
					}
					held := make(chan func() error, 1)
					var creates, reads, deletes atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
						switch request.Method + " " + request.URL.Path {
						case "GET /api/v1/admin/accounts":
							reads.Add(1)
							_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 0, "items": []any{}}})
						case "POST /api/v1/admin/accounts/import/codex-session":
							creates.Add(1)
							item, getErr := x.repo.Get(t.Context(), stock.ID)
							if getErr != nil || item.State != "dispatching" {
								t.Error("missing dispatch intent", item.State, getErr)
								w.WriteHeader(http.StatusInternalServerError)
								return
							}
							release, lockErr := accountlock.Acquire("https://credential-inventory.invalid", namespace+"/receipt/"+item.ID+"/"+item.OperationID)
							if lockErr != nil {
								t.Error(lockErr)
								w.WriteHeader(http.StatusInternalServerError)
								return
							}
							held <- release
							if outcome == "rejected" {
								w.WriteHeader(http.StatusForbidden)
								return
							}
							_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0,
								"items": []any{map[string]any{"index": 1, "action": "created", "account_id": 73}}}})
						default:
							if request.Method == http.MethodDelete {
								deletes.Add(1)
							}
							t.Errorf("unexpected request %s %s", request.Method, request.URL.Path)
							w.WriteHeader(http.StatusNotFound)
						}
					}))
					defer server.Close()
					x.c.BaseURL = server.URL
					x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
					if err != nil {
						t.Fatal(err)
					}
					p := DefaultPolicy()
					p.Enabled, p.TargetCount, p.ConfigRevision = true, 1, x.c.Revision
					p, err = x.svc.Save(t.Context(), "sub2api", p)
					if err != nil {
						t.Fatal(err)
					}
					operation := newID()
					selected := selections(stock)
					act := func(service *Service) (Run, error) {
						if action == "manual-upload" {
							return service.ManualUpload(t.Context(), "sub2api", operation, p.Revision, x.c.Revision, selected)
						}
						return service.Act(t.Context(), "sub2api", action, operation, p.Revision, x.c.Revision)
					}
					run, err := act(x.svc)
					if action == "manual-upload" && err != nil || action == "execute" && !errors.Is(err, ErrStorage) ||
						len(run.Results) != 1 || run.Results[0].Outcome != outcome || creates.Load() != 1 {
						t.Fatal("original response was not preserved", run, creates.Load(), err)
					}
					var release func() error
					select {
					case release = <-held:
					default:
						t.Fatal("receipt publication was not blocked")
					}
					defer func() {
						if release != nil {
							_ = release()
						}
					}()
					if err := release(); err != nil {
						t.Fatal(err)
					}
					release = nil
					beforeReads := reads.Load()
					if err := x.svc.Close(t.Context()); err != nil {
						t.Fatal(err)
					}
					peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
					if err != nil {
						t.Fatal(err)
					}
					defer peer.Close(context.Background())
					intent, err := x.repo.Get(t.Context(), stock.ID)
					if err != nil || intent.State != "dispatching" {
						t.Fatal("missing unsettled intent", intent.State, err)
					}
					if outcome == "saved" {
						original, err := peer.loadRun("sub2api", operation)
						if err != nil {
							t.Fatal(err)
						}
						for _, mismatch := range []struct {
							name string
							edit func(*Run)
						}{
							{"material generation", func(r *Run) { r.Claims[0].Generation++ }},
							{"claim operation", func(r *Run) { r.Claims[0].OperationID = newID() }},
							{"response operation", func(r *Run) { r.Results[0].OperationID = newID() }},
							{"policy version", func(r *Run) { r.PolicyRevision++ }},
							{"connection version", func(r *Run) { r.ConfigRevision = "fff002" }},
							{"unresolved outcome", func(r *Run) { r.Results[0].Outcome = "unknown" }},
							{"different action", func(r *Run) { r.Action = "observe" }},
						} {
							wrong := original
							wrong.Claims, wrong.Results = slices.Clone(original.Claims), slices.Clone(original.Results)
							mismatch.edit(&wrong)
							if err := commit(t.Context(), peer.runPath("sub2api", operation), wrong); err != nil {
								t.Fatal(err)
							}
							_, err := peer.recoverRunResponse(t.Context(), intent)
							current, readErr := x.repo.Get(t.Context(), intent.ID)
							if !errors.Is(err, inventory.ErrNotFound) || readErr != nil || current.Revision != intent.Revision {
								t.Fatal("mismatched original response changed the current material", mismatch.name, current.State, err, readErr)
							}
						}
						if err := commit(t.Context(), peer.runPath("sub2api", operation), original); err != nil {
							t.Fatal(err)
						}
					}
					if priorState == "unknown" {
						intent, err = x.repo.Transition(t.Context(), intent.ID, intent.OperationID, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"})
						if err != nil {
							t.Fatal(err)
						}
					}
					original, err := peer.loadRun("sub2api", operation)
					if err != nil {
						t.Fatal(err)
					}
					for _, reason := range []string{"upload_result_unknown", "local_commit_pending", "remote_accepted"} {
						wrong := original
						wrong.Results = slices.Clone(original.Results)
						wrong.Results[0].Outcome, wrong.Results[0].Code = "rejected", reason
						if err := commit(t.Context(), peer.runPath("sub2api", operation), wrong); err != nil {
							t.Fatal(err)
						}
						_, err := peer.recoverRunResponse(t.Context(), intent)
						current, readErr := x.repo.Get(t.Context(), intent.ID)
						if !errors.Is(err, inventory.ErrInvalid) || readErr != nil || current.Revision != intent.Revision {
							t.Fatal("contradictory upload response released its intent", reason, current.State, err, readErr)
						}
					}
					if err := commit(t.Context(), peer.runPath("sub2api", operation), original); err != nil {
						t.Fatal(err)
					}
					recovered, err := peer.Recover(t.Context(), intent)
					wantState, wantCode := "accepted", "remote_accepted"
					if outcome == "rejected" {
						wantState, wantCode = "available", "management_forbidden"
					}
					if err != nil || recovered.State != wantState || recovered.Code != wantCode || outcome == "saved" && recovered.RemoteID != "73" ||
						creates.Load() != 1 || deletes.Load() != 0 || reads.Load() != beforeReads {
						t.Fatalf("known %s response became unknown during explicit local recovery: state=%s code=%s creates=%d deletes=%d reads=%d→%d err=%v",
							outcome, recovered.State, recovered.Code, creates.Load(), deletes.Load(), beforeReads, reads.Load(), err)
					}
					for range 2 {
						replay, err := act(peer)
						if err != nil || replay.FinishedAt.IsZero() || len(replay.Results) != 1 || replay.Results[0].Outcome != outcome ||
							creates.Load() != 1 || deletes.Load() != 0 || reads.Load() != beforeReads {
							t.Fatal("original operation replay changed its receipt or repeated remote work", replay, err)
						}
					}
				})
			}
		}
	}
}

type cleanupPreSendFailure struct {
	remote.Adapter
	afterIntent func() error
}

func (a cleanupPreSendFailure) Delete(ctx context.Context, row remote.Record) error {
	return a.Adapter.Delete(remote.WithBeforeSend(ctx, func() error {
		if err := remote.CheckBeforeSend(ctx); err != nil {
			return err
		}
		return a.afterIntent()
	}), row)
}

func TestExplicitCPACleanupRecoveryUsesOriginalRunResponse(t *testing.T) {
	for _, priorState := range []string{"intent", "unknown"} {
		for _, action := range []string{"cleanup", "auto-maintain"} {
			for _, outcome := range []string{"deleted", "rejected", "not_sent"} {
				t.Run(action+"/"+outcome+"/"+priorState, func(t *testing.T) {
					x := setup(t)
					stock := x.add(t, 1, true)[0]
					namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
					if err != nil {
						t.Fatal(err)
					}
					var mu sync.Mutex
					var name string
					var file map[string]any
					var unhealthy atomic.Bool
					var creates, deletes, reads atomic.Int32
					held := make(chan func() error, 1)
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
						mu.Lock()
						defer mu.Unlock()
						reply := func(value any) { _ = json.NewEncoder(w).Encode(value) }
						switch request.Method + " " + request.URL.Path {
						case "GET /v8/management/credentials":
							reads.Add(1)
							rows := []map[string]any{}
							if file != nil {
								rows = append(rows, map[string]any{"name": name, "note": file["note"], "id": "fixture-runtime", "auth_index": "fixture-index",
									"type": "codex", "provider": "codex", "account_type": "oauth", "status": "active", "disabled": false, "unavailable": false, "runtime_only": false, "source": "file",
									"email": file["email"], "id_token": map[string]any{"chatgpt_account_id": file["account_id"]}})
							}
							reply(map[string]any{"page": 1, "page_size": 100, "total": len(rows), "has_more": false, "observed_at": time.Now().UTC(), "files": rows})
						case "GET /v8/management/credentials/download":
							reads.Add(1)
							if file == nil || request.URL.Query().Get("name") != name {
								w.WriteHeader(http.StatusNotFound)
								reply(map[string]string{"error": "file not found"})
							} else {
								reply(file)
							}
						case "POST /v8/management/requests/api-call":
							reads.Add(1)
							status := http.StatusOK
							if unhealthy.Load() {
								status = http.StatusUnauthorized
							}
							body, _ := json.Marshal(map[string]any{"user_id": file["chatgpt_user_id"], "account_id": file["account_id"], "email": file["email"], "plan_type": "plus",
								"rate_limit": map[string]any{"allowed": true, "limit_reached": false,
									"primary_window":   map[string]any{"limit_window_seconds": 18000, "used_percent": 20},
									"secondary_window": map[string]any{"limit_window_seconds": 604800, "used_percent": 80}}})
							reply(map[string]any{"status_code": status, "body": string(body), "header": http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}}})
						case "POST /v8/management/credentials":
							creates.Add(1)
							name = request.URL.Query().Get("name")
							if err := json.NewDecoder(request.Body).Decode(&file); err != nil {
								t.Error(err)
							}
							reply(map[string]string{"status": "ok"})
						case "DELETE /v8/management/credentials":
							deletes.Add(1)
							item, err := x.repo.Get(t.Context(), stock.ID)
							if err != nil || item.State != "deleting" {
								t.Error("missing cleanup intent", item.State, err)
								w.WriteHeader(http.StatusInternalServerError)
								return
							}
							key := "/receipt/" + item.ID + "/" + item.OperationID
							if outcome == "rejected" {
								key = "/item/" + item.ID
							}
							release, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+key)
							if err != nil {
								t.Error(err)
								w.WriteHeader(http.StatusInternalServerError)
								return
							}
							held <- release
							if outcome == "rejected" {
								w.WriteHeader(http.StatusForbidden)
								return
							}
							file = nil
							reply(map[string]string{"status": "ok"})
						default:
							t.Errorf("unexpected request %s %s", request.Method, request.URL.Path)
							w.WriteHeader(http.StatusNotFound)
						}
					}))
					defer server.Close()
					x.c.BaseURL = server.URL
					x.c.Adapter, err = remote.NewCPA(cpa.Config{BaseURL: server.URL, APIKey: "synthetic-cpa-key"})
					if err != nil {
						t.Fatal(err)
					}
					upload := x.manual(t, "cpa", newID(), selections(stock))
					prior, err := x.repo.Get(t.Context(), stock.ID)
					if err != nil || upload.Accepted != 1 || prior.State != "accepted" && prior.State != "verified" || creates.Load() != 1 {
						t.Fatal("could not establish original owned upload", upload, prior.State, err)
					}
					x.p.Enabled, x.p.CleanupEnabled, x.p.CPACleanupMode = false, true, CPACleanupUpstream
					x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
					if err != nil {
						t.Fatal(err)
					}
					wantDeletes := int32(1)
					if outcome == "not_sent" {
						wantDeletes = 0
						x.c.Adapter = cleanupPreSendFailure{Adapter: x.c.Adapter, afterIntent: func() error {
							release, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+"/item/"+stock.ID)
							if err != nil {
								return err
							}
							held <- release
							return ErrStorage
						}}
					}
					unhealthy.Store(true)
					operation := newID()
					run, err := x.svc.Act(t.Context(), "cpa", action, operation, x.p.Revision, x.c.Revision)
					if err != nil || run.Code != "local_commit_pending" || len(run.CleanupResults) != 1 ||
						run.CleanupResults[0].Outcome != outcome || deletes.Load() != wantDeletes ||
						outcome == "not_sent" && run.CleanupResults[0].Code != "local_commit_pending" {
						var saved storedObservation
						_ = read(x.svc.path("cpa", "observation"), &saved)
						t.Fatal("original cleanup response was not preserved", run.Code, run.CleanupResults, saved.Summary.Records, deletes.Load(), err)
					}
					var release func() error
					select {
					case release = <-held:
					default:
						t.Fatal("cleanup response publication was not blocked")
					}
					defer func() {
						if release != nil {
							_ = release()
						}
					}()
					if err := release(); err != nil {
						t.Fatal(err)
					}
					release = nil
					beforeReads := reads.Load()
					intent, err := x.repo.Get(t.Context(), stock.ID)
					if err != nil || intent.State != "deleting" {
						t.Fatal("missing unsettled cleanup intent", intent.State, err)
					}
					original, err := x.svc.loadRun("cpa", operation)
					if err != nil {
						t.Fatal(err)
					}
					for _, mismatch := range []struct {
						name string
						edit func(*Run)
					}{
						{"deletion operation", func(r *Run) { r.CleanupResults[0].OperationID = newID() }},
						{"remote account", func(r *Run) { r.CleanupResults[0].RemoteID = "another-file.json" }},
						{"inventory account", func(r *Run) { r.CleanupResults[0].InventoryID = "another-inventory-id" }},
						{"policy version", func(r *Run) { r.PolicyRevision++ }},
						{"connection version", func(r *Run) { r.ConfigRevision = "fff002" }},
						{"unresolved outcome", func(r *Run) { r.CleanupResults[0].Outcome = "unknown" }},
						{"different action", func(r *Run) { r.Action = "observe" }},
					} {
						wrong := original
						wrong.CleanupResults = slices.Clone(original.CleanupResults)
						mismatch.edit(&wrong)
						if err := commit(t.Context(), x.svc.runPath("cpa", operation), wrong); err != nil {
							t.Fatal(err)
						}
						_, err := x.svc.recoverCPACleanupResponse(t.Context(), intent)
						current, readErr := x.repo.Get(t.Context(), intent.ID)
						if !errors.Is(err, inventory.ErrNotFound) || readErr != nil || current.Revision != intent.Revision {
							t.Fatal("mismatched cleanup response changed the current material", mismatch.name, current.State, err, readErr)
						}
					}
					if err := commit(t.Context(), x.svc.runPath("cpa", operation), original); err != nil {
						t.Fatal(err)
					}
					otherGeneration := intent
					otherGeneration.Generation++
					if _, err := x.svc.recoverCPACleanupResponse(t.Context(), otherGeneration); !errors.Is(err, inventory.ErrNotFound) {
						t.Fatal("cleanup response applied to a different material generation", err)
					}
					if priorState == "unknown" {
						intent, err = x.repo.Transition(t.Context(), intent.ID, intent.OperationID, inventory.Update{State: "delete_unknown", Code: "delete_result_unknown"})
						if err != nil {
							t.Fatal(err)
						}
					}
					for _, contradiction := range []struct{ outcome, reason string }{
						{"rejected", "delete_result_unknown"}, {"rejected", "local_commit_pending"}, {"rejected", "delete_confirmed"},
						{"not_sent", "delete_unknown"}, {"not_sent", "cleanup_accepted"}, {"not_sent", "not_attempted"},
					} {
						wrong := original
						wrong.CleanupResults = slices.Clone(original.CleanupResults)
						wrong.CleanupResults[0].Outcome, wrong.CleanupResults[0].Code = contradiction.outcome, contradiction.reason
						if err := commit(t.Context(), x.svc.runPath("cpa", operation), wrong); err != nil {
							t.Fatal(err)
						}
						_, err := x.svc.recoverCPACleanupResponse(t.Context(), intent)
						current, readErr := x.repo.Get(t.Context(), intent.ID)
						if !errors.Is(err, inventory.ErrInvalid) || readErr != nil || current.Revision != intent.Revision {
							t.Fatal("contradictory cleanup response released its intent", contradiction, current.State, err, readErr)
						}
					}
					if err := commit(t.Context(), x.svc.runPath("cpa", operation), original); err != nil {
						t.Fatal(err)
					}
					recovered, err := x.svc.Recover(t.Context(), intent)
					wantState, wantCode := "deleted", "cleanup_accepted"
					if outcome == "rejected" {
						wantState, wantCode = prior.State, "management_forbidden"
					} else if outcome == "not_sent" {
						wantState, wantCode = prior.State, "local_commit_pending"
					}
					if err != nil || recovered.State != wantState || recovered.Code != wantCode || creates.Load() != 1 || deletes.Load() != wantDeletes || reads.Load() != beforeReads {
						t.Fatalf("known %s cleanup became unknown during explicit local recovery: state=%s code=%s creates=%d deletes=%d reads=%d→%d err=%v",
							outcome, recovered.State, recovered.Code, creates.Load(), deletes.Load(), beforeReads, reads.Load(), err)
					}
					for range 2 {
						replay, err := x.svc.Act(t.Context(), "cpa", action, operation, x.p.Revision, x.c.Revision)
						if err != nil || len(replay.CleanupResults) != 1 || replay.CleanupResults[0].Outcome != outcome ||
							creates.Load() != 1 || deletes.Load() != wantDeletes || reads.Load() != beforeReads {
							t.Fatal("cleanup recovery changed the response or replayed remote work", replay, err)
						}
					}
				})
			}
		}
	}
}
