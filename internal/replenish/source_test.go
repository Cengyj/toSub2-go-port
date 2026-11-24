package replenish

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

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

func TestSourceScopeAtSub2CreatePreflight(t *testing.T) {
	for _, project := range []bool{false, true} {
		name := "external row does not close gap"
		if project {
			name = "confirmed project row closes gap"
		}
		t.Run(name, func(t *testing.T) {
			x := setup(t)
			x.add(t, 1, true)
			newRow := map[string]any{"platform": "openai", "type": "oauth", "id": 13, "name": "other", "status": "active", "schedulable": true,
				"last_used_at": time.Now().UTC(),
				"credentials": map[string]any{"client_id": protocol.DefaultCodexClientID, "email": "other@example.invalid", "chatgpt_user_id": "other",
					"chatgpt_account_id": "workspace", "access_token": "fixture-access", "refresh_token": "fixture-refresh", "expires_at": "2099-01-01T00:00:00Z"}}
			var reads, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/admin/accounts" {
					t.Errorf("unexpected preflight URL %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				if r.Method == http.MethodPost {
					writes.Add(1)
					w.WriteHeader(400) // Assert the send boundary, without accepting an account.
					return
				}
				rows := []map[string]any{}
				if reads.Add(1) > 1 {
					rows = append(rows, newRow)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
					"items": rows, "total": len(rows), "pages": 1, "page": 1, "page_size": 100}})
			}))
			defer server.Close()
			x.c.BaseURL = server.URL
			var err error
			x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: "fixture"}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if project {
				marker, err := x.repo.ProjectUploadMarker(t.Context(), "sub2api", server.URL, newRow, "13")
				if err != nil || marker == "" {
					t.Fatal("missing manual project receipt", err)
				}
				newRow["extra"] = map[string]any{sub2api.ProjectMarkerField: marker}
			}
			p := DefaultPolicy()
			p.SourceScope, p.TargetCount, p.ConfigRevision = SourceProject, 1, x.c.Revision
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			run, err := x.svc.Act(t.Context(), "sub2api", "execute", newID(), p.Revision, x.c.Revision)
			if err != nil || project && (writes.Load() != 0 || run.Code != "gap_rechecked") ||
				!project && (writes.Load() != 1 || run.Code != "upload_rejected") {
				t.Fatal("create preflight", run.Code, writes.Load(), err)
			}
		})
	}
}
