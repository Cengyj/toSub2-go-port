package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

func TestSub2AccountCleanupPolicy(t *testing.T) {
	for _, response := range []string{"confirmed", "lost", "refused", "canceled after send"} {
		t.Run(response, func(t *testing.T) {
			x := setup(t)
			item := x.add(t, 1, true)[0]
			var mu sync.Mutex
			deletes := 0
			rows := []map[string]any{}
			for n, status := range []int{401, 402, 403, 429} {
				rows = append(rows, map[string]any{"id": n + 1, "platform": "openai", "type": "oauth", "group_ids": []int{}, "status": "error", "schedulable": true, "error_message": fmt.Sprintf("Custom error code %d: synthetic-secret", status)})
				if status == 429 {
					setExhaustedSub2Window(rows[n])
				}
			}
			rows = append(rows, map[string]any{"id": 5, "platform": "openai", "type": "oauth", "group_ids": []int{}, "status": "active", "schedulable": true, "error_message": "", "temp_unschedulable_until": nil, "rate_limited_at": nil})
			rows = append(rows, map[string]any{"id": 6, "platform": "openai", "type": "oauth", "group_ids": []int{99}, "status": "error", "schedulable": true, "error_message": "Custom error code 401: synthetic-secret"})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet {
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
					return
				}
				if r.Method != http.MethodDelete {
					t.Error("unexpected mutation", r.Method)
					w.WriteHeader(400)
					return
				}
				deletes++
				id := 0
				_, _ = fmt.Sscanf(r.URL.Path, "/api/v1/admin/accounts/%d", &id)
				if response == "refused" {
					w.WriteHeader(403)
					return
				}
				if response == "lost" {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				rows = slices.DeleteFunc(rows, func(row map[string]any) bool { return row["id"] == id })
				if response == "canceled after send" {
					cancel()
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"id": id, "status": "error"}})
			}))
			defer server.Close()
			adapter, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			x.c.Adapter, x.c.BaseURL = adapter, server.URL
			p := DefaultPolicy()
			p.ConfigRevision = x.c.Revision
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = x.svc.Act(t.Context(), "sub2api", "cleanup", newID(), p.Revision, x.c.Revision); !errors.Is(err, ErrPaused) {
				t.Fatal("disabled cleanup sent", err)
			}
			p.CleanupEnabled, p.CleanupLimit = true, 4
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			act := func(action, id string) Run {
				t.Helper()
				r, e := x.svc.Act(t.Context(), "sub2api", action, id, p.Revision, x.c.Revision)
				if e != nil {
					t.Fatal(e)
				}
				return r
			}
			preview := act("cleanup-preview", newID())
			if preview.Planned != 4 || preview.Code != "cleanup_plan_ready" || len(preview.CleanupResults) != 4 {
				t.Fatal(preview)
			}
			op := newID()
			run, err := x.svc.Act(ctx, "sub2api", "cleanup", op, p.Revision, x.c.Revision)
			if err != nil {
				t.Fatal(err)
			}
			switch response {
			case "confirmed":
				if run.Code != "cleanup_complete" || run.Cleaned != 4 || run.CleanupDispatched != 4 || run.Pending != 0 {
					t.Fatal(run)
				}
			case "lost":
				if run.Code != "delete_unknown" || run.CleanupDispatched != 1 || run.Pending != 1 {
					t.Fatal(run)
				}
			case "refused":
				if run.Code != "management_forbidden" || run.CleanupDispatched != 1 || run.Cleaned != 0 || run.CleanupResults[0].Outcome != "rejected" {
					t.Fatal(run)
				}
			case "canceled after send":
				if run.CleanupDispatched != 1 {
					t.Fatal(run)
				}
				// The request may lose the response after cancellation. Either
				// confirmed deletion or explicit uncertainty must be durable.
				if run.CleanupResults[0].Outcome != "deleted" && run.CleanupResults[0].Outcome != "unknown" {
					t.Fatal(run)
				}
			}
			_ = act("cleanup", op)
			old := x.svc
			if err = old.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			x.svc, err = New(old.dataRoot, x.repo, old.deps)
			if err != nil {
				t.Fatal(err)
			}
			replay := act("cleanup", op)
			if len(replay.CleanupResults) != 4 || replay.CleanupResults[0].Outcome != run.CleanupResults[0].Outcome {
				t.Fatal("lost receipt", replay)
			}
			if response == "confirmed" {
				if next := act("cleanup", newID()); next.Cleaned != 0 {
					t.Fatal(next)
				}
			}
			if response == "lost" {
				if next := act("cleanup", newID()); next.Code != "delete_unknown" || next.CleanupDispatched != 1 || next.CleanupResults[0].OperationID != op {
					t.Fatal(next)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			want := 1
			if response == "lost" {
				want = 2
			}
			if response == "confirmed" {
				want = 4
			}
			if deletes != want {
				t.Fatal("unexpected repeat", deletes, want)
			}
			if material, err := x.repo.Material(t.Context(), item.ID, item.Generation); err != nil || len(material.Source) == 0 {
				t.Fatal("remote cleanup changed local material", err)
			}
		})
	}
}

