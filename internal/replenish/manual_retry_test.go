package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

const syntheticAdminKey = "adm_sc_aaaaaaaaaaaaaaaaaaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestManagementRefusalSurvivesBusyLocalProjection(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, true)[0]
	namespace, err := accountlock.DirectoryIdentity(x.svc.dataRoot)
	if err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	held := make(chan func() error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		unlock, err := accountlock.Acquire("https://credential-inventory.invalid", namespace+"/item/"+item.ID)
		if err != nil {
			t.Error(err)
		}
		held <- unlock
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	op := newID()
	run := x.manual(t, "sub2api", op, selections(item))
	if release := <-held; release != nil {
		if err := release(); err != nil {
			t.Fatal(err)
		}
	}
	row := run.Results[0]
	if run.Code != "local_commit_pending" || row.Code != "management_forbidden" || row.Outcome != "rejected" || row.HTTPStatus != 403 || run.Accepted != 0 || attempts.Load() != 1 {
		t.Fatalf("manager response lost while releasing claim: run=%s row=%+v", run.Code, row)
	}
	busy, err := x.repo.Get(t.Context(), item.ID)
	if err != nil || busy.State != "dispatching" {
		t.Fatal("item should still need its projection committed", busy.State, err)
	}
	restored, err := x.svc.Recover(t.Context(), busy)
	if err != nil || restored.State != "available" || restored.Code != "management_forbidden" || attempts.Load() != 1 {
		t.Fatal("local recovery did not restore original queue", restored.State, restored.Code, err)
	}
}

func TestSub2ManualBatchRefusalRestoresSelectionAndCanRetry(t *testing.T) {
	for _, state := range []string{"pending", "paused", "available"} {
		t.Run(state, func(t *testing.T) {
			x := setup(t)
			items := x.add(t, 3, false)
			if state != "pending" {
				changes, err := x.repo.Activate(t.Context(), selections(items[1]), state == "available")
				if err != nil || changes[0].State != state {
					t.Fatal(changes, err)
				}
				items[1].Revision = changes[0].Revision
			}
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/accounts/import/codex-session" {
					t.Error("unexpected remote request", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				n := posts.Add(1)
				if n == 2 && r.Header.Get("x-api-key") == syntheticAdminKey {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
					"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0,
					"items": []any{map[string]any{"index": 1, "action": "created", "account_id": n}},
				}})
			}))
			defer server.Close()
			configure := func(key, revision string) {
				t.Helper()
				adapter, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: key}, sub2api.UploadOptions{})
				if err != nil {
					t.Fatal(err)
				}
				x.c.Adapter, x.c.BaseURL, x.c.Revision, x.c.Version = adapter, server.URL, revision, Version(revision)
			}
			configure(syntheticAdminKey, "aa001")
			selection := selections(items...)
			op := newID()
			r := x.manual(t, "sub2api", op, selection)
			if r.Results[0].Outcome != "saved" || r.Results[0].RemoteID != "1" || r.Results[1].Outcome != "rejected" || r.Results[2].Outcome != "not_sent" || r.Code != "management_unauthorized" || r.Dispatched != 2 || r.Accepted != 1 || r.Results[0].State != "accepted" || r.Results[1].Code != r.Code || r.Results[2].State != "not_attempted" || posts.Load() != 2 {
				t.Fatal("incorrect batch receipts", r, posts.Load())
			}
			failed, err := x.repo.Get(t.Context(), items[1].ID)
			if err != nil || failed.State != state {
				t.Fatal("failed item lost original queue choice", failed.State, err)
			}
			m, err := x.repo.Material(t.Context(), failed.ID, failed.Generation)
			if err != nil || !bytes.Contains(m.Source, []byte("synthetic-r-1")) {
				t.Fatal("original material unavailable", err)
			}
			if untouched, err := x.repo.Get(t.Context(), items[2].ID); err != nil || untouched.Revision != items[2].Revision || untouched.State != "pending" {
				t.Fatal("unattempted item changed", untouched.Revision, untouched.State, err)
			}
			if replay := x.manual(t, "sub2api", op, selection); replay.Code != r.Code || posts.Load() != 2 {
				t.Fatal("replayed request posted again", replay, posts.Load())
			}
			configure(syntheticAdminKey[:len(syntheticAdminKey)-1]+"c", "bb002")
			retry := x.manual(t, "sub2api", newID(), selections(failed))
			if retry.Accepted != 1 || retry.Results[0].State != "accepted" || retry.Results[0].OperationID == r.Results[1].OperationID || posts.Load() != 3 {
				t.Fatal("new operation failed to use the repaired connection", retry, posts.Load())
			}
		})
	}
}

