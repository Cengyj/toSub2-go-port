package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/maintenance"
)

// Build requests as both generations of the policy client do. In particular,
// omission of the entire object is distinct from an explicit disabled setting.
func reviewRequest(t *testing.T, p Policy, fields map[string]any) Policy {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	delete(body, "preUploadReview")
	if fields != nil {
		body["preUploadReview"], err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err = json.Marshal(body)
	var request Policy
	if err != nil || json.Unmarshal(raw, &request) != nil {
		t.Fatal("invalid policy fixture", err)
	}
	return request
}

func reviewFields(enabled bool, count, seconds int) map[string]any {
	return map[string]any{"enabled": enabled, "count": count, "intervalSeconds": seconds}
}

func TestPreUploadReviewPolicyCompatibility(t *testing.T) {
	x := setup(t)
	for _, target := range []string{"cpa", "sub2api"} {
		path := x.svc.path(target, "policy")
		p, _, err := x.svc.readPolicy(target)
		if err != nil {
			t.Fatal(err)
		}
		p.ConfigRevision = x.c.Revision
		legacy := reviewRequest(t, p, nil)
		schema := 2
		if target == "sub2api" {
			schema = 4
		}
		if err := commit(t.Context(), path, storedPolicy{schema, legacy}); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		p, version, err := x.svc.readPolicy(target)
		encoded, _ := json.Marshal(p)
		if err != nil || version != schema || !bytes.Contains(encoded, []byte(`"preUploadReview":{"enabled":false,"count":1,"intervalSeconds":10}`)) {
			t.Fatalf("%s legacy defaults or schema missing: %s, %v", target, encoded, err)
		}
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
			t.Fatal("reading legacy policy changed its bytes", err)
		}
		p.RoundLimit = 5
		p, err = x.svc.Save(t.Context(), target, reviewRequest(t, p, reviewFields(true, 3, 20)))
		if err != nil {
			t.Fatal("300-second budget rejected", err)
		}
		oldClient := reviewRequest(t, p, nil)
		oldClient.IntervalMinutes++
		p, err = x.svc.Save(t.Context(), target, oldClient)
		if err != nil {
			t.Fatal(err)
		}
		saved, version, err := x.svc.readPolicy(target)
		raw, _ := json.Marshal(saved)
		if err != nil || version != 7 || saved != p || !bytes.Contains(raw, []byte(`"preUploadReview":{"enabled":true,"count":3,"intervalSeconds":20}`)) {
			t.Fatalf("%s omitted setting changed the review: schema=%d %s, %v", target, version, raw, err)
		}
		for _, fields := range []map[string]any{reviewFields(true, 11, 1), reviewFields(true, 1, 61), reviewFields(true, 3, 21), reviewFields(false, -1, 10)} {
			if _, err := x.svc.Save(t.Context(), target, reviewRequest(t, p, fields)); !errors.Is(err, ErrPolicy) {
				t.Fatal("invalid review was accepted", fields, err)
			}
		}
	}
}

type reviewTraceRemote struct {
	*fixtureRemote
	observed func() remote.Observation
}

func (r *reviewTraceRemote) Observe(context.Context) (remote.Observation, error) {
	return r.observed(), nil
}

func TestPreUploadReviewDelaysEveryClaim(t *testing.T) {
	for _, tc := range []struct {
		action         string
		count, seconds int
		enabled        bool
	}{
		{"execute", 2, 10, true}, {"auto-maintain", 1, 10, true}, {"automatic", 1, 10, false}, {"preview", 2, 10, true},
	} {
		t.Run(tc.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := setup(t)
				x.add(t, 2, true)
				x.p.TargetCount, x.p.QuotaEnabled, x.p.RoundLimit = 2, false, 2
				p, err := x.svc.Save(t.Context(), "cpa", reviewRequest(t, x.p, reviewFields(tc.enabled, tc.count, tc.seconds)))
				if err != nil {
					t.Fatal(err)
				}
				x.p = p
				start := time.Now()
				var reads, writes []time.Duration
				x.c.Adapter = &reviewTraceRemote{x.f, func() remote.Observation {
					reads = append(reads, time.Since(start))
					return observation(x.f.rows)
				}}
				x.f.beforeCreate = func() { writes = append(writes, time.Since(start)) }
				r := x.act(t, tc.action)
				raw, _ := json.Marshal(r.PolicySnapshot)
				if !bytes.Contains(raw, []byte(`"preUploadReview"`)) {
					t.Error("run snapshot omitted its review settings")
				}
				if tc.action == "preview" {
					if r.Planned != 2 || len(writes) != 0 || !slices.Equal(reads, []time.Duration{0}) || len(r.Claims) != 0 {
						t.Fatal("preview waited, claimed or wrote", reads, writes, r.Code)
					}
					return
				}
				wantReads := []time.Duration{0}
				var at time.Duration
				var wantWrites []time.Duration
				for range 2 {
					if tc.enabled {
						for range tc.count {
							at += time.Duration(tc.seconds) * time.Second
							wantReads = append(wantReads, at)
						}
					}
					wantWrites = append(wantWrites, at)
					wantReads = append(wantReads, at) // post-create observation
				}
				if !slices.Equal(reads, wantReads) || !slices.Equal(writes, wantWrites) || r.Accepted != 2 {
					t.Fatalf("reads %v, writes %v, accepted %d, want %v and %v", reads, writes, r.Accepted, wantReads, wantWrites)
				}
			})
		})
	}
}

