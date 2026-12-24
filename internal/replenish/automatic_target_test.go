package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

func awaitAutomaticTargetEvent[T any](t *testing.T, event <-chan T) T {
	t.Helper()
	select {
	case value := <-event:
		return value
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the automatic target operation")
	}
	var zero T
	return zero
}

func TestAutomaticTargetSwitchDuringScheduledCycle(t *testing.T) {
	for _, blockedAt := range []struct {
		name, method string
		listNumber   int
		cleanup      bool
	}{
		{"GET", http.MethodGet, 1, true},
		{"GET before DELETE", http.MethodGet, 2, true},
		{"GET before POST", http.MethodGet, 2, false},
		{"DELETE", http.MethodDelete, 0, true},
		{"POST", http.MethodPost, 0, false},
	} {
		t.Run(blockedAt.name, func(t *testing.T) {
			x := setup(t)
			x.add(t, 2, true)
			// Keep CPA disabled so only the outgoing target can contact this fixture.
			x.p.Enabled = false
			if _, err := x.svc.Save(t.Context(), "cpa", x.p); err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			var blocked atomic.Bool
			var mu sync.Mutex
			var reads int
			var writes []string
			rows := []map[string]any{}
			if blockedAt.cleanup {
				rows = append(rows, map[string]any{"id": 42, "name": "old@example.invalid",
					"type": "oauth", "platform": "openai", "group_ids": []int{}, "status": "error",
					"schedulable": true, "error_message": "Authentication failed (401): synthetic"})
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var data any
				listNumber := 0
				mu.Lock()
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					reads++
					listNumber = reads
					data = map[string]any{"page": 1, "page_size": 100, "total": len(rows), "items": slices.Clone(rows)}
				case "DELETE /api/v1/admin/accounts/42":
					writes = append(writes, r.Method)
					rows = []map[string]any{}
					data = map[string]any{"message": "Account deleted successfully"}
				case "POST /api/v1/admin/accounts/import/codex-session":
					var body struct{ Notes string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Notes == "" {
						mu.Unlock()
						t.Error("upload is missing its operation binding", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					writes = append(writes, r.Method)
					id := 100 + len(writes)
					rows = append(rows, map[string]any{"id": id, "type": "oauth", "platform": "openai",
						"status": "active", "schedulable": true, "group_ids": []int{}, "notes": body.Notes})
					data = map[string]any{"total": 1, "created": 1, "updated": 0, "skipped": 0, "failed": 0,
						"items": []any{map[string]any{"index": 1, "action": "created", "account_id": id}}}
				default:
					mu.Unlock()
					t.Error("unexpected target request", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				mu.Unlock()
				if r.Method == blockedAt.method && listNumber == blockedAt.listNumber && blocked.CompareAndSwap(false, true) {
					close(entered)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
			}))
			defer server.Close()
			defer unblock()
			adapter, err := remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			x.c.BaseURL, x.c.Adapter = server.URL, adapter
			p := DefaultPolicy()
			p.Enabled, p.CleanupEnabled, p.TargetCount, p.CooldownMinutes, p.ConfigRevision = true, blockedAt.cleanup, 2, 0, x.c.Revision
			p, err = x.svc.Save(t.Context(), "sub2api", p)
			if err != nil {
				t.Fatal(err)
			}
			selected, err := x.svc.SelectAutomaticTarget(t.Context(), "sub2api", 0)
			if err != nil {
				t.Fatal(err)
			}
			controller := x.svc
			if blockedAt.method == http.MethodDelete {
				// An independent service can drain the run through its on-disk lease.
				controller, err = New(x.svc.dataRoot, x.repo, x.svc.deps)
				if err != nil {
					t.Fatal(err)
				}
				defer controller.Close(t.Context())
			}
			completed := make(chan Run, 2)
			x.svc.deps.Completed = func(run Run) { completed <- run }
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			x.svc.Start(ctx)
			awaitAutomaticTargetEvent(t, entered)

			switched := make(chan error, 1)
			go func() {
				_, err := controller.SelectAutomaticTarget(ctx, "cpa", selected.Revision)
				switched <- err
			}()
			// The selection is published before the outgoing run is drained.
			// Wait for that commit, even if the old HTTP request still owns its reply.
			path := filepath.Join(x.svc.root, "automatic-target.json")
			deadline := time.After(10 * time.Second)
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			for {
				var saved struct {
					Target   string
					Revision int64
				}
				if read(path, &saved) == nil && saved.Target == "cpa" && saved.Revision == selected.Revision+1 {
					break
				}
				select {
				case <-ticker.C:
				case <-deadline:
					t.Fatal("target selection did not reach disk while the old request was in flight")
				}
			}
			if blockedAt.method != http.MethodGet {
				select {
				case err := <-switched:
					t.Fatal("switch returned before the outgoing response was released", err)
				case <-time.After(100 * time.Millisecond):
				}
				unblock()
			}
			if err := awaitAutomaticTargetEvent(t, switched); err != nil {
				t.Fatal(err)
			}
			run := awaitAutomaticTargetEvent(t, completed)
			if run.Target != "sub2api" || run.Action != "auto-maintain" || run.FinishedAt.IsZero() || run.Code != "automatic_target_changed" || run.CleanupStage == nil || run.ReplenishStage == nil {
				t.Fatal("outgoing automatic cycle lost its original receipt", run)
			}
			var expected []string
			wantReads := 2 // The initial observation and the mutation's final preflight.
			switch blockedAt.method {
			case http.MethodGet:
				wantReads = blockedAt.listNumber
				if run.Dispatched != 0 || run.CleanupDispatched != 0 {
					t.Fatal("the canceled observation was recorded as a mutation", run)
				}
				if blockedAt.cleanup {
					if run.CleanupStage.Code != "automatic_target_changed" || run.ReplenishStage.Code != "not_attempted" {
						t.Fatal("the interrupted cleanup did not identify the target switch", run)
					}
				} else {
					if run.ReplenishStage.Code != "automatic_target_changed" || len(run.Results) != 1 || run.Results[0].Outcome != "not_sent" {
						t.Fatal("upload preflight did not report that its claim was never sent", run)
					}
					item, err := x.repo.Get(t.Context(), run.Results[0].ID)
					if err != nil || item.State != "available" {
						t.Fatal("unsent upload did not return its local credential to stock", item.State, err)
					}
				}
			case http.MethodDelete:
				expected = []string{http.MethodDelete}
				if run.Cleaned != 1 || run.Dispatched != 0 || len(run.CleanupResults) != 1 ||
					run.CleanupStage.InspectionCode != "automatic_target_changed" || run.ReplenishStage.Code != "not_attempted" ||
					run.CleanupResults[0].Outcome != "deleted" || run.CleanupResults[0].RemoteID != "42" || run.CleanupResults[0].Email != "old@example.invalid" {
					t.Fatal("the acknowledged deletion did not survive target switching", run)
				}
			case http.MethodPost:
				expected = []string{http.MethodPost}
				if run.Accepted != 1 || run.Dispatched != 1 || run.ReplenishStage.Code != "automatic_target_changed" ||
					len(run.Results) != 1 || run.Results[0].Outcome != "saved" || run.Results[0].RemoteID != "101" {
					t.Fatal("the acknowledged creation did not survive target switching", run)
				}
			}
			replay, err := x.svc.Act(t.Context(), "sub2api", run.Action, run.OperationID, p.Revision, x.c.Revision)
			if err != nil || replay.Code != run.Code || replay.Accepted != run.Accepted || replay.Cleaned != run.Cleaned {
				t.Fatal("read-only replay of the outgoing target's operation failed", replay, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(writes, expected) || reads != wantReads {
				t.Fatalf("outgoing target received %d lists and %v writes, want %d and %v", reads, writes, wantReads, expected)
			}
		})
	}
}

func TestAutomaticTargetPreservesLegacyPoliciesAndRejectsSupersededRun(t *testing.T) {
	x := setup(t)
	ctx := t.Context()
	sub := DefaultPolicy()
	sub.Enabled, sub.CleanupEnabled, sub.ConfigRevision = true, true, x.c.Revision
	sub, err := x.svc.Save(ctx, "sub2api", sub)
	if err != nil {
		t.Fatal(err)
	}
	original := map[string][]byte{}
	for _, target := range []string{"cpa", "sub2api"} {
		original[target], err = os.ReadFile(x.svc.path(target, "policy"))
		if err != nil {
			t.Fatal(err)
		}
		var schedule targetSchedule
		x.svc.runScheduled(ctx, target, &schedule)
		if schedule.due.IsZero() {
			t.Fatal("legacy scheduling skipped an enabled policy", target)
		}
	}
	initial, err := x.svc.AutomaticTarget()
	if err != nil || initial.Target != "" || initial.Revision != 0 {
		t.Fatal("missing selector changed the legacy schedule", initial, err)
	}
	if _, err := os.Stat(filepath.Join(x.svc.root, "automatic-target.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reading or starting a legacy policy published a target selection", err)
	}
	selected, err := x.svc.SelectAutomaticTarget(ctx, "cpa", initial.Revision)
	if err != nil || selected.Revision != 1 {
		t.Fatal(selected, err)
	}
	replayed, err := x.svc.SelectAutomaticTarget(ctx, "cpa", initial.Revision)
	if err != nil || replayed.Revision != selected.Revision {
		t.Fatal("replaying the first selection advanced its revision", replayed, err)
	}
	old := x.act(t, "auto-maintain")
	if err := x.svc.current(ctx, &old, x.c); err != nil {
		t.Fatal("initial run did not bind to the selected target", err)
	}
	for _, target := range []string{"sub2api", "cpa"} {
		selected, err = x.svc.SelectAutomaticTarget(ctx, target, selected.Revision)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := x.svc.current(ctx, &old, x.c); !errors.Is(err, errAutomaticTargetChanged) {
		t.Fatal("switching away and back did not supersede the original operation", err)
	}
	if err := x.svc.Close(ctx); err != nil {
		t.Fatal(err)
	}
	x.svc, err = New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := x.svc.AutomaticTarget()
	if err != nil || loaded.Target != "cpa" || loaded.Revision != 3 {
		t.Fatal("restart did not restore the explicit target and its revision", loaded, err)
	}
	for _, target := range []string{"cpa", "sub2api"} {
		saved, err := os.ReadFile(x.svc.path(target, "policy"))
		if err != nil || !bytes.Equal(saved, original[target]) {
			t.Fatal("switch or restart rewrote the target policy", target, err)
		}
		var schedule targetSchedule
		x.svc.runScheduled(ctx, target, &schedule)
		if schedule.due.IsZero() != (target == "sub2api") {
			t.Fatal("restarted scheduler admitted the wrong target", target, schedule.due)
		}
	}
	manual := x.manual(t, "sub2api", newID(), selections(x.add(t, 1, true)[0]))
	if manual.Accepted != 1 || manual.Target != "sub2api" {
		t.Fatal("explicit upload was routed through the automatic target", manual)
	}
}

func TestAutomaticTargetConcurrentSelection(t *testing.T) {
	x := setup(t)
	other, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(t.Context())
	type result struct {
		target string
		err    error
	}
	begin, results := make(chan struct{}), make(chan result, 2)
	for target, svc := range map[string]*Service{"cpa": x.svc, "sub2api": other} {
		go func() {
			<-begin
			_, err := svc.SelectAutomaticTarget(t.Context(), target, 0)
			results <- result{target, err}
		}()
	}
	close(begin)
	var winner string
	for range 2 {
		change := awaitAutomaticTargetEvent(t, results)
		if change.err == nil {
			if winner != "" {
				t.Fatal("both competing revisions were accepted")
			}
			winner = change.target
		} else if !errors.Is(change.err, ErrRevision) && !errors.Is(change.err, ErrBusy) {
			t.Fatal("unexpected conflict outcome", change.err)
		}
	}
	for _, svc := range []*Service{x.svc, other} {
		current, err := svc.AutomaticTarget()
		if err != nil || winner == "" || current.Target != winner || current.Revision != 1 {
			t.Fatal("services did not converge on the committed winner", current, err)
		}
	}
}

func TestAutomaticTargetStaleTickCannotStartAfterReselectingSameTarget(t *testing.T) {
	x := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	item := x.add(t, 1, true)[0]
	x.p.TargetCount, x.p.QuotaEnabled = 1, false
	var err error
	x.p, err = x.svc.Save(ctx, "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := x.svc.SelectAutomaticTarget(ctx, "cpa", 0)
	if err != nil {
		t.Fatal(err)
	}
	originalConnection := x.svc.deps.Connection
	switched := false
	x.svc.deps.Connection = func(target string) Connection {
		if target == "cpa" && !switched {
			switched = true
			away, err := x.svc.SelectAutomaticTarget(ctx, "sub2api", initial.Revision)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = x.svc.SelectAutomaticTarget(ctx, "cpa", away.Revision); err != nil {
				t.Fatal(err)
			}
		}
		return originalConnection(target)
	}
	var schedule targetSchedule
	x.svc.runScheduled(ctx, "cpa", &schedule)
	runs, total, err := x.svc.Runs("cpa", "", 1, 10)
	if err != nil || !switched || !schedule.due.IsZero() || total != 0 || len(runs) != 0 || x.f.creates != 0 {
		t.Fatal("the obsolete tick reached run admission", switched, schedule.due, total, x.f.creates, err)
	}
	current, err := x.repo.Get(ctx, item.ID)
	if err != nil || current.State != "available" || current.Revision != item.Revision {
		t.Fatal("the obsolete tick claimed local stock", current.State, err)
	}
	x.svc.runScheduled(ctx, "cpa", &schedule)
	runs, total, err = x.svc.Runs("cpa", "", 1, 10)
	if err != nil || schedule.due.IsZero() || total != 1 || len(runs) != 1 || runs[0].Accepted != 1 ||
		runs[0].AutomaticTargetRevision != initial.Revision+2 || x.f.creates != 1 {
		t.Fatal("the new tick did not replenish once under the current selection", schedule.due, runs, x.f.creates, err)
	}
}

func TestAutomaticTargetUnreadableSuspendsOnlyAutomaticWork(t *testing.T) {
	for name, raw := range map[string]string{
		"truncated":      `{"schema":1,"target":"cpa"`,
		"invalid target": `{"schema":1,"target":"oops","revision":1}`,
		"future schema":  `{"schema":2,"target":"cpa","revision":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			x := setup(t)
			item := x.add(t, 1, true)[0]
			path := filepath.Join(x.svc.root, "automatic-target.json")
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := x.svc.AutomaticTarget(); !errors.Is(err, ErrAutomaticTargetUnreadable) {
				t.Fatal("invalid stored selection did not return the selector read error", err)
			}
			var schedule targetSchedule
			x.svc.runScheduled(t.Context(), "cpa", &schedule)
			runs, total, err := x.svc.Runs("cpa", "", 1, 10)
			if err != nil || !schedule.due.IsZero() || total != 0 || len(runs) != 0 || x.f.creates != 0 {
				t.Fatal("invalid selection admitted an automatic operation", runs, x.f.creates, err)
			}
			manual := x.manual(t, "cpa", newID(), selections(item))
			if manual.Accepted != 1 || x.f.creates != 1 {
				t.Fatal("selector corruption disabled explicit uploads", manual)
			}
			if saved, err := os.ReadFile(path); err != nil || string(saved) != raw {
				t.Fatal("invalid selector changed during scheduling or manual operation", err)
			}
		})
	}
}
