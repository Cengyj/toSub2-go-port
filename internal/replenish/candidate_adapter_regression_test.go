package replenish

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

// Exercise the actual adapters and production policy entry points. The CPA
// usage endpoint is read-only despite using POST and has a separate counter.
type candidateHTTPPool struct {
	mu                                  sync.Mutex
	files                               map[string]map[string]any
	rows                                []map[string]any
	blocked                             map[string]bool
	creates, deletes, lists, quotaReads int
	emails                              []string
	hide, lose                          bool
}

type candidateHTTPCounts struct {
	creates, deletes, quotaReads int
	emails                       []string
}

func (p *candidateHTTPPool) counts() candidateHTTPCounts {
	p.mu.Lock()
	defer p.mu.Unlock()
	return candidateHTTPCounts{p.creates, p.deletes, p.quotaReads, slices.Clone(p.emails)}
}

func (p *candidateHTTPPool) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.Method + " " + r.URL.Path {
	case "GET /v8/management/credentials":
		p.lists++
		rows := slices.Clone(p.rows)
		if !p.hide {
			for name, file := range p.files {
				rows = append(rows, map[string]any{"name": name, "note": file["note"], "auth_index": file["note"],
					"type": "codex", "provider": "codex", "account_type": "oauth", "status": "active", "disabled": false, "unavailable": false,
					"source": "file", "email": file["email"], "id_token": map[string]any{"chatgpt_account_id": file["account_id"]},
					"quota_blocked": p.blocked[file["email"].(string)]})
			}
		}
		reply(map[string]any{"page": 1, "page_size": 100, "total": len(rows), "has_more": false, "observed_at": time.Now().UTC(), "files": rows})
	case "GET /v8/management/credentials/download":
		file := p.files[r.URL.Query().Get("name")]
		if file == nil {
			w.WriteHeader(http.StatusNotFound)
			reply(map[string]string{"error": "file not found"})
		} else {
			reply(file)
		}
	case "POST /v8/management/requests/api-call":
		p.quotaReads++
		var req map[string]any
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("malformed quota request")
			return
		}
		var file map[string]any
		for _, candidate := range p.files {
			if candidate["note"] == req["auth_index"] {
				file = candidate
				break
			}
		}
		if file == nil {
			t.Error("unexpected probe of blocked external row")
			return
		}
		body, _ := json.Marshal(map[string]any{"user_id": file["chatgpt_user_id"], "account_id": file["account_id"], "email": file["email"], "plan_type": "plus",
			"rate_limit": map[string]any{"allowed": true, "limit_reached": false,
				"primary_window":   map[string]any{"limit_window_seconds": 18000, "used_percent": 20},
				"secondary_window": map[string]any{"limit_window_seconds": 604800, "used_percent": 80}}})
		reply(map[string]any{"status_code": 200, "body": string(body), "header": map[string][]string{"Date": {time.Now().UTC().Format(http.TimeFormat)}}})
	case "POST /v8/management/credentials":
		var file map[string]any
		if json.NewDecoder(r.Body).Decode(&file) != nil {
			t.Error("malformed create request")
			return
		}
		p.creates++
		p.emails = append(p.emails, file["email"].(string))
		p.files[r.URL.Query().Get("name")] = file
		reply(map[string]string{"status": "ok"})
	case "GET /api/v1/admin/accounts":
		p.lists++
		rows := p.rows
		if p.hide {
			rows = []map[string]any{}
		}
		reply(map[string]any{"code": 0, "data": map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": rows}})
	case "POST /api/v1/admin/accounts/import/codex-session":
		var body struct {
			Notes       string
			Credentials map[string]any
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.Notes == "" {
			t.Error("missing import operation binding")
			return
		}
		p.creates++
		id := p.creates
		p.rows = append(p.rows, map[string]any{"id": id, "notes": body.Notes, "type": "oauth", "platform": "openai", "status": "active", "schedulable": true, "group_ids": []int{}})
		if p.lose {
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
			return
		}
		reply(map[string]any{"code": 0, "data": map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0, "items": []any{map[string]any{"index": 1, "action": "created", "account_id": id}}}})
	default:
		if r.Method == http.MethodDelete {
			p.deletes++
		}
		t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func candidateAdapter(t *testing.T, x *fixture, target string) *candidateHTTPPool {
	t.Helper()
	pool := &candidateHTTPPool{files: map[string]map[string]any{}, rows: []map[string]any{}, blocked: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { pool.serve(t, w, r) }))
	t.Cleanup(server.Close)
	x.c.BaseURL = server.URL
	var err error
	if target == "cpa" {
		x.c.Adapter, err = remote.NewCPA(cpa.Config{BaseURL: server.URL, APIKey: "fixture-cpa"})
	} else {
		x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
	}
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func candidatePolicy(t *testing.T, x *fixture, target string, quota bool) Policy {
	t.Helper()
	p, err := x.svc.policy(target)
	if err != nil {
		t.Fatal(err)
	}
	p.Enabled, p.CountEnabled, p.QuotaEnabled, p.CleanupEnabled = true, true, quota, false
	p.TargetCount, p.ThresholdPercent, p.RoundLimit, p.CooldownMinutes, p.ConfigRevision = 1, 10, 1, 0, x.c.Revision
	p, err = x.svc.Save(t.Context(), target, p)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func scheduledCandidateRun(t *testing.T, x *fixture, target string) Run {
	t.Helper()
	var schedule targetSchedule
	x.svc.runScheduled(t.Context(), target, &schedule)
	ref, err := x.svc.inspectionReference(target)
	if err != nil || ref.OperationID == "" {
		t.Fatal("scheduler did not admit the due round", err)
	}
	run, err := x.svc.readRun(target, ref.OperationID)
	if err != nil || run.Action != "auto-maintain" || !run.Scheduled {
		t.Fatal("missing scheduled receipt", run.Action, err)
	}
	return run
}

func TestCPAActualAdapterSkipsDuplicateHead(t *testing.T) {
	for _, action := range []string{"execute", "scheduled"} {
		t.Run(action, func(t *testing.T) {
			x := setup(t)
			items := x.add(t, 2, true)
			slices.SortFunc(items, inventory.CompareCandidates)
			pool := candidateAdapter(t, x, "cpa")
			pool.mu.Lock()
			pool.rows = []map[string]any{{"name": "external.json", "auth_index": "external", "type": "codex", "provider": "codex", "account_type": "oauth", "status": "active", "disabled": false, "quota_blocked": true, "email": items[0].Email, "id_token": map[string]string{"chatgpt_account_id": items[0].Workspace}}}
			pool.mu.Unlock()
			p := candidatePolicy(t, x, "cpa", false)
			plan, err := x.svc.Act(t.Context(), "cpa", "preview", newID(), p.Revision, x.c.Revision)
			if err != nil || plan.Planned != 1 || pool.counts().creates != 0 || pool.counts().quotaReads != 0 || len(plan.CandidatePlan) != 1 || plan.CandidatePlan[0].ID != items[1].ID {
				t.Fatal("preview", plan.Code, plan.Planned, err)
			}
			var run Run
			if action == "scheduled" {
				run = scheduledCandidateRun(t, x, "cpa")
			} else {
				run, err = x.svc.Act(t.Context(), "cpa", action, newID(), p.Revision, x.c.Revision)
			}
			if err != nil || run.Accepted != 1 || pool.counts().creates != 1 || pool.counts().deletes != 0 || !slices.Equal(pool.counts().emails, []string{items[1].Email}) {
				t.Fatalf("duplicate head blocked independent stock: creates=%d deletes=%d accepted=%d code=%s err=%v", pool.counts().creates, pool.counts().deletes, run.Accepted, run.Code, err)
			}
		})
	}
}

func TestCPAActualAdapterQuotaBlockedHistoryIndependent(t *testing.T) {
	for _, history := range []string{"quota_pending", "verified"} {
		for _, quota := range []bool{true, false} {
			t.Run(history+"/quota="+strconv.FormatBool(quota), func(t *testing.T) {
				x := setup(t)
				items := x.add(t, 2, true)
				pool := candidateAdapter(t, x, "cpa")
				p := candidatePolicy(t, x, "cpa", quota)
				original := x.manual(t, "cpa", newID(), selections(items[0]))
				if original.Accepted != 1 {
					t.Fatal("initial upload", original.Code)
				}
				old, err := x.repo.Get(t.Context(), items[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				if old.State != history {
					old, err = x.repo.Transition(t.Context(), old.ID, old.OperationID, inventory.Update{State: history, Code: "fixture_history"})
					if err != nil {
						t.Fatal(err)
					}
				}
				pool.mu.Lock()
				pool.blocked[old.Email] = true
				pool.mu.Unlock()
				p.PreUploadReview = PreUploadReview{Enabled: true, Count: 1, IntervalSeconds: 1}
				p, err = x.svc.Save(t.Context(), "cpa", p)
				if err != nil {
					t.Fatal(err)
				}
				plan, err := x.svc.Act(t.Context(), "cpa", "preview", newID(), p.Revision, x.c.Revision)
				if err != nil || plan.Planned != 1 || plan.InitialObservation.Normal != 0 || plan.InitialObservation.Percent != 0 || pool.counts().creates != 1 {
					t.Fatal("independent preview", plan.Code, plan.Planned, err)
				}
				var observed storedObservation
				if err := read(x.svc.path("cpa", "observation"), &observed); err != nil || len(observed.Summary.Records) != 1 {
					t.Fatal("missing blocked observation", err)
				}
				row := observed.Summary.Records[0]
				if row.Reason != "remote_quota_blocked" || row.State != remote.Limited || row.UpstreamStatus != 0 {
					t.Fatal("fabricated upstream evidence", row)
				}
				run := scheduledCandidateRun(t, x, "cpa")
				if err != nil || run.Accepted != 1 || pool.counts().creates != 2 || pool.counts().deletes != 0 || len(run.Claims) != 1 || run.Claims[0].ID != items[1].ID {
					t.Fatalf("history=%s quota=%v creates=%d deletes=%d accepted=%d code=%s err=%v", history, quota, pool.counts().creates, pool.counts().deletes, run.Accepted, run.Code, err)
				}
				if _, err = x.svc.Act(t.Context(), "cpa", "auto-maintain", run.OperationID, p.Revision, x.c.Revision); err != nil || pool.counts().creates != 2 || pool.counts().deletes != 0 {
					t.Fatal("replayed operation wrote remotely", err)
				}
			})
		}
	}
}

func TestSub2ActualAdapterHistoricalReceiptAllowsIndependentCandidate(t *testing.T) {
	for _, mode := range []string{"saved absent", "response lost", "old marker", "removed reimport unknown"} {
		t.Run(mode, func(t *testing.T) {
			x := setup(t)
			items := x.add(t, 2, true)
			pool := candidateAdapter(t, x, "sub2api")
			p := candidatePolicy(t, x, "sub2api", false)
			material, err := x.repo.Download(t.Context(), items[0].ID, false)
			if err != nil {
				t.Fatal(err)
			}
			lost := mode == "response lost" || mode == "removed reimport unknown"
			pool.mu.Lock()
			pool.hide, pool.lose = mode != "old marker", lost
			pool.mu.Unlock()
			original := x.manual(t, "sub2api", newID(), selections(items[0]))
			if pool.counts().creates != 1 || !lost && original.Accepted != 1 {
				t.Fatal("initial upload", original.Code)
			}
			pool.mu.Lock()
			pool.lose = false
			pool.mu.Unlock()
			if mode == "removed reimport unknown" {
				old, err := x.repo.Get(t.Context(), items[0].ID)
				if err != nil || old.State != "upload_unknown" {
					t.Fatal("missing unknown grant", old.State, err)
				}
				if changes, err := x.repo.Remove(t.Context(), selections(old)); err != nil || changes[0].Code != "LOCAL_REMOVED" {
					t.Fatal("remove unknown grant", changes, err)
				}
				batch, err := x.repo.Import(t.Context(), newID(), []inventory.File{{Name: "same-original-material.json", Data: material}})
				if err != nil || len(batch.Results) != 1 || batch.Results[0].ID != old.ID {
					t.Fatal("reimport original grant", batch, err)
				}
				restored, err := x.repo.Get(t.Context(), old.ID)
				if err != nil || restored.State != "upload_unknown" || restored.Generation != old.Generation || restored.OperationID != old.OperationID {
					t.Fatal("reimport lost original fence", restored.State, err)
				}
			}
			if mode == "old marker" {
				pool.mu.Lock()
				pool.rows[0]["notes"], pool.rows[0]["status"] = "operator replaced marker", "error"
				pool.mu.Unlock()
			}
			previous := x.svc
			if err := previous.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			x.svc, err = New(previous.dataRoot, x.repo, previous.deps)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = x.svc.Close(context.Background()) })
			plan, err := x.svc.Act(t.Context(), "sub2api", "preview", newID(), p.Revision, x.c.Revision)
			if err != nil || plan.Planned != 1 || pool.counts().creates != 1 {
				t.Fatal("history blocked preview", plan.Code, plan.Planned, err)
			}
			run := scheduledCandidateRun(t, x, "sub2api")
			if err != nil || run.Accepted != 1 || pool.counts().creates != 2 || pool.counts().deletes != 0 || len(run.Claims) != 1 || run.Claims[0].ID != items[1].ID {
				t.Fatalf("mode=%s creates=%d deletes=%d accepted=%d code=%s err=%v", mode, pool.counts().creates, pool.counts().deletes, run.Accepted, run.Code, err)
			}
			if _, err = x.svc.Act(t.Context(), "sub2api", "auto-maintain", run.OperationID, p.Revision, x.c.Revision); err != nil || pool.counts().creates != 2 || pool.counts().deletes != 0 {
				t.Fatal("replayed operation wrote remotely", err)
			}
			if _, err = x.svc.ManualUpload(t.Context(), "sub2api", original.OperationID, original.PolicyRevision, original.ConfigRevision, selections(items[0])); err != nil || pool.counts().creates != 2 || pool.counts().deletes != 0 {
				t.Fatal("original operation wrote remotely", err)
			}
		})
	}
}
