package replenish

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

func TestSub2LegacySelectionWithoutNoteEvidenceIsDisplayOnly(t *testing.T) {
	x := setup(t)
	x.c.Adapter = selectedDeleteFixture{x.f}
	x.f.rows = []remote.Record{record("42", 2000)}
	x.f.rows[0].UnrecognizedNote = true
	at := observedSub2Selection(t, x, DefaultPolicy())
	ctx := t.Context()
	path := x.svc.path("sub2api", "observation")
	var saved storedObservation
	if err := read(path, &saved); err != nil || saved.ProjectMarkerDigests == nil || !selectionHasUnknownNote(saved.SelectionDigests["42"]) {
		t.Fatal("foreign note was not distinguished from a missing note", err)
	}
	// A schema-2 file can have a project marker map and still lack proof
	// of the note or creation data. Both publicly visible rows are identical.
	saved.SelectionDigests = nil
	if err := commit(ctx, path, saved); err != nil {
		t.Fatal(err)
	}
	x.f.rows[0].UnrecognizedNote = false
	for range 2 {
		status, err := x.svc.Status("sub2api")
		if err != nil || status.Observation == nil || !status.Observation.At.Equal(at) || len(status.Observation.Records) != 1 {
			t.Fatal("legacy status was lost", err)
		}
		run, err := x.svc.DeleteSub2Account(ctx, newID(), 0, x.c.Revision, "42", at)
		if err != nil || run.Code != "delete_account_unavailable" || run.CleanupDispatched != 0 || x.f.deletes != 0 {
			t.Fatal("public-only legacy selection authorized deletion", run.Code, err)
		}
	}
	// More recent schema-2 files included complete note maps, but did not
	// record which grant identity, if any, was visible to the operator.
	legacy := map[string]any{"Schema": 2, "Revision": saved.Revision, "Summary": saved.Summary,
		"projectMarkerDigests": map[string]string{}, "selectionDigests": map[string]string{}}
	if err := commit(ctx, path, legacy); err != nil {
		t.Fatal(err)
	}
	status, err := x.svc.Status("sub2api")
	if err != nil || status.Observation == nil || !status.Observation.At.Equal(at) || len(status.Observation.Records) != 1 {
		t.Fatal("legacy identity snapshot was lost", err)
	}
	if run, err := x.svc.DeleteSub2Account(ctx, newID(), 0, x.c.Revision, "42", at); err != nil || run.Code != "delete_account_unavailable" || run.CleanupDispatched != 0 || x.f.deletes != 0 {
		t.Fatal("missing identity evidence authorized deletion", run.Code, err)
	}
	at = observedSub2Selection(t, x, DefaultPolicy())
	run, err := x.svc.DeleteSub2Account(ctx, newID(), 0, x.c.Revision, "42", at)
	if err != nil || run.Code != "delete_confirmed" || run.Cleaned != 1 || x.f.deletes != 1 {
		t.Fatal("explicitly observed empty metadata could not be selected", run.Code, err)
	}
}

