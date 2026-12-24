package replenish

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
	"tosub2-go-port/internal/sub2api"

	remote "tosub2-go-port/internal/inventoryremote"
)

func TestSub2CountExcludesUnusableAccounts(t *testing.T) {
	now := time.Now().UTC()
	on, off := true, false
	for _, tc := range []struct {
		name, status string
		schedulable  *bool
		complete     bool
		count        int
	}{
		{"active", "active", &on, true, 2},
		{"active legacy without scheduling field", "active", nil, true, 2},
		{"401 account in error", "error", &on, true, 1},
		{"inactive", "inactive", &on, true, 1},
		{"disabled", "disabled", nil, true, 1},
		{"expired", "expired", &on, true, 1},
		{"scheduling disabled", "active", &off, true, 1},
		{"missing status", "", &on, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []remote.Record{
				{InScope: true, State: remote.Unknown, Account: &remote.AccountSettings{Status: "active", Schedulable: &on}},
				{InScope: true, State: remote.Unknown, Account: &remote.AccountSettings{Status: tc.status, Schedulable: tc.schedulable}},
				{InScope: false, State: remote.Unknown, Account: &remote.AccountSettings{Status: "active", Schedulable: &on}},
			}
			p := DefaultPolicy()
			p.TargetCount, p.QuotaEnabled = 2, true
			s := Evaluate(p, remote.Observation{Complete: true, ObservedAt: now, IdentitiesRedacted: true, Records: rows}, now)
			if s.policyCount() != tc.count || s.CountComplete != tc.complete || s.CountLow != (tc.complete && tc.count < 2) || s.Normal != 0 || s.ObservedRecords == nil || *s.ObservedRecords != 2 {
				t.Fatalf("wrong usable count: %+v", s)
			}
			if tc.complete && tc.count < 2 && s.Reason != "count_low" {
				t.Fatal("unknown quota must not hide a known count deficit", s.Reason)
			}
		})
	}
}

func TestSub2QuotaExcludesUnusableAccounts(t *testing.T) {
	on := true
	p := DefaultPolicy()
	p.TargetCount, p.QuotaEnabled, p.ThresholdPercent = 2, true, 15
	good := record("1", 500)
	good.State, good.Account = remote.Unknown, &remote.AccountSettings{Status: "active", Schedulable: &on}
	good.Short.Source, good.Week.Source = remote.Sub2QuotaSnapshotSource, remote.Sub2QuotaSnapshotSource
	bad := good
	bad.RemoteID, bad.QuotaID, bad.Account = "2", "different-owner", &remote.AccountSettings{Status: "error", Schedulable: &on}
	bad.Short, bad.Week = remote.Window{Status: "unknown"}, remote.Window{Status: "unknown"}
	o := remote.Observation{Complete: true, ObservedAt: time.Now().UTC(), IdentitiesRedacted: true, Records: []remote.Record{good, bad}}
	s := Evaluate(p, o, time.Now())
	if s.policyCount() != 1 || s.Percent != 5 || !s.QuotaComplete || !s.CountLow || !s.QuotaLow || s.Reason != "count_and_quota_low" {
		t.Fatalf("unusable account polluted quota: %+v", s)
	}
}

// Exercise the real scoped adapter: account status drives demand, while an
// upload receipt and its binding control whether another write is permitted.
func TestSub2CountGapWithErrorAccount(t *testing.T) {
	for _, mode := range []string{"automatic", "response lost", "manually filled"} {
		t.Run(mode, func(t *testing.T) {
			x := setup(t)
			items := x.add(t, 2, true)
			var mu sync.Mutex
			posts, deletes := 0, 0
			rows := []map[string]any{
				{"id": 1, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}},
				{"id": 2, "type": "oauth", "platform": "openai", "status": "error", "schedulable": false, "group_ids": []int{}},
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
				case "POST /api/v1/admin/accounts/import/codex-session":
					posts++
					var body struct{ Notes string }
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.Notes == "" {
						t.Error("missing upload binding")
						return
					}
					rows = append(rows, map[string]any{"id": 3, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}, "notes": body.Notes})
					if mode == "response lost" {
						conn, _, err := w.(http.Hijacker).Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						_ = conn.Close()
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0, "items": []any{map[string]any{"index": 1, "action": "created", "account_id": 3}}}})
				default:
					if r.Method == http.MethodDelete {
						deletes++
					}
					t.Error("unexpected request", r.Method, r.URL.Path)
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
			p.Enabled, p.QuotaEnabled, p.TargetCount, p.CooldownMinutes, p.ConfigRevision = true, true, 2, 0, x.c.Revision
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			act := func(action, id string) Run {
				t.Helper()
				run, err := x.svc.Act(t.Context(), "sub2api", action, id, p.Revision, x.c.Revision)
				if err != nil {
					t.Fatal(err)
				}
				return run
			}
			preview := act("preview", newID())
			if preview.Code != "plan_ready" || preview.Planned != 1 || preview.Observation.policyCount() != 1 || *preview.Observation.ObservedRecords != 2 || preview.Trigger != "count_low" {
				t.Fatal("bad mixed-status plan", preview)
			}
			if mode == "manually filled" {
				manual := x.manual(t, "sub2api", newID(), selections(items[0]))
				if manual.Accepted != 1 {
					t.Fatal(manual)
				}
			}
			operation := newID()
			run := act("automatic", operation)
			wantAccepted := 1
			if mode == "manually filled" {
				wantAccepted = 0
			}
			if mode == "response lost" {
				if run.Dispatched != 1 || run.Accepted != 1 || run.Pending != 0 || run.Code != "remote_binding_confirmed" ||
					len(run.Results) != 1 || run.Results[0].Outcome != "unknown" || run.Results[0].Code != "upload_result_unknown" {
					t.Fatal("lost response", run)
				}
				_ = act("automatic", operation)
				// Restart and read the original result. Neither can resubmit.
				old := x.svc
				if err := old.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				x.svc, err = New(old.dataRoot, x.repo, old.deps)
				if err != nil {
					t.Fatal(err)
				}
				_ = act("automatic", operation)
				_ = act("observe", newID())
			} else if run.Code != "count_satisfied_quota_unsupported" || run.Accepted != wantAccepted || run.Observation.policyCount() != 2 || *run.Observation.ObservedRecords != 3 {
				t.Fatal("did not stop at usable target", run)
			}
			if next := act("automatic", newID()); next.Dispatched != 0 || next.Code != "count_satisfied_quota_unsupported" || next.Observation.policyCount() != 2 {
				t.Fatal("extra replenishment after target reached", next)
			}
			mu.Lock()
			defer mu.Unlock()
			if posts != 1 || deletes != 0 {
				t.Fatalf("writes: creates=%d deletes=%d", posts, deletes)
			}
		})
	}
}
