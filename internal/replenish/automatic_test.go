package replenish

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

func TestAutomaticCycleKeepsCleanupAndReplenishmentTogether(t *testing.T) {
	for _, mode := range []string{"confirmed", "delete forbidden", "inspection unauthorized", "delete rejected", "both responses lost", "hidden after send", "paused after delete", "cleanup only", "replenish only"} {
		t.Run(mode, func(t *testing.T) {
			x := setup(t)
			x.add(t, 1, true)
			rows := []map[string]any{
				{"id": 1, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}, "error_message": "", "temp_unschedulable_until": nil, "rate_limited_at": nil},
				{"id": 2, "name": "bad@example.invalid", "type": "oauth", "platform": "openai", "status": "error", "schedulable": true, "group_ids": []int{}, "error_message": "Authentication failed (401): synthetic-private"},
			}
			var mu sync.Mutex
			var writes []string
			var managementRefusal bool
			var postLossReads int
			var atUpload Run
			op := newID()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if managementRefusal {
					t.Errorf("unexpected %s %s after management refused access", r.Method, r.URL.Path)
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					if (mode == "both responses lost" || mode == "hidden after send") && slices.Contains(writes, "create") {
						postLossReads++
					}
					if mode == "inspection unauthorized" && len(writes) > 0 {
						managementRefusal = true
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
				case "DELETE /api/v1/admin/accounts/2":
					writes = append(writes, "delete")
					if mode == "delete forbidden" {
						managementRefusal = true
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if mode == "delete rejected" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if mode == "both responses lost" {
						conn, _, _ := w.(http.Hijacker).Hijack()
						_ = conn.Close()
						return
					}
					rows = rows[:1]
					if mode == "paused after delete" {
						x.svc.Pause(true)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message": "Account deleted successfully"}})
				case "POST /api/v1/admin/accounts/import/codex-session":
					writes = append(writes, "create")
					if err := read(x.svc.runPath("sub2api", op), &atUpload); err != nil {
						t.Error(err)
					}
					var body struct{ Notes string }
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.Notes == "" {
						t.Error("missing binding")
						return
					}
					rows = append(rows, map[string]any{"id": 3, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}, "notes": body.Notes, "error_message": "", "temp_unschedulable_until": nil, "rate_limited_at": nil})
					if mode == "hidden after send" {
						delete(rows[len(rows)-1], "notes")
					}
					if mode == "both responses lost" || mode == "hidden after send" {
						conn, _, _ := w.(http.Hijacker).Hijack()
						_ = conn.Close()
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0, "items": []any{map[string]any{"index": 1, "action": "created", "account_id": 3}}}})
				default:
					t.Error("unexpected target request", r.Method, r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			adapter, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			x.c.Adapter, x.c.BaseURL = adapter, server.URL
			p := DefaultPolicy()
			p.Enabled, p.CleanupEnabled, p.QuotaEnabled, p.TargetCount, p.CooldownMinutes, p.ConfigRevision = true, true, false, 2, 0, x.c.Revision
			if mode == "cleanup only" {
				p.Enabled = false
			}
			if mode == "replenish only" {
				p.CleanupEnabled = false
			}
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			completed := 0
			x.svc.deps.Completed = func(Run) { completed++ }
			run, err := x.svc.Act(t.Context(), "sub2api", "auto-maintain", op, p.Revision, x.c.Revision)
			if err != nil {
				t.Fatal(err)
			}
			x.svc.Pause(false)
			mu.Lock()
			observedWrites := slices.Clone(writes)
			journal := atUpload
			mu.Unlock()
			if run.Action != "auto-maintain" || run.CleanupStage == nil || run.ReplenishStage == nil || completed != 1 {
				t.Fatal(run, completed)
			}
			expected := []string{"delete", "create"}
			switch mode {
			case "paused after delete", "cleanup only", "delete forbidden", "inspection unauthorized":
				expected = []string{"delete"}
			case "replenish only":
				expected = []string{"create"}
			}
			if !slices.Equal(observedWrites, expected) {
				t.Fatal("incorrect ordered writes", observedWrites)
			}
			if mode != "replenish only" && (len(run.CleanupResults) != 1 || run.CleanupResults[0].Email != "bad@example.invalid" || run.CleanupResults[0].UpstreamStatus != 401) {
				t.Fatal("lost cleanup identity", run)
			}
			switch mode {
			case "confirmed":
				if run.Code != "automatic_complete" || run.Cleaned != 1 || run.Accepted != 1 || run.Planned != 1 || run.Remaining != 0 || run.CleanupStage.Dispatched != 1 || run.ReplenishStage.Dispatched != 1 {
					t.Fatal(run)
				}
			case "delete forbidden":
				if run.Code != "management_forbidden" || run.HTTPStatus != 403 || run.Accepted != 0 || run.CleanupStage.Code != "management_forbidden" ||
					run.CleanupStage.HTTPStatus != 403 || run.ReplenishStage.Code != "not_attempted" || run.CleanupResults[0].Outcome != "rejected" {
					t.Fatal(run)
				}
			case "inspection unauthorized":
				if run.Code != "management_unauthorized" || run.HTTPStatus != 401 || run.Accepted != 0 || run.CleanupStage.InspectionCode != "management_unauthorized" ||
					run.CleanupStage.HTTPStatus != 401 || run.ReplenishStage.Code != "not_attempted" || run.Cleaned != 1 {
					t.Fatal(run)
				}
			case "delete rejected":
				if run.Code != "automatic_attention" || run.Accepted != 1 || run.CleanupStage.Code != "delete_rejected" || run.CleanupStage.HTTPStatus != 400 || run.ReplenishStage.HTTPStatus != 0 || run.CleanupResults[0].Outcome != "rejected" {
					t.Fatal(run)
				}
			case "both responses lost":
				if postLossReads != 1 || run.Pending != 1 || run.CleanupStage.Pending != 1 || run.ReplenishStage.Pending != 0 ||
					run.ReplenishStage.Code != "remote_binding_confirmed" || run.Accepted != 1 ||
					len(run.Results) != 1 || run.Results[0].Outcome != "unknown" {
					t.Fatal(run)
				}
			case "hidden after send":
				if postLossReads != 1 || run.Pending != 1 || run.CleanupStage.Pending != 0 || run.ReplenishStage.Pending != 1 ||
					run.ReplenishStage.Code != "upload_result_unknown" || run.Accepted != 0 {
					t.Fatal(run)
				}
			case "paused after delete":
				if run.Cleaned != 1 || run.ReplenishStage.Code != "not_attempted" || run.Code != "paused" {
					t.Fatal(run)
				}
			case "cleanup only":
				if run.ReplenishStage.Code != "automatic_disabled" || run.Accepted != 0 || run.Cleaned != 1 || run.Planned != 0 {
					t.Fatal(run)
				}
			case "replenish only":
				if run.CleanupStage.Code != "automatic_disabled" || run.Accepted != 1 || run.Cleaned != 0 {
					t.Fatal(run)
				}
			}
			history, total, err := x.svc.Runs("sub2api", "", 1, 10)
			if err != nil || total != 1 || len(history) != 1 {
				t.Fatal("split cycle history", total, err)
			}
			if len(journal.Claims) > 0 {
				if journal.Action != "auto-maintain" || journal.Code != "started" || journal.ReplenishStage.Code != "started" {
					t.Fatal("wrong in-flight journal", journal)
				}
				if err = commit(t.Context(), x.svc.runPath("sub2api", op), journal); err != nil {
					t.Fatal(err)
				}
			}
			old := x.svc
			if err = old.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			x.svc, err = New(old.dataRoot, x.repo, old.deps)
			if err != nil {
				t.Fatal(err)
			}
			recovered, err := x.svc.Act(t.Context(), "sub2api", "auto-maintain", op, p.Revision, x.c.Revision)
			mu.Lock()
			observedWrites = slices.Clone(writes)
			mu.Unlock()
			if err != nil || recovered.Cleaned != run.Cleaned || recovered.Accepted != run.Accepted || !slices.Equal(observedWrites, expected) {
				t.Fatal("restart replay lost delivery or repeated write", recovered, err, observedWrites)
			}
			if len(journal.Claims) > 0 && (len(recovered.Results) != 1 || recovered.ReplenishStage.Dispatched != 1) {
				t.Fatal("upload not recovered alongside cleanup", recovered)
			}
			if mode == "both responses lost" {
				pending, err := x.svc.pendingAccountDeletion(x.c.BaseURL, "2")
				if err != nil || pending != op || recovered.Pending != 1 || postLossReads != 2 {
					t.Fatal("unknown delete fence lost", pending, err, recovered)
				}
			}
		})
	}
}

func TestAutomaticCycleDisabledDoesNotCreateHistory(t *testing.T) {
	x := setup(t)
	var schedule targetSchedule
	x.svc.runScheduled(context.Background(), "sub2api", &schedule)
	_, total, err := x.svc.Runs("sub2api", "", 1, 10)
	if err != nil || total != 0 || !schedule.due.IsZero() {
		t.Fatal(total, schedule.due, err)
	}
}

type lostCleanupReply struct{ *cleanupFixture }

func (f lostCleanupReply) Delete(ctx context.Context, row remote.Record) error {
	err := f.cleanupFixture.Delete(ctx, row)
	if f.deletes > 0 {
		f.rows = nil
	}
	return err
}

func TestAutomaticCycleCountsOriginalDeleteOnceWithoutHistoricalLookup(t *testing.T) {
	x, item, adapter := prepareCleanup(t)
	adapter.receipt = remote.ErrOutcomeUnknown
	adapter.absenceErr = &remote.HTTPError{Status: http.StatusForbidden, Cause: remote.ErrManagementForbidden}
	x.c.Adapter = lostCleanupReply{adapter}
	op := newID()
	for range 2 {
		run, err := x.svc.Act(t.Context(), "cpa", "auto-maintain", op, x.p.Revision, x.c.Revision)
		if err != nil {
			t.Fatal(err)
		}
		if run.Pending != 1 || run.CleanupStage.Pending != 1 || run.ReplenishStage.Pending != 1 || len(run.ReceiptChecks) != 1 {
			t.Fatalf("one unknown deletion counted as %d, cleanup %d, replenishment %d", run.Pending, run.CleanupStage.Pending, run.ReplenishStage.Pending)
		}
		check := run.ReceiptChecks[0]
		if run.Code != "automatic_attention" || run.CleanupStage.Code != "delete_result_unknown" ||
			run.ReplenishStage.Code != "inventory_empty" || check.OperationID != op || check.ID != item.ID || check.HTTPStatus != 0 ||
			len(run.CleanupResults) != 1 || run.CleanupResults[0].Outcome != "unknown" || run.CleanupResults[0].OperationID != op ||
			run.Dispatched != 0 || run.Accepted != 0 || adapter.deletes != 1 || adapter.lookups != 0 || adapter.creates != 1 {
			t.Fatalf("lost original phase or receipt: %+v", run)
		}
	}
}

func TestAutomaticCleanupDoesNotReconcileAnUnrelatedHistoricalDelete(t *testing.T) {
	x, old, adapter := prepareCleanup(t)
	adapter.receipt = remote.ErrOutcomeUnknown
	deleted := x.act(t, "cleanup")
	if deleted.Pending != 1 || adapter.deletes != 1 {
		t.Fatal("fixture did not retain the original unknown delete", deleted)
	}
	x.f.rows = nil
	adapter.absenceErr = &remote.HTTPError{Status: http.StatusForbidden, Cause: remote.ErrManagementForbidden}
	next := x.addDistinctStock(t, "independent")
	run := x.act(t, "auto-maintain")
	if run.CleanupStage.Code != "cleanup_complete" || run.Accepted != 1 || run.Dispatched != 1 ||
		len(run.Claims) != 1 || run.Claims[0].ID != next.ID || adapter.creates != 2 || adapter.deletes != 1 || adapter.lookups != 0 {
		t.Fatalf("historical delete changed an independent current dispatch: run=%+v creates=%d deletes=%d lookups=%d", run, adapter.creates, adapter.deletes, adapter.lookups)
	}
	item, err := x.repo.Get(t.Context(), old.ID)
	if err != nil || item.State != "delete_unknown" || item.CleanupOperationID != deleted.OperationID {
		t.Fatal("unrelated replenishment rewrote the old delete", item, err)
	}
	replay, err := x.svc.Act(t.Context(), "cpa", "cleanup", deleted.OperationID, deleted.PolicyRevision, deleted.ConfigRevision)
	if err != nil || replay.Pending != 1 || adapter.creates != 2 || adapter.deletes != 1 || adapter.lookups != 0 {
		t.Fatal("original delete replay issued remote work", replay, err)
	}
}