func TestSub2AutomaticCleanupRechecksProjectScope(t *testing.T) {
	binding := "tosub2-stock-" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, before, after, other, code string
	}{
		{"new foreign note", "", "private external note", "", "cleanup_account_changed"},
		{"hidden marker now visible elsewhere", "", "", binding, "cleanup_account_changed"},
		{"visible marker duplicated outside group", binding, binding, binding, "project_upload_scope_unconfirmed"},
		{"unsent after publishing intent", binding, binding, "", "delete_unsent"},
		{"unchanged hidden marker", "", "", "", "cleanup_complete"},
		{"unchanged visible marker", binding, binding, "", "cleanup_complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			var reads, writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete && r.URL.Path == "/api/v1/admin/accounts/42" {
					writes.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":42,"status":"error"}}`))
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
					t.Error("unexpected request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				row := map[string]any{"id": 42, "platform": "openai", "type": "oauth", "group_ids": []int{}, "status": "error", "error_message": "Token revoked (401): synthetic", "notes": tc.before}
				rows := []any{row}
				if reads.Add(1) > 1 {
					row["notes"] = tc.after
					if tc.other != "" {
						rows = append(rows, map[string]any{"id": 43, "platform": "openai", "type": "oauth", "group_ids": []int{7}, "status": "active", "notes": tc.other})
					}
				}
				if writes.Load() > 0 {
					rows = rows[:0]
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
			}))
			defer srv.Close()
			a, err := remote.NewSub2API(sub2api.Config{BaseURL: srv.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			x.c.BaseURL, x.c.Adapter = srv.URL, a
			if tc.code == "delete_unsent" {
				x.c.Adapter = cleanupPreSendFailure{a, func() error { return remote.ErrUnsent }}
			}
			ctx := t.Context()
			x.add(t, 1, true)
			item, err := x.repo.Claim(ctx, "sub2api", srv.URL, x.c.Version, 0, newID())
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range []inventory.Update{
				{State: "dispatching", Code: "upload_intent", Binding: binding, Digest: strings.Repeat("b", 64)},
				{State: "accepted", Code: "remote_accepted", RemoteID: "42"},
			} {
				if _, err = x.svc.transition(item, u); err != nil {
					t.Fatal(err)
				}
			}
			p := DefaultPolicy()
			p.SourceScope, p.CleanupEnabled, p.ConfigRevision = SourceProject, true, x.c.Revision
			p, err = x.svc.Save(ctx, "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			op := newID()
			for range 2 {
				r, err := x.svc.Act(ctx, "sub2api", "auto-cleanup", op, p.Revision, x.c.Revision)
				if err != nil || r.Planned != 1 || r.Pending != 0 || r.Code != tc.code || len(r.CleanupResults) != 1 {
					t.Fatalf("result code=%s planned=%d pending=%d reads=%d writes=%d err=%v", r.Code, r.Planned, r.Pending, reads.Load(), writes.Load(), err)
				}
				if tc.code == "cleanup_complete" {
					if r.CleanupDispatched != 1 || r.Cleaned != 1 || r.CleanupResults[0].Outcome != "deleted" || reads.Load() != 3 || writes.Load() != 1 {
						t.Fatal("unchanged account was not deleted exactly once")
					}
				} else if r.CleanupDispatched != 0 || r.Cleaned != 0 || r.CleanupResults[0].Outcome != "not_sent" || reads.Load() != 2 || writes.Load() != 0 {
					t.Fatalf("no longer in scope: reads=%d writes=%d", reads.Load(), writes.Load())
				}
			}
			_, err = os.Lstat(x.svc.selectedDeletionPath(srv.URL, "42"))
			if tc.code == "delete_unsent" || tc.code == "cleanup_complete" {
				if pending, check := x.svc.pendingAccountDeletion(srv.URL, "42"); err != nil || pending != "" || check != nil {
					t.Fatal("definitive receipt did not release the pointer", err, check)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("foreign account reached the intent journal", err)
			}
		})
	}
}

func TestSub2ManualDeletePreservesSelectedIdentity(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		nextCreated, nextNote    string
		workspace, nextWorkspace string
		wantDelete               bool
	}{
		{"same identity, new last update", "2026-01-01T00:00:00Z", "private-note-a", "", "", true},
		{"replacement under same id", "2026-01-02T00:00:00Z", "private-note-a", "", "", false},
		{"creation evidence withheld", "", "private-note-a", "", "", false},
		{"unrecognized note changed", "2026-01-01T00:00:00Z", "private-note-b", "", "", false},
		{"unrecognized note removed", "2026-01-01T00:00:00Z", "", "", "", false},
		{"same workspace", "2026-01-01T00:00:00Z", "private-note-a", "private-workspace-a", "private-workspace-a", true},
		{"workspace replaced", "2026-01-01T00:00:00Z", "private-note-a", "private-workspace-a", "private-workspace-b", false},
		{"workspace hidden", "2026-01-01T00:00:00Z", "private-note-a", "private-workspace-a", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			var reads, writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete && r.URL.Path == "/api/v1/admin/accounts/42" {
					writes.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":42,"status":"active"}}`))
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" {
					t.Error("unexpected method or path")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				created, note, workspace := "2026-01-01T00:00:00Z", "private-note-a", tc.workspace
				if reads.Add(1) > 1 {
					created, note, workspace = tc.nextCreated, tc.nextNote, tc.nextWorkspace
				}
				row := map[string]any{"id": 42, "type": "oauth", "platform": "openai", "group_ids": []int{}, "name": "same@example.invalid", "status": "active", "schedulable": true, "updated_at": time.Now().UTC()}
				if created != "" {
					row["created_at"] = created
				}
				if note != "" {
					row["notes"] = note
				}
				if workspace != "" {
					row["credentials"] = map[string]any{"email": "same@example.invalid", "chatgpt_account_id": workspace}
				}
				rows := []map[string]any{row}
				if writes.Load() > 0 {
					rows = rows[:0]
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "items": rows, "total": len(rows)}})
			}))
			defer srv.Close()
			a, err := remote.NewSub2API(sub2api.Config{BaseURL: srv.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			x.c.Adapter, x.c.BaseURL = a, srv.URL
			at := observedSub2Selection(t, x, DefaultPolicy())
			saved, err := os.ReadFile(x.svc.path("sub2api", "observation"))
			if err != nil || bytes.Contains(saved, []byte("private-note")) || bytes.Contains(saved, []byte("private-workspace")) || bytes.Contains(saved, []byte("2026-01-01T00:00:00Z")) {
				t.Fatal("raw selection evidence reached disk", err)
			}
			operation := newID()
			for range 2 {
				r, err := x.svc.DeleteSub2Account(t.Context(), operation, 0, x.c.Revision, "42", at)
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantDelete {
					if r.Code != "delete_confirmed" || r.Cleaned != 1 || r.CleanupDispatched != 1 || reads.Load() != 3 || writes.Load() != 1 {
						t.Fatalf("unchanged selection: %s reads=%d writes=%d", r.Code, reads.Load(), writes.Load())
					}
				} else if r.Code != "delete_account_unavailable" || r.Cleaned != 0 || r.CleanupDispatched != 0 || r.Pending != 0 || reads.Load() != 2 || writes.Load() != 0 {
					t.Fatalf("changed selection: %s reads=%d writes=%d", r.Code, reads.Load(), writes.Load())
				}
			}
		})
	}
}