func TestSub2CleanupMissingEvidenceIsExplicit(t *testing.T) {
	x := setup(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("mutation without status evidence")
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": 1, "items": []any{map[string]any{"id": 1, "platform": "openai", "type": "oauth", "group_ids": []int{}, "status": "error", "schedulable": true}}}})
	}))
	defer server.Close()
	a, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	x.c.Adapter, x.c.BaseURL = a, server.URL
	p := DefaultPolicy()
	p.CleanupEnabled, p.ConfigRevision = true, x.c.Revision
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"cleanup-preview", "auto-cleanup"} {
		r, e := x.svc.Act(t.Context(), "sub2api", action, newID(), p.Revision, x.c.Revision)
		if e != nil || r.Code != "cleanup_evidence_unavailable" || r.CleanupDispatched != 0 {
			t.Fatal(r, e)
		}
	}
	var schedule targetSchedule
	x.svc.runScheduled(t.Context(), "sub2api", &schedule)
	if schedule.due.IsZero() {
		t.Fatal("independent cleanup schedule", schedule.due)
	}
}

func TestSub2CleanupInterruptedIntentRemainsFenced(t *testing.T) {
	x := setup(t)
	p := DefaultPolicy()
	p.CleanupEnabled, p.ConfigRevision = true, x.c.Revision
	var err error
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	op := newID()
	stamp := time.Now().UTC()
	run := Run{Schema: 1, OperationID: op, Target: "sub2api", Action: "auto-cleanup", ConfigRevision: x.c.Revision, PolicyRevision: p.Revision, Code: "started", At: stamp, Planned: 3,
		CleanupResults: []CleanupResult{
			{OperationID: op, RemoteID: "1", UpstreamStatus: 401, ObservedAt: stamp, Outcome: "deleted", Code: "delete_confirmed"},
			{OperationID: op, RemoteID: "2", UpstreamStatus: 429, ObservedAt: stamp, Outcome: "unknown", Code: "delete_unknown"},
			{OperationID: op, RemoteID: "3", UpstreamStatus: 403, ObservedAt: stamp, Outcome: "not_sent", Code: "not_attempted"},
		}}
	if err = commit(t.Context(), x.svc.runPath("sub2api", op), run); err != nil {
		t.Fatal(err)
	}
	if err = commit(t.Context(), x.svc.selectedDeletionPath(x.c.BaseURL, "2"), op); err != nil {
		t.Fatal(err)
	}
	got, err := x.svc.Act(t.Context(), "sub2api", "auto-cleanup", op, p.Revision, x.c.Revision)
	if err != nil || got.Code != "interrupted_check_receipts" || got.Cleaned != 1 || got.CleanupDispatched != 2 || got.Pending != 1 || got.Remaining != 1 || x.f.deletes != 0 {
		t.Fatal(got, err)
	}
	pending, err := x.svc.pendingAccountDeletion(x.c.BaseURL, "2")
	if err != nil || pending != op {
		t.Fatal("interrupted delete lost its account fence", pending, err)
	}
	if err = commit(t.Context(), x.svc.selectedDeletionPath(x.c.BaseURL, "1"), op); err != nil {
		t.Fatal(err)
	}
	pending, err = x.svc.pendingAccountDeletion(x.c.BaseURL, "1")
	if err != nil || pending != "" {
		t.Fatal("completed account incorrectly fenced as uncertain", pending, err)
	}
	if result := got.CleanupResults[0]; result.RemoteID != "1" || result.OperationID != op || result.Outcome != "deleted" {
		t.Fatal("completed account lost its original deletion receipt", result)
	}
}

func TestSub2UnknownCleanupDoesNotConsumeOtherAccountLimit(t *testing.T) {
	x := setup(t)
	var deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = append(deleted, r.URL.Path)
			_, _ = w.Write([]byte(`{"code":0,"data":{"message":"Account deleted successfully"}}`))
			return
		}
		rows := []any{}
		for _, id := range []int{1, 2} {
			if id == 2 && len(deleted) > 0 {
				continue
			}
			rows = append(rows, map[string]any{"id": id, "platform": "openai", "type": "oauth", "status": "error", "group_ids": []int{}, "error_message": "Authentication failed (401): synthetic"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
	}))
	defer server.Close()
	a, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	x.c.Adapter, x.c.BaseURL = a, server.URL
	p := DefaultPolicy()
	p.CleanupEnabled, p.CleanupLimit, p.ConfigRevision = true, 1, x.c.Revision
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	prior := newID()
	if err = commit(t.Context(), x.svc.runPath("sub2api", prior), Run{Schema: 1, Target: "sub2api", Action: "cleanup", OperationID: prior, Code: "delete_unknown", CleanupResults: []CleanupResult{{RemoteID: "1", Outcome: "unknown"}}}); err != nil {
		t.Fatal(err)
	}
	if err = commit(t.Context(), x.svc.selectedDeletionPath(server.URL, "1"), prior); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"cleanup-preview", "auto-cleanup"} {
		r, err := x.svc.Act(t.Context(), "sub2api", action, newID(), p.Revision, x.c.Revision)
		if err != nil || r.Code != "cleanup_verification_pending" || r.Planned != 1 || len(r.CleanupResults) != 2 || r.CleanupResults[0].OperationID != prior || r.CleanupResults[1].RemoteID != "2" {
			t.Fatal(r, err)
		}
		if action == "cleanup-preview" && len(deleted) != 0 {
			t.Fatal("preview deleted")
		}
		if action == "auto-cleanup" && (r.Cleaned != 1 || len(deleted) != 1 || deleted[0] != "/api/v1/admin/accounts/2") {
			t.Fatal("unknown account starved independent candidate", r, deleted)
		}
	}
}

