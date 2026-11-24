package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

type scopedGroupFixture struct {
	fixtureRemote
}

func (f *scopedGroupFixture) Observe(context.Context, int64) (remote.Observation, error) {
	o := observation(nil)
	o.IdentitiesRedacted = true
	o.ScopeMismatch = &remote.ScopeMismatch{Visible: 1, Realtime: 4, RealtimeOnly: 3}
	return o, nil
}

func TestScopedGroupObservationDoesNotAuthorizeInventoryDispatch(t *testing.T) {
	x := setup(t)
	stock := x.add(t, 1, true)[0]
	adapter := new(scopedGroupFixture)
	x.c.Adapter = adapter
	p := DefaultPolicy()
	p.GroupID, p.TargetCount, p.ConfigRevision = 7, 1, x.c.Revision
	p, err := x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	if err := commit(t.Context(), x.svc.path("sub2api", "management-denied"), "management_scope_unconfirmed/"+x.c.Revision); err != nil {
		t.Fatal(err)
	}
	run, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision)
	if err != nil || run.Code != "scoped_dispatch_scope_unconfirmed" || len(run.Claims) != 0 || run.Dispatched != 0 || adapter.creates != 0 {
		t.Fatalf("instance-wide check did not block execution before claim: %+v, %v", run, err)
	}
	status, err := x.svc.Status("sub2api")
	o := status.Observation
	if err != nil || o == nil || !o.Complete || !o.CountComplete || !o.CountLow || o.Normal != 0 || o.ScopeMismatch == nil || o.ScopeMismatch.RealtimeOnly != 3 {
		t.Fatalf("selected group observation or coverage evidence lost: %+v, %v", o, err)
	}
	manual, err := x.svc.ManualUpload(t.Context(), "sub2api", newID(), p.Revision, x.c.Revision, []inventory.Selection{{ID: stock.ID, Revision: stock.Revision}})
	if err != nil || manual.Code != "scoped_dispatch_scope_unconfirmed" || len(manual.Claims) != 0 || manual.Dispatched != 0 || adapter.creates != 0 {
		t.Fatalf("instance-wide check did not block manual upload before claim: %+v, %v", manual, err)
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
	if scoped, err := x.svc.scopeObservation(t.Context(), "sub2api", p, x.c, raw, nil); !errors.Is(err, ErrProjectIdentity) || scoped.Complete {
		t.Fatal("historical project upload disappeared from a redacted scope")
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
	if r := x.act(t, "execute"); r.Code != "remote_exists" || r.Dispatched != 0 {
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

func TestScopedSub2IdentityChangeStopsInventoryBeforeSend(t *testing.T) {
	x := setup(t)
	stock := x.add(t, 1, true)
	var reads, writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data map[string]any
		switch r.URL.Path {
		case "/api/v1/admin/accounts":
			rows := []any{}
			if reads.Add(1) > 1 {
				rows = append(rows, map[string]any{"id": 13, "name": "someone", "platform": "openai", "type": "oauth", "group_ids": []int{}, "notes": nil, "status": "active", "schedulable": true, "credentials": map[string]any{"model_mapping": map[string]any{}}})
			}
			data = map[string]any{"items": rows, "total": len(rows), "page": 1, "page_size": 100}
		case "/api/v1/admin/ops/account-availability":
			accounts, platforms := map[string]any{}, map[string]any{}
			if reads.Load() > 1 {
				accounts["13"] = map[string]any{"account_id": 13, "platform": "openai", "is_available": true}
				platforms["openai"] = map[string]any{"platform": "openai", "total_accounts": 1}
			}
			data = map[string]any{"enabled": true, "timestamp": time.Now().UTC(), "account": accounts, "platform": platforms}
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
	p.SourceScope, p.TargetCount, p.ConfigRevision = SourceProject, 1, x.c.Revision
	p, err = x.svc.Save(t.Context(), "sub2api", p)
	if err != nil {
		t.Fatal(err)
	}
	run, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision)
	if err != nil || writes.Load() != 0 || run.Code != "scoped_identity_unavailable" || run.Dispatched != 0 {
		t.Fatal("scope changed at send boundary", run.Code, writes.Load(), err)
	}
	for _, item := range stock {
		after, err := x.repo.Get(t.Context(), item.ID)
		if err != nil || after.State != "available" {
			t.Fatal("before-send scope rejection consumed item", err, after.State)
		}
	}
}