func TestSub2DeletionPointerRequiresUnambiguousEvidence(t *testing.T) {
	x := setup(t)
	c := x.c
	ctx := t.Context()
	const target = "sub2api"
	const id = "42"
	for _, tc := range []struct {
		name   string
		update func(*Run)
		want   string
	}{
		{"deleted", func(*Run) {}, "settled"},
		{"missing row", func(r *Run) { r.CleanupResults = nil }, "invalid"},
		{"duplicate row with pending", func(r *Run) {
			r.CleanupResults = append(r.CleanupResults, CleanupResult{OperationID: r.OperationID, RemoteID: id, Outcome: "unknown", Code: "delete_unknown"})
		}, "invalid"},
		{"wrong child owner", func(r *Run) { r.CleanupResults[0].OperationID = newID() }, "invalid"},
		{"empty child owner", func(r *Run) { r.CleanupResults[0].OperationID = "" }, "invalid"},
		{"other account", func(r *Run) { r.CleanupResults[0].RemoteID = "43" }, "invalid"},
		{"preview", func(r *Run) { r.Action = "cleanup-preview" }, "invalid"},
		{"wrong action", func(r *Run) { r.Action = "observe" }, "invalid"},
		{"unrecognized outcome", func(r *Run) { r.CleanupResults[0].Outcome = "success" }, "invalid"},
		{"contradictory result", func(r *Run) { r.CleanupResults[0].Code = "delete_unknown" }, "invalid"},
		{"confirmed despite server error", func(r *Run) { r.CleanupResults[0].HTTPStatus = 500 }, "invalid"},
		{"contradictory verification", func(r *Run) { r.CleanupResults[0].VerificationCode = "delete_unknown" }, "invalid"},
		{"ambiguous HTTP status", func(r *Run) {
			row := &r.CleanupResults[0]
			row.Outcome, row.Code, row.HTTPStatus = "rejected", "delete_rejected", 422
		}, "invalid"},
		{"definitive rejection", func(r *Run) {
			row := &r.CleanupResults[0]
			r.Code = "delete_rejected"
			row.Outcome, row.Code, row.HTTPStatus = "rejected", r.Code, 409
		}, "settled"},
		{"missing unknown owner", func(r *Run) { r.Code = "delete_unknown" }, "invalid"},
		{"unaccounted pending", func(r *Run) { r.Code, r.Pending = "started", 1 }, "invalid"},
		{"uncertain cleanup stage", func(r *Run) {
			r.Action, r.Code = "auto-maintain", "automatic_attention"
			r.CleanupStage = &RunStage{Code: "delete_unknown", Pending: 1}
		}, "invalid"},
		{"pending belongs to replenishment", func(r *Run) {
			r.Action, r.Code, r.Pending = "auto-maintain", "automatic_attention", 1
			r.CleanupStage = &RunStage{Code: "cleanup_complete"}
			r.ReplenishStage = &RunStage{Code: "upload_result_unknown", Pending: 1}
		}, "settled"},
		{"pending belongs to another account", func(r *Run) {
			r.Code, r.Pending = "delete_unknown", 1
			r.CleanupResults = append(r.CleanupResults, CleanupResult{OperationID: r.OperationID, RemoteID: "43", Outcome: "unknown", Code: "delete_unknown"})
		}, "settled"},
		{"untouched pre-send", func(r *Run) {
			r.Code = "started"
			r.CleanupResults[0].Outcome = "not_sent"
			r.CleanupResults[0].Code = "not_attempted"
		}, "settled"},
		{"legacy manual confirmed", func(r *Run) {
			r.Action = "delete-account"
			r.RemoteID = id
			r.CleanupResults = nil
			r.Code = "delete_confirmed"
			r.Cleaned = 1
		}, "settled"},
		{"legacy manual denied", func(r *Run) {
			r.Action, r.RemoteID, r.Code = "delete-account", id, "management_forbidden"
			r.CleanupResults = nil
		}, "settled"},
		{"legacy manual conflicting response", func(r *Run) {
			r.Action, r.RemoteID, r.Code = "delete-account", id, "management_forbidden"
			r.HTTPStatus, r.CleanupResults = 500, nil
		}, "invalid"},
		{"legacy manual interrupted", func(r *Run) {
			r.Action = "delete-account"
			r.RemoteID = id
			r.CleanupResults = nil
			r.Code = "started"
			r.Pending = 1
		}, "pending"},
		{"legacy manual malformed", func(r *Run) { r.Action = "delete-account"; r.RemoteID = id; r.CleanupResults = nil; r.Code = "other" }, "invalid"},
		{"manual unknown row", func(r *Run) {
			r.Action = "delete-account"
			r.RemoteID = id
			r.Code = "started"
			r.CleanupResults[0].Outcome = "unknown"
			r.CleanupResults[0].Code = "delete_unknown"
		}, "pending"},
		{"manual selected at a different time", func(r *Run) {
			r.Action, r.RemoteID, r.Code, r.Cleaned = "delete-account", id, "delete_confirmed", 1
			r.SelectedAt = r.At
			r.CleanupResults[0].ObservedAt = r.At.Add(-time.Minute)
		}, "invalid"},
		{"manual unknown despite aggregate", func(r *Run) {
			r.Action = "delete-account"
			r.RemoteID = id
			r.Code = "delete_confirmed"
			r.Cleaned = 1
			r.CleanupResults[0].Outcome = "unknown"
			r.CleanupResults[0].Code = "delete_unknown"
		}, "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := newID()
			r := Run{Schema: 1, Target: target, Action: "cleanup", OperationID: op, Code: "cleanup_complete", ConfigRevision: c.Revision, At: time.Now().UTC(),
				CleanupResults: []CleanupResult{{OperationID: op, RemoteID: id, Outcome: "deleted", Code: "delete_confirmed"}}}
			tc.update(&r)
			if err := commit(ctx, x.svc.runPath(target, op), r); err != nil {
				t.Fatal(err)
			}
			if err := commit(ctx, x.svc.selectedDeletionPath(c.BaseURL, id), op); err != nil {
				t.Fatal(err)
			}
			pending, err := x.svc.pendingAccountDeletion(c.BaseURL, id)
			switch tc.want {
			case "invalid":
				if !errors.Is(err, ErrStorage) {
					t.Fatal("contradictory deletion evidence was trusted", pending, err)
				}
			case "pending":
				if pending != op || err != nil {
					t.Fatal("lost pending deletion", pending, err)
				}
			case "settled":
				if pending != "" || err != nil {
					t.Fatal("definitive outcome blocked", pending, err)
				}
			}
			if pending, err = x.svc.pendingAccountDeletion("https://other.invalid", id); err != nil || pending != "" {
				t.Fatal("one instance affected another", pending, err)
			}
		})
	}
}

