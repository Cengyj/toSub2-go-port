package replenish

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

func TestSub2PolicyInheritsSavedGroupsAndRetainsHistoricalScope(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	const target = "sub2api"
	x.c.Sub2APIUpload = &sub2api.UploadOptions{GroupIDs: []int{7, 19}}
	legacy := DefaultPolicy()
	legacy.GroupID, legacy.Revision, legacy.ConfigRevision = 23, 6, x.c.Revision
	path := x.svc.path(target, "policy")
	if err := commit(ctx, path, storedPolicy{Schema: 2, Policy: legacy}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := Summary{At: time.Now().UTC(), Complete: true, SourceScope: SourceAll, Reason: "count_low"}
	last := Run{Schema: 1, OperationID: newID(), Target: target, Action: "observe", Code: old.Reason,
		PolicyRevision: legacy.Revision, ConfigRevision: x.c.Revision, PolicySnapshot: &RunPolicy{GroupID: &legacy.GroupID}, Observation: &old}
	for path, value := range map[string]any{
		x.svc.path(target, "observation"): map[string]any{"Schema": 1, "GroupID": 23, "Revision": x.c.Revision, "Summary": old},
		x.svc.path(target, "last"):        last, x.svc.runPath(target, last.OperationID): last,
	} {
		if err := commit(ctx, path, value); err != nil {
			t.Fatal(err)
		}
	}
	state, err := x.svc.Status(target)
	if err != nil || state.Policy.GroupID != 0 || state.Policy.Revision != 6 || state.Observation != nil || state.LastRun != nil {
		t.Fatal("旧策略读取或旧范围隔离失败", err)
	}
	if _, err = x.svc.Save(ctx, target, legacy); !errors.Is(err, ErrPolicy) {
		t.Fatal("旧客户端可设置独立号池", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("读取或拒绝过时请求改变了旧策略", err)
	}
	run, err := x.svc.Act(ctx, target, "observe", newID(), state.Policy.Revision, x.c.Revision)
	if err != nil || run.PolicySnapshot == nil || !slices.Equal(run.PolicySnapshot.GroupIDs, []int{7, 19}) {
		t.Fatal("新巡检遗漏当时保存的多个号池", err)
	}
	history, _, err := x.svc.Runs(target, last.OperationID, 1, 1)
	if err != nil || len(history) != 1 || history[0].PolicySnapshot == nil ||
		history[0].PolicySnapshot.GroupID == nil || *history[0].PolicySnapshot.GroupID != 23 || history[0].PolicySnapshot.GroupIDs != nil {
		t.Fatal("旧回执的号池范围丢失", err)
	}
	previous := x.c.Revision
	x.c.Revision, x.c.Sub2APIUpload.GroupIDs = "fed234", nil
	state, err = x.svc.Status(target)
	if err != nil || state.Observation != nil {
		t.Fatal("新服务配置沿用了旧观察", err)
	}
	if _, err := x.svc.Act(ctx, target, "execute", newID(), state.Policy.Revision, previous); !errors.Is(err, ErrRevision) {
		t.Fatal("过时配置可以执行", err)
	}
	state.Policy.ConfigRevision = x.c.Revision
	saved, err := x.svc.Save(ctx, target, state.Policy)
	if err != nil {
		t.Fatal(err)
	}
	var disk storedPolicy
	if err := read(path, &disk); err != nil || disk.Schema != 4 || saved.Revision != 7 || disk.Policy != saved {
		t.Fatal("保存的新版策略无法读回", err)
	}
	run, err = x.svc.Act(ctx, target, "observe", newID(), saved.Revision, x.c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	history, _, err = x.svc.Runs(target, run.OperationID, 1, 1)
	if err != nil || len(history) != 1 || history[0].PolicySnapshot == nil ||
		history[0].PolicySnapshot.GroupIDs == nil || len(history[0].PolicySnapshot.GroupIDs) != 0 || history[0].PolicySnapshot.GroupID != nil {
		t.Fatal("未分组被误存为旧版全实例", err)
	}
}

func TestSub2OAuthScopeReplacesCachedOperationsComparison(t *testing.T) {
	for _, oldCode := range []string{"management_scope_unconfirmed", "scoped_ops_required"} {
		t.Run(oldCode, func(t *testing.T) {
			x := setup(t)
			p := DefaultPolicy()
			p.TargetCount, p.ConfigRevision = 1, x.c.Revision
			p, err := x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			oldSummary := Summary{At: time.Now().UTC(), Reason: oldCode}
			if oldCode == "management_scope_unconfirmed" {
				oldSummary.ScopeMismatch = &legacyScopeMismatch{Visible: 2, Realtime: 5, RealtimeOnly: 3}
			}
			oldRun := Run{Schema: 1, OperationID: newID(), Target: "sub2api", Code: oldCode, Observation: &oldSummary}
			for path, data := range map[string]any{
				x.svc.path("sub2api", "management-denied"):   oldCode + "/" + x.c.Revision,
				x.svc.path("sub2api", "observation"):         map[string]any{"Revision": x.c.Revision, "GroupID": 7, "Summary": oldSummary},
				x.svc.path("sub2api", "last"):                oldRun,
				x.svc.runPath("sub2api", oldRun.OperationID): oldRun,
			} {
				if err := commit(t.Context(), path, data); err != nil {
					t.Fatal(err)
				}
			}
			before, err := x.svc.Status("sub2api")
			if err != nil || before.Observation != nil || before.LastRun != nil {
				t.Fatal("obsolete operations snapshot still visible on policy page", err)
			}
			x.f.rows = []remote.Record{{RemoteID: "1", InScope: true, State: remote.Unknown, Reason: "scoped_grant_redacted"}}
			run, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision)
			if err != nil || run.Code != "count_incomplete" || run.Dispatched != 0 || run.Observation == nil || !run.Observation.Complete {
				t.Fatalf("new OAuth scope not observed, run=%+v err=%v", run, err)
			}
			after, err := x.svc.Status("sub2api")
			if err != nil || after.Observation == nil || after.Observation.Unknown != 1 || after.Observation.CountComplete || after.LastRun == nil || after.LastRun.OperationID != run.OperationID {
				t.Fatal("fresh result not published", err)
			}
			history, _, err := x.svc.Runs("sub2api", oldRun.OperationID, 1, 1)
			if err != nil || len(history) != 1 || history[0].Code != oldCode || history[0].Observation == nil {
				t.Fatal("historical receipt lost", err)
			}
			if oldSummary.ScopeMismatch != nil && (history[0].Observation.ScopeMismatch == nil || *history[0].Observation.ScopeMismatch != *oldSummary.ScopeMismatch) {
				t.Fatal("historical comparison counts changed")
			}
		})
	}
}

func TestSub2OldManagementRejectionDoesNotFenceNextRun(t *testing.T) {
	for _, code := range []string{"management_denied", "management_locked"} {
		t.Run(code, func(t *testing.T) {
			x := setup(t)
			if err := commit(t.Context(), x.svc.path("sub2api", "management-denied"), code+"/"+x.c.Revision); err != nil {
				t.Fatal(err)
			}
			blocked, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), 0, x.c.Revision)
			if err != nil || blocked.Code != "inventory_empty" || blocked.Observation == nil || x.f.creates > 0 {
				t.Fatal("legacy rejection blocked the next check", blocked.Code, err)
			}
			read, err := x.svc.Act(t.Context(), "sub2api", "observe", newID(), 0, x.c.Revision)
			if err != nil || read.Code != "count_low" || read.Observation == nil || !read.Observation.Complete {
				t.Fatal("fresh explicit observation unavailable", read.Code, err)
			}
		})
	}
}

