package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

// Both services share one address and always list an empty pool. Record the
// identity in each actual create request, independently of the local receipts.
func poolAccountSwitchRemote(t *testing.T) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var writes []string
	files := make(map[string]map[string]any)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Query().Get("name")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			writeScopedList(w)
		case "GET /v8/management/credentials":
			_ = json.NewEncoder(w).Encode(map[string]any{"page": 1, "page_size": 100, "total": 0,
				"has_more": false, "observed_at": time.Now().UTC(), "files": []any{}})
		case "GET /v8/management/credentials/download":
			if files[name] == nil {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"file not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(files[name])
		case "POST " + scopedImportEndpoint, "POST /v8/management/credentials":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid upload")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.URL.Path == scopedImportEndpoint {
				content, _ := body["content"].(string)
				var account struct{ Email string }
				if body["update_existing"] != false || json.Unmarshal([]byte(content), &account) != nil {
					t.Error("expected a create-only import")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				writes = append(writes, "sub2api/"+account.Email)
				writeScopedReceipt(w, "created", 42)
				return
			}
			email, _ := body["email"].(string)
			writes = append(writes, "cpa/"+email)
			files[name] = body
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		default:
			t.Error("unexpected management request", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(remote.Close)
	return remote.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(writes)
	}
}

func TestPoolAccountDeliverySurvivesTargetSwitch(t *testing.T) {
	for _, pair := range [][2]string{{"sub2api", "cpa"}, {"cpa", "sub2api"}} {
		for _, action := range []string{"auto-maintain", "execute"} {
			t.Run(pair[0]+"-to-"+pair[1]+"/"+action, func(t *testing.T) {
				testPoolAccountTargetSwitch(t, pair[0], pair[1], action)
			})
		}
	}
}

func testPoolAccountTargetSwitch(t *testing.T, first, next, action string) {
	ctx := t.Context()
	s, _, logins := newPoolAccountSourceFixture(t, first)
	url, writes := poolAccountSwitchRemote(t)
	connectSharedMonitors(t, s, url, url)
	s.poolMonitorGate.Store(&poolMonitorGate{})
	s.initializePoolMonitor()
	s.jobs.SetAutomaticChildGuard(s.guardPoolPipelineChild)

	publish := func(target string, enabled bool) {
		t.Helper()
		body := pipelinePoolPolicyBody(t, s, target, enabled)
		p := body["inventoryPolicy"].(replenish.Policy)
		p.Enabled, p.CountEnabled, p.QuotaEnabled, p.CleanupEnabled = true, true, false, false
		p.SourcePreference, p.TargetCount, p.RoundLimit, p.TotalLimit, p.CooldownMinutes = replenish.AccountsFirst, 2, 1, 4, 0
		body["inventoryPolicy"] = p
		a := body["automationPolicy"].(poolAutomationPolicy)
		a.AutoReloginEnabled, a.ReloginFirst = false, true
		body["automationPolicy"] = a
		if view := applyPoolV3(t, s, body); view.Target != target || view.Enabled != enabled {
			t.Fatal("wrong published monitor target or master switch")
		}
	}
	tick := func(target string) string {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
			if err := s.poolPipeline.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			doc, err := s.poolPipeline.readDocument(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if doc.Current == nil && doc.Last != nil && doc.Last.Configuration.Target == target {
				return doc.Last.Maintenance.OperationID
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("scheduled cycle did not settle", target)
		return ""
	}
	checkReceipt := func(target, id, action string, want *jobs.Job) {
		t.Helper()
		run, err := s.replenish.RunReceipt(ctx, target, id)
		if err != nil || !run.Settled() || run.Action != action || run.Dispatched != 1 || run.Accepted != 1 || len(run.AccountAttempts) != 1 {
			t.Fatalf("%s: receipt code=%s dispatched=%d accepted=%d err=%v", target, run.Code, run.Dispatched, run.Accepted, err)
		}
		attempt := run.AccountAttempts[0]
		if attempt.JobID != want.ID || attempt.TransferPending || attempt.Delivery.Outcome != "saved" ||
			attempt.Delivery.Email != want.Email || attempt.Delivery.Instance != url {
			t.Errorf("%s: unexpected delivery for job %s, want %s", target, attempt.JobID, want.ID)
		}
		child, err := s.jobs.AutomaticChild(ctx, jobs.AutomationRef{CycleID: id, ChildID: attempt.ChildID,
			Purpose: jobs.AutomaticPurposeReplenishAccount, Target: target, ConfigRevision: run.ConfigRevision, PolicyRevision: run.PolicyRevision})
		if err != nil || !child.ConfirmedTerminal() || !child.AuthorizationSaved || child.JobID != want.ID || child.OAuthResultID != attempt.AuthorizationID {
			t.Errorf("%s: expected a confirmed login for %s, got %s, err=%v", target, want.ID, child.JobID, err)
		}
	}
	checkWork := func(want ...string) {
		t.Helper()
		if got := writes(); int(logins.Load()) != len(want) || !slices.Equal(got, want) {
			t.Fatalf("logins=%d writes=%v, want one login per write in %v", logins.Load(), got, want)
		}
	}

	publish(first, true)
	b := importPoolSourceAccount(t, s, "switch-b", nil)
	a := importPoolSourceAccount(t, s, "switch-a", nil)
	s.jobs.Start()
	checkReceipt(first, tick(first), "auto-maintain", a)
	checkWork(first + "/" + a.Email)

	publish(next, action == "auto-maintain")
	// Ordering must not hide a missing exclusion by promoting B on its own.
	if order := s.jobs.ReplenishmentAccounts(next); len(order) != 2 || order[0].ID != a.ID || order[1].ID != b.ID {
		t.Fatal("expected A before B ahead of history filtering")
	}
	policy, err := s.replenish.ExportPolicy(next)
	if err != nil {
		t.Fatal(err)
	}
	act := func(kind string) replenish.Run {
		t.Helper()
		run, err := s.replenish.Act(ctx, next, kind, "switch-"+kind, policy.Revision, s.inventoryConnection(next).Revision)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	preview := act("preview")
	if len(preview.AccountAttempts) != 0 || preview.Dispatched != 0 || preview.Accepted != 0 {
		t.Fatal("preview started work")
	}
	checkWork(first + "/" + a.Email)
	if len(preview.AccountPlan) != 1 || preview.AccountPlan[0].JobID != b.ID {
		t.Error("preview must select only B")
	}

	var id string
	if action == "auto-maintain" {
		id = tick(next)
	} else {
		run := act("execute")
		id = run.OperationID
		for deadline := time.Now().Add(15 * time.Second); run.Code == "waiting_account" && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
			run, err = s.replenish.Continue(ctx, next, id)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	checkReceipt(next, id, action, b)
	checkWork(first+"/"+a.Email, next+"/"+b.Email)
}