func TestSub2UploadOutcomeByEndpointAndStage(t *testing.T) {
	for _, tt := range []struct {
		status      int
		code, state string
	}{
		{401, "management_unauthorized", "pending"},
		{403, "management_forbidden", "pending"},
		{423, "management_locked", "pending"},
		{400, "upload_bad_request", "pending"},
		{422, "upload_unprocessable", "pending"},
		{429, "upload_rate_limited", "pending"},
		{409, "upload_result_unknown", "upload_unknown"},
		{500, "upload_result_unknown", "upload_unknown"},
		{418, "upload_result_unknown", "upload_unknown"},
		{0, "upload_result_unknown", "upload_unknown"},
	} {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			x := setup(t)
			item := x.add(t, 1, false)[0]
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if tt.status == 0 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					conn.Close()
					return
				}
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			var err error
			x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			run := x.manual(t, "sub2api", newID(), selections(item))
			got, err := x.repo.Get(t.Context(), item.ID)
			if err != nil || got.State != tt.state || run.Results[0].HTTPStatus != tt.status || run.HTTPStatus != tt.status || run.Results[0].Code != tt.code || run.Dispatched != 1 || requests.Load() != 1 {
				t.Fatal("wrong delivery classification", got.State, run, requests.Load(), err)
			}
		})
	}
}