func saveSource(t *testing.T, x *fixture, scope string) {
	t.Helper()
	x.p.SourceScope = scope
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
}

func TestSourceScopeMigrationAndCache(t *testing.T) {
	x := setup(t)
	x.f.rows = []remote.Record{record("external", 1000)}
	old := x.p
	old.SourceScope = ""
	if err := commit(t.Context(), x.svc.path("cpa", "policy"), storedPolicy{Schema: 2, Policy: old}); err != nil {
		t.Fatal(err)
	}
	if got, err := x.svc.policy("cpa"); err != nil || got.SourceScope != SourceAll || got.Revision != old.Revision {
		t.Fatal("legacy policy", got, err)
	}
	r := x.act(t, "observe")
	if r.Observation.Normal != 1 || r.Observation.Percent != 10 || r.Observation.SourceScope != SourceAll {
		t.Fatal(r)
	}
	saveSource(t, x, SourceProject)
	if got, err := x.svc.Status("cpa"); err != nil || got.Observation != nil {
		t.Fatal("stale scope remained visible", got.Observation, err)
	}
	legacyClient := x.p
	legacyClient.SourceScope = ""
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", legacyClient)
	if err != nil || x.p.SourceScope != SourceProject {
		t.Fatal("legacy client changed project-only scope", err)
	}
	var stored storedPolicy
	if err = read(x.svc.path("cpa", "policy"), &stored); err != nil || stored.Schema != 3 {
		t.Fatal("downgrade would run project policy as all", err)
	}
	q := x.p
	q.SourceScope = "external"
	if _, err := x.svc.Save(t.Context(), "cpa", q); !errors.Is(err, ErrPolicy) {
		t.Fatal("unrecognized selection accepted", err)
	}
	if got, err := x.svc.policy("sub2api"); err != nil || got.SourceScope != SourceAll {
		t.Fatal("scope leaked between targets", err)
	}
	r = x.act(t, "observe")
	if r.Observation == nil || r.Observation.Normal != 0 || !r.Observation.CountLow || r.Observation.SourceScope != SourceProject {
		t.Fatal(r)
	}
	saveSource(t, x, SourceAll)
	if got, err := x.svc.Status("cpa"); err != nil || got.Observation != nil {
		t.Fatal("cached project stats reused as all", err)
	}
	records, _, err := x.svc.Runs("cpa", r.OperationID, 1, 1)
	if err != nil || len(records) != 1 || records[0].Observation.SourceScope != SourceProject {
		t.Fatal("historical run lost its original scope", err)
	}
}