func TestSub2DeletionIntentLocalVetoRequiresBoundReceipt(t *testing.T) {
	x := setup(t)
	for _, reason := range []string{"cleanup_local_changed", "cleanup_local_unavailable"} {
		for _, tc := range []string{"bound", "manual", "missing evidence", "different status", "transport status", "different outcome", "unconfirmed write"} {
			t.Run(reason+"/"+tc, func(t *testing.T) {
				ctx, op := t.Context(), newID()
				row := CleanupResult{OperationID: op, RemoteID: "61", UpstreamStatus: 401, ObservedAt: time.Now().UTC(), RepairDecision: "local_absence", Outcome: "retained", Code: reason}
				r := Run{Schema: 1, Target: "sub2api", Action: "auto-maintain", OperationID: op, Code: "started", At: row.ObservedAt, CleanupStage: &RunStage{Code: "started"}}
				switch tc {
				case "manual":
					r.Action = "cleanup"
				case "missing evidence":
					row.RepairDecision = ""
				case "different status":
					row.UpstreamStatus = 429
				case "transport status":
					row.HTTPStatus = 401
				case "different outcome":
					row.Outcome = "deleted"
				case "unconfirmed write":
					row.Outcome, row.Code = "unknown", "delete_unknown"
					r.Pending = 1
				}
				r.CleanupResults = []CleanupResult{row}
				if err := commit(ctx, x.svc.runPath("sub2api", op), r); err != nil {
					t.Fatal(err)
				}
				if err := commit(ctx, x.svc.selectedDeletionPath(x.c.BaseURL, "61"), op); err != nil {
					t.Fatal(err)
				}
				pending, err := x.svc.pendingAccountDeletion(x.c.BaseURL, "61")
				switch tc {
				case "bound":
					if err != nil || pending != "" {
						t.Fatal("explicitly unsent receipt prevented future re-evaluation", err)
					}
				case "unconfirmed write":
					if err != nil || pending != op {
						t.Fatal("uncertain receipt allowed replay")
					}
				default:
					if !errors.Is(err, ErrStorage) {
						t.Fatal("unbound decision authorized a new operation")
					}
				}
			})
		}
	}
}