func TestScopedAutomaticUsesEligibleCountAfterKeyChange(t *testing.T) {
	x := setup(t)
	items := x.add(t, 4, true)
	var writes int
	var records []map[string]any
	add := func(id int, note string) {
		records = append(records, map[string]any{
			"id": id, "platform": "openai", "type": "oauth", "status": "active",
			"group_ids": []int{}, "notes": note,
		})
	}
	add(1, "external")
	const fixedRevision = "bb002"
	correctKey := syntheticAdminKey[:len(syntheticAdminKey)-1] + "c"
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("x-api-key") != correctKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"page": 1, "page_size": 100, "total": len(records), "items": records,
			}})
		case "POST /api/v1/admin/accounts/import/codex-session":
			var body struct{ Notes string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Notes == "" {
				t.Error("missing operation binding", err)
				return
			}
			writes++
			add(writes+1, body.Notes)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0,
				"items": []any{map[string]any{"index": 1, "action": "created", "account_id": writes + 1}},
			}})
		default:
			t.Error("unexpected operation", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	configure := func(key, rev string) {
		t.Helper()
		a, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: key}, sub2api.UploadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		x.c.Adapter, x.c.Revision, x.c.Version, x.c.BaseURL = a, rev, Version(rev), server.URL
	}
	configure(syntheticAdminKey, "aa001")
	p := DefaultPolicy()
	p.Enabled, p.QuotaEnabled, p.TargetCount, p.ConfigRevision = true, false, 3, x.c.Revision
	p.CooldownMinutes = 0
	p, err := x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	act := func(action string) Run {
		t.Helper()
		r, e := x.svc.Act(t.Context(), "sub2api", action, newID(), p.Revision, x.c.Revision)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	if denied := act("automatic"); denied.Code != "management_unauthorized" || denied.Dispatched != 0 || len(denied.Claims) != 0 {
		t.Fatal(denied)
	}
	configure(correctKey, fixedRevision)
	r := act("automatic")
	if r.Accepted != 2 || r.Code != "satisfied" || r.Observation.Normal != 0 || r.Observation.CountBasis != "eligible_oauth_records" || !r.Observation.CountComplete || r.Observation.QuotaComplete || *r.Observation.ObservedRecords != 3 {
		t.Fatal("scoped count or grant health was misrepresented", r, r.Observation)
	}
	if again := act("automatic"); again.Accepted != 0 || again.Code != "satisfied" {
		t.Fatal(again)
	}
	p.QuotaEnabled, p.SourceScope, p.ConfigRevision = true, SourceProject, fixedRevision
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	if preview := act("preview"); preview.Code != "plan_ready" || preview.Planned != 1 || preview.Dispatched != 0 || preview.Observation.QuotaLow {
		t.Fatal("count deficit alongside unsupported quota", preview)
	}
	r = act("automatic")
	if r.Code != "count_satisfied_quota_unsupported" || r.Accepted != 1 || r.Observation.Normal != 0 || *r.InitialObservation.ObservedRecords != 2 || *r.Observation.ObservedRecords != 3 {
		t.Fatal("project record count ignored upload bindings", r, r.Observation)
	}
	p.TargetCount = 2
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	if preview := act("preview"); preview.Code != "count_satisfied_quota_unsupported" || preview.Planned != 0 || preview.Observation.QuotaAvailability != "unsupported" {
		t.Fatal("three visible project accounts reached target two", preview)
	}
	p.CountEnabled = false
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"preview", "automatic"} {
		if r := act(action); r.Code != "quota_unsupported" || r.Planned != 0 || r.Dispatched != 0 || len(r.Claims) != 0 {
			t.Fatal("quota-only policy claimed stock without a measured deficit", r)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if writes != 3 {
		t.Fatal(writes)
	}
	var unused int
	for _, item := range items {
		current, err := x.repo.Get(t.Context(), item.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.State == "available" {
			unused++
		}
	}
	if unused != 1 {
		t.Fatal("unused stock was consumed", unused)
	}
}

func TestInterruptedClaimAndIntentCanBeClosedWithoutRemoteAccess(t *testing.T) {
	for _, state := range []string{"claimed", "dispatching"} {
		t.Run(state, func(t *testing.T) {
			x := setup(t)
			item := x.add(t, 1, false)[0]
			claimed, err := x.repo.ClaimSelected(t.Context(), "cpa", x.c.BaseURL, x.c.Version, x.p.Revision, newID(), selections(item)[0])
			if err != nil {
				t.Fatal(err)
			}
			if state == "dispatching" {
				claimed, err = x.repo.Transition(t.Context(), item.ID, claimed.OperationID, inventory.Update{State: "dispatching", Code: "upload_intent", Binding: "old-operation", Digest: strings.Repeat("b", 64)})
				if err != nil {
					t.Fatal(err)
				}
			}
			release, err := x.svc.lock("cpa", "run")
			if err != nil {
				t.Fatal(err)
			}
			_, busy := x.svc.Recover(t.Context(), claimed)
			release()
			if !errors.Is(busy, ErrBusy) {
				t.Fatal("active operation was released", busy)
			}
			x.f.err = remote.ErrManagementForbidden
			recovered, err := x.svc.Recover(t.Context(), claimed)
			want := "pending"
			if state == "dispatching" {
				want = "upload_unknown"
			}
			if err != nil || recovered.State != want || x.f.creates != 0 {
				t.Fatal("could not recover stale operation offline", recovered.State, err)
			}
			changes, err := x.repo.Remove(t.Context(), selections(recovered))
			if err != nil || changes[0].Code != "LOCAL_REMOVED" || x.f.deletes != 0 {
				t.Fatal(changes, err)
			}
		})
	}
}

func TestUnsentManualUploadRestoresSelection(t *testing.T) {
	for _, stage := range []string{"cancel before send", "connection refused"} {
		t.Run(stage, func(t *testing.T) {
			x := setup(t)
			item := x.add(t, 1, false)[0]
			var writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { writes.Add(1) }))
			defer srv.Close()
			var err error
			x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: srv.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := "upload_unsent"
			if stage == "connection refused" {
				srv.Close()
			} else {
				want = "paused"
				x.svc.deps.Quality = func(context.Context, inventory.Item, map[string]any, func() error, func(string) error) (func() error, error) {
					return func() error { return context.Canceled }, nil
				}
			}
			r := x.manual(t, "sub2api", newID(), selections(item))
			got, err := x.repo.Get(t.Context(), item.ID)
			if err != nil || got.State != "pending" || r.Code != want || r.Dispatched != 0 || r.Results[0].Outcome != "not_sent" || writes.Load() != 0 {
				t.Fatal("unsent submission consumed an item", r, got.State, err)
			}
		})
	}
}