func TestSourceScopeControlsDispatchAndHardLimit(t *testing.T) {
	x := setup(t)
	x.add(t, 2, true)
	x.f.rows = []remote.Record{record("other", 10000)}
	x.p.TargetCount, x.p.TotalLimit = 1, 1
	saveSource(t, x, SourceProject)
	blocked := x.act(t, "execute")
	if blocked.Code != "total_limit" || blocked.Observation.Normal != 0 || x.f.creates != 0 {
		t.Fatal(blocked)
	}
	x.p.TotalLimit++
	saveSource(t, x, SourceProject)
	r := x.act(t, "execute")
	if r.Accepted != 1 || r.Observation.Normal != 1 || r.Observation.Percent != 100 || x.f.creates != 1 || r.Code != "satisfied" {
		t.Fatal(r)
	}
	state, err := x.svc.Status("cpa")
	if err != nil || len(state.Observation.Records) != 2 || state.Observation.Records[0].InScope || !state.Observation.Records[1].InScope {
		t.Fatal("source selection discarded global collision or cap evidence", err)
	}
	verified := x.f.rows[1]
	x.f.rows[1].Binding, x.f.rows[1].Reason = "", "file_identity_unconfirmed"
	if run := x.act(t, "execute"); run.Code != "project_upload_scope_unconfirmed" || run.Observation.Complete || x.f.creates != 1 {
		t.Fatal("unreadable bound file became a zero-capacity source", run)
	}
	x.f.rows[1] = verified
	saveSource(t, x, SourceAll)
	all := x.act(t, "observe")
	if all.Observation.Normal != 2 || all.Observation.Percent != 200 {
		t.Fatal(all)
	}
}