func TestPreUploadReviewLastObservationCanVeto(t *testing.T) {
	for _, reason := range []string{"gap_rechecked", "range_incomplete", "count_incomplete"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := setup(t)
				item := x.add(t, 1, true)[0]
				x.p.TargetCount, x.p.QuotaEnabled = 1, false
				var err error
				x.p, err = x.svc.Save(t.Context(), "cpa", reviewRequest(t, x.p, reviewFields(true, 2, 10)))
				if err != nil {
					t.Fatal(err)
				}
				reads := 0
				x.c.Adapter = &reviewTraceRemote{x.f, func() remote.Observation {
					reads++
					o := observation(nil)
					if reads == 3 {
						switch reason {
						case "gap_rechecked":
							o.Records = []remote.Record{record("already-present", 10000)}
						case "range_incomplete":
							o.Complete = false
						case "count_incomplete":
							o.Records = []remote.Record{{InScope: true, State: remote.Unknown}}
						}
					}
					return o
				}}
				run := x.act(t, "execute")
				stock, err := x.repo.Get(t.Context(), item.ID)
				if err != nil || stock.Revision != item.Revision || reads != 3 || run.Code != reason || x.f.creates != 0 || x.calls != 0 || len(run.Claims) != 0 {
					t.Fatal("unconfirmed demand reached claim/quality/create", run.Code, stock.State, reads, x.f.creates, x.calls, err)
				}
			})
		})
	}
}

func TestPreUploadReviewProgressAndCancellation(t *testing.T) {
	for _, tc := range []struct{ change, action, want string }{
		{"pause", "execute", "paused"},
		{"cancel request", "execute", "paused"},
		{"close service", "execute", "paused"},
		{"shared policy", "execute", "revision_changed"},
		{"shared target", "execute", "automatic_target_changed"},
		{"shared target", "auto-maintain", "automatic_target_changed"},
		{"shared maintenance", "automatic", "paused"},
	} {
		t.Run(tc.change+"/"+tc.action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				x := setup(t)
				item := x.add(t, 1, true)[0]
				var err error
				x.p.RoundLimit = 1
				x.p, err = x.svc.Save(t.Context(), "cpa", reviewRequest(t, x.p, reviewFields(true, 2, 10)))
				if err != nil {
					t.Fatal(err)
				}
				peer, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
				if err != nil {
					t.Fatal(err)
				}
				defer peer.Close(t.Context())
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				id := newID()
				type result struct {
					run Run
					err error
				}
				done := make(chan result, 1)
				go func() {
					run, err := x.svc.Act(ctx, "cpa", tc.action, id, x.p.Revision, x.c.Revision)
					done <- result{run, err}
				}()
				for n := 1; n <= 2; n++ {
					synctest.Wait()
					runs, total, err := peer.Runs("cpa", id, 1, 1)
					if err != nil || total != 1 || runs[0].Code != "started" || runs[0].ReviewProgress == nil || *runs[0].ReviewProgress != (ReviewProgress{n, 2, 10}) || len(runs[0].Claims) != 0 {
						t.Fatal("active review unavailable from original journal", n, total, err)
					}
					status, err := x.svc.Status("cpa")
					if err != nil || status.ActiveInspection == nil || status.ActiveInspection.OperationID != id || status.ActiveInspection.ReviewProgress.Attempt != n || !status.NextInspectionAt.IsZero() {
						t.Fatal("active review unavailable from local status", n, err)
					}
					if n == 1 {
						time.Sleep(10 * time.Second)
					}
				}
				now := time.Now()
				var targetDone chan error
				switch tc.change {
				case "pause":
					x.svc.Pause(true)
				case "cancel request":
					cancel()
				case "close service":
					err = x.svc.Close(t.Context())
				case "shared policy":
					updated := x.p
					updated.IntervalMinutes++
					_, err = peer.Save(t.Context(), "cpa", updated)
				case "shared target":
					if tc.action == "auto-maintain" {
						targetDone = make(chan error, 1)
						go func() {
							_, selectErr := peer.SelectAutomaticTarget(t.Context(), "sub2api", 0)
							targetDone <- selectErr
						}()
					} else {
						_, err = peer.SelectAutomaticTarget(t.Context(), "sub2api", 0)
					}
				case "shared maintenance":
					err = maintenance.New(x.svc.dataRoot).Change(t.Context(), true, 0)
				}
				if err != nil {
					t.Fatal(err)
				}
				finished := <-done
				stopDelay := time.Since(now)
				if targetDone != nil {
					if selectErr := <-targetDone; selectErr != nil {
						t.Fatal(selectErr)
					}
				}
				stock, err := x.repo.Get(t.Context(), item.ID)
				if finished.err != nil || finished.run.Code != tc.want || finished.run.ReviewProgress != nil || stopDelay > time.Second ||
					err != nil || stock.Revision != item.Revision || x.f.creates != 0 || x.calls != 0 {
					t.Fatal("review did not cancel before claim", finished.run.Code, stopDelay, x.f.creates, x.calls, finished.err, err)
				}
			})
		})
	}
}