func TestInterruptedBatchPreservesDeliveryAfterLocalRemoval(t *testing.T) {
	for _, tc := range []struct {
		status        int
		code, outcome string
		pending       int
	}{
		{http.StatusUnauthorized, "management_unauthorized", "rejected", 0},
		{http.StatusInternalServerError, "upload_result_unknown", "unknown", 1},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			x := setup(t)
			item := x.add(t, 1, false)[0]
			op := newID()
			var posts atomic.Int32
			var started Run
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if err := read(x.svc.runPath("sub2api", op), &started); err != nil {
					t.Error(err)
				}
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			var err error
			x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			selected := selections(item)
			run := x.manual(t, "sub2api", op, selected)
			if run.Code != tc.code || run.Results[0].Outcome != tc.outcome || started.Results[0].OperationID != run.Results[0].OperationID {
				t.Fatal(run, started)
			}

			// Recreate a crash after the item result was durable, before the
			// final global run receipt. A later local operation keeps the ID.
			if err := commit(t.Context(), x.svc.runPath("sub2api", op), started); err != nil {
				t.Fatal(err)
			}
			current, err := x.repo.Get(t.Context(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			removed, err := x.repo.Remove(t.Context(), selections(current))
			if err != nil || removed[0].Code != "LOCAL_REMOVED" {
				t.Fatal(removed, err)
			}
			old := x.svc
			if err := old.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			// Receipt lookup has no vault key and no live management client.
			x.repo = inventory.NewMetadata(old.dataRoot)
			x.svc, err = New(old.dataRoot, x.repo, old.deps)
			if err != nil {
				t.Fatal(err)
			}
			rows, _, err := x.svc.Runs("sub2api", op, 1, 1)
			if err != nil || len(rows) != 1 || rows[0].Results[0].Outcome != tc.outcome || posts.Load() != 1 {
				t.Fatal("read-only lookup did not restore the original outcome", rows, err)
			}
			if _, err := x.repo.Download(t.Context(), item.ID, true); !errors.Is(err, inventory.ErrNotFound) {
				t.Fatal("deleted material returned", err)
			}
			replay := x.manual(t, "sub2api", op, selected)
			row := replay.Results[0]
			if row.Code != tc.code || row.Outcome != tc.outcome || replay.Dispatched != 1 || replay.Pending != tc.pending || replay.Remaining != 0 || posts.Load() != 1 {
				t.Fatalf("after removal: code=%s outcome=%s dispatched=%d pending=%d remaining=%d posts=%d", row.Code, row.Outcome, replay.Dispatched, replay.Pending, replay.Remaining, posts.Load())
			}
		})
	}
}

func TestRefusedCrossTargetRetryKeepsOriginalProjectAndBothReceipts(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, true)[0]
	ctx := t.Context()
	firstID, secondID := newID(), newID()
	first := x.manual(t, "cpa", firstID, selections(item))
	if first.Accepted != 1 || x.f.creates != 1 {
		t.Fatal(first)
	}
	item, err := x.repo.Get(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	original := x.c
	var attempts atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Error(r.Method)
		}
		attempts.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer target.Close()
	x.c.BaseURL = target.URL
	x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: target.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	retry := x.manual(t, "sub2api", secondID, selections(item))
	if retry.Code != "management_forbidden" || retry.Results[0].Outcome != "rejected" || attempts.Load() != 1 {
		t.Fatal(retry)
	}
	old := x.svc
	if err := old.Close(ctx); err != nil {
		t.Fatal(err)
	}
	x.c = original
	x.svc, err = New(old.dataRoot, inventory.NewMetadata(old.dataRoot), old.deps)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Run{first, retry} {
		got, _, err := x.svc.Runs(r.Target, r.OperationID, 1, 1)
		if err != nil || len(got) != 1 || got[0].Results[0] != r.Results[0] {
			t.Fatal(got, err)
		}
	}
	owner, err := x.svc.repo.Get(ctx, item.ID)
	if err != nil || owner.OperationID != first.Results[0].OperationID || owner.RemoteID != first.Results[0].RemoteID || owner.Target != "cpa" || owner.Actions.Activate {
		t.Fatal(owner.State, owner.Target, err)
	}
	saveSource(t, x, SourceProject)
	obs := x.act(t, "observe")
	if obs.Observation == nil || obs.Observation.Normal != 1 || x.f.creates != 1 || attempts.Load() != 1 {
		t.Fatal(obs, attempts.Load())
	}
}