func TestSourceScopeManualProofAndGroup(t *testing.T) {
	x := setup(t)
	manual := record("42", 700)
	a := map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": manual.Email, "chatgpt_user_id": manual.UserID,
		"chatgpt_account_id": manual.AccountID, "access_token": "synthetic-a", "refresh_token": "synthetic-r",
		"expires_at": "2099-01-01T00:00:00Z",
	}}
	var err error
	manual.ProjectMarker, err = x.repo.ProjectUploadMarker(t.Context(), "sub2api", x.c.BaseURL, a, "")
	if err != nil || manual.ProjectMarker == "" {
		t.Fatal("no synthetic manual upload receipt", err)
	}
	p := x.p
	p.SourceScope = SourceProject
	check := func(target string, rows []remote.Record, wanted int, expectedErr error) {
		t.Helper()
		raw := observation(rows)
		scoped, err := x.svc.scopeObservation(t.Context(), target, p, x.c, raw, nil)
		if !errors.Is(err, expectedErr) || expectedErr == nil && Evaluate(p, scoped, time.Now()).Normal != wanted {
			t.Fatal("scope", err, scoped)
		}
	}
	check("sub2api", []remote.Record{manual, record("third-party", 10000)}, 1, nil)
	check("cpa", []remote.Record{manual}, 0, nil)
	outside := manual
	outside.InScope = false
	check("sub2api", []remote.Record{outside}, 0, nil)
	duplicate := manual
	duplicate.RemoteID = "43"
	check("sub2api", []remote.Record{manual, duplicate}, 0, ErrProjectIdentity)
	changed := manual
	changed.UserID = "another-workspace-member"
	check("sub2api", []remote.Record{changed}, 0, ErrProjectIdentity)
	manual.ProjectMarker = ""
	check("sub2api", []remote.Record{manual}, 0, nil)
	raw := observation([]remote.Record{{RemoteID: "42", InScope: true, State: remote.Unknown}})
	raw.IdentitiesRedacted = true
	if scoped, err := x.svc.scopeObservation(t.Context(), "sub2api", p, x.c, raw, nil); err != nil || !scoped.Complete || scoped.Records[0].InScope {
		t.Fatal("a missing marker and unknown remote ID were treated as project evidence")
	}
}