// Reproduce a limit-one round containing 429 followed by 401. Each account
// keeps its own identity and reason; a later run must pick up the deferred one.
func TestSub2CleanupLimitKeepsAccountIdentityAcrossRounds(t *testing.T) {
	x := setup(t)
	rows := []map[string]any{}
	for n, status := range []int{429, 401} {
		rows = append(rows, map[string]any{"id": n + 1, "name": fmt.Sprintf("display-%d", n+1), "platform": "openai", "type": "oauth", "group_ids": []int{}, "status": "error", "schedulable": true,
			"credentials":   map[string]any{"email": fmt.Sprintf("cleanup-%d@example.invalid", n+1), "access_token": "synthetic-must-not-persist"},
			"error_message": fmt.Sprintf("Custom error code %d: synthetic-must-not-persist", status)})
		if status == 429 {
			setExhaustedSub2Window(rows[n])
		}
	}
	var mu sync.Mutex
	var deleted []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
			return
		}
		if r.Method != http.MethodDelete {
			t.Error("unexpected request", r.Method)
			w.WriteHeader(400)
			return
		}
		var id int
		_, _ = fmt.Sscanf(r.URL.Path, "/api/v1/admin/accounts/%d", &id)
		deleted = append(deleted, id)
		rows = slices.DeleteFunc(rows, func(row map[string]any) bool { return row["id"] == id })
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"message": "Account deleted successfully"}})
	}))
	defer server.Close()
	a, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	x.c.Adapter, x.c.BaseURL = a, server.URL
	p := DefaultPolicy()
	p.CleanupEnabled, p.CleanupLimit, p.ConfigRevision = true, 1, x.c.Revision
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	act := func(action, id string) Run {
		t.Helper()
		r, e := x.svc.Act(t.Context(), "sub2api", action, id, p.Revision, x.c.Revision)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	preview := act("cleanup-preview", newID())
	if preview.Planned != 1 || preview.Code != "cleanup_limit" || len(preview.CleanupResults) != 2 || preview.CleanupResults[1].Code != "cleanup_limit_deferred" || len(deleted) != 0 {
		t.Fatal(preview)
	}
	first := act("auto-cleanup", newID())
	if first.Cleaned != 1 || first.Code != "cleanup_limit" || first.CleanupResults[0].UpstreamStatus != 429 || first.CleanupResults[1].UpstreamStatus != 401 || first.CleanupResults[1].Code != "cleanup_limit_deferred" {
		t.Fatal(first)
	}
	old := x.svc
	if err = old.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	x.svc, err = New(old.dataRoot, x.repo, old.deps)
	if err != nil {
		t.Fatal(err)
	}
	replay := act("auto-cleanup", first.OperationID)
	if replay.CleanupResults[0].Email != "cleanup-1@example.invalid" || replay.CleanupResults[1].AccountName != "display-2" || len(deleted) != 1 {
		t.Fatal(replay)
	}
	raw, _ := json.Marshal(replay)
	if strings.Contains(string(raw), "synthetic-must-not-persist") {
		t.Fatal("cleanup receipt leaked private data")
	}
	second := act("auto-cleanup", newID())
	if second.Cleaned != 1 || second.Code != "cleanup_complete" || second.CleanupResults[0].Email != "cleanup-2@example.invalid" || second.CleanupResults[0].UpstreamStatus != 401 || !slices.Equal(deleted, []int{1, 2}) {
		t.Fatal(second, deleted)
	}
}

func setExhaustedSub2Window(row map[string]any) {
	now := time.Now().UTC()
	stamp, reset := now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)
	row["error_message"] = ""
	row["rate_limited_at"], row["rate_limit_reset_at"] = stamp, reset
	version := now.Add(-time.Minute).Truncate(time.Second).UnixNano()
	row["extra"] = map[string]any{"codex_usage_field_versions": map[string]any{"codex_7d_used_percent": version, "codex_7d_reset_at": version}, "codex_usage_updated_at": stamp, "codex_7d_used_percent": 100, "codex_7d_reset_at": reset}
}