func TestSub2ProjectScopeRejectsReusedIDWithAnotherUploadMarker(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	var notes atomic.Value
	var deletes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/admin/accounts/import/codex-session":
			var body struct{ Notes string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Notes == "" {
				t.Error("missing original upload binding", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			notes.Store(body.Notes)
			data = map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0,
				"items": []any{map[string]any{"index": 1, "action": "created", "account_id": 42}}}
		case "GET /api/v1/admin/accounts":
			row := map[string]any{"id": 42, "name": "same display name", "type": "oauth", "platform": "openai",
				"status": "active", "schedulable": true, "group_ids": []int{}}
			if note, _ := notes.Load().(string); note != "" {
				row["notes"] = note
			}
			data = map[string]any{"page": 1, "page_size": 100, "total": 1, "items": []any{row}}
		case "DELETE /api/v1/admin/accounts/42":
			deletes.Add(1)
			data = map[string]any{"message": "Account deleted successfully"}
		default:
			t.Error("unexpected request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer server.Close()
	adapter, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	x.c.BaseURL, x.c.Adapter = server.URL, adapter
	p := DefaultPolicy()
	p.SourceScope, p.ConfigRevision = SourceProject, x.c.Revision
	p, err = x.svc.Save(ctx, "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	item := x.add(t, 1, true)[0]
	if run := x.manual(t, "sub2api", newID(), selections(item)); run.Accepted != 1 || run.Results[0].RemoteID != "42" {
		t.Fatal("missing original account receipt", run.Code)
	}
	observe := func(t *testing.T, want bool) time.Time {
		t.Helper()
		at := observedSub2Selection(t, x, p)
		state, err := x.svc.Status("sub2api")
		if err != nil || state.Observation == nil || len(state.Observation.Records) != 1 {
			t.Fatal("missing observed account", err)
		}
		if state.Observation.Records[0].InScope != want || (state.Observation.policyCount() == 1) != want {
			t.Errorf("project membership and count do not match visible ownership: want=%v", want)
		}
		return at
	}
	refuseDelete := func(t *testing.T, at time.Time) {
		t.Helper()
		run, err := x.svc.DeleteSub2Account(ctx, newID(), p.Revision, x.c.Revision, "42", at)
		if err != nil || run.Code != "delete_account_unavailable" || run.CleanupDispatched != 0 || len(run.CleanupResults) != 1 || run.CleanupResults[0].Outcome != "not_sent" || deletes.Load() != 0 {
			t.Errorf("foreign account passed deletion preflight: code=%s deletes=%d err=%v", run.Code, deletes.Load(), err)
		}
	}
	observe(t, true)
	for _, tc := range []struct{ name, note string }{
		{"different inventory marker", "tosub2-stock-" + strings.Repeat("e", 64)},
		{"different project marker", "tosub2-upload-v1-" + strings.Repeat("e", 64)},
		{"visible unrecognized note", "edited by the target operator"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notes.Store("")
			oldSelection := observe(t, true) // Older scoped lists hid the marker.
			notes.Store(tc.note)
			refuseDelete(t, oldSelection)
			refuseDelete(t, observe(t, false))
		})
	}
}

func TestSourceScopeExcludesExistingLinkFromProject(t *testing.T) {
	x := setup(t)
	i := x.add(t, 1, true)[0]
	row := record("existing", 10000)
	row.Email, row.UserID, row.AccountID = i.Email, i.UserID, i.Workspace
	x.f.rows = []remote.Record{row}
	saveSource(t, x, SourceProject)
	if r := x.act(t, "preview"); r.Planned != 0 || r.Observation.Normal != 0 {
		t.Fatal(r)
	}
	if r := x.act(t, "execute"); r.Code != "inventory_empty" || len(r.CandidateSkips) != 1 || r.CandidateSkips[0].Code != "remote_exists" || r.Dispatched != 0 {
		t.Fatal(r)
	}
	if r := x.act(t, "observe"); r.Observation.Normal != 0 {
		t.Fatal("remote association misreported as project upload")
	}
	// The same local failure must leave the project count unknown.
	x.svc.repo = nil
	if r := x.act(t, "execute"); r.Code != "project_uploads_unavailable" || r.Observation.Complete || r.Observation.CountLow || r.Observation.QuotaLow {
		t.Fatal(r)
	}
}

func TestScopedSub2CountGapClosingStopsInventoryBeforeSend(t *testing.T) {
	for _, tc := range []struct{ status, want string }{{"active", "gap_rechecked"}, {"unrecognized", "count_incomplete"}} {
		t.Run(tc.status, func(t *testing.T) {
			x := setup(t)
			stock := x.add(t, 1, true)
			var reads, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var data map[string]any
				switch r.URL.Path {
				case "/api/v1/admin/accounts":
					rows := []any{}
					if reads.Add(1) > 1 {
						rows = append(rows, map[string]any{"id": 13, "name": "someone", "platform": "openai", "type": "oauth", "group_ids": []int{}, "notes": nil, "status": tc.status, "schedulable": true, "credentials": map[string]any{"model_mapping": map[string]any{}}})
					}
					data = map[string]any{"items": rows, "total": len(rows), "page": 1, "page_size": 100}
				default:
					writes.Add(1)
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(400)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
			}))
			defer server.Close()
			x.c.BaseURL = server.URL
			var err error
			x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: "adm_sc_aaaaaaaaaaaaaaaaaaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			p := DefaultPolicy()
			p.SourceScope, p.TargetCount, p.ConfigRevision = SourceAll, 1, x.c.Revision
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			run, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision)
			if err != nil || writes.Load() != 0 || run.Code != tc.want || run.Dispatched != 0 {
				t.Fatal("scope changed at send boundary", run.Code, writes.Load(), err)
			}
			for _, item := range stock {
				after, err := x.repo.Get(t.Context(), item.ID)
				if err != nil || after.State != "available" {
					t.Fatal("before-send scope rejection consumed item", err, after.State)
				}
			}
		})
	}
}
