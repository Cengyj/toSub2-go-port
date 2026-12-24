package replenish

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

func TestCredentialExpiresExactlyAtIntentCommit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := setup(t)
		end := time.Now().UTC().Add(time.Minute)
		stock := x.addWithExpiry(t, 1, true, end.Format(time.RFC3339))[0]
		original := x.svc.deps.Connection
		crossed := false
		x.svc.deps.Connection = func(target string) Connection {
			if !crossed {
				item, err := x.repo.GetState(t.Context(), stock.ID)
				if err == nil && item.State == "dispatching" {
					crossed = true
					time.Sleep(time.Until(end))
				}
			}
			return original(target)
		}
		r := x.act(t, "execute")
		if !crossed || x.f.creates != 0 || r.Dispatched != 0 || r.Accepted != 0 || r.Pending != 0 || !r.Settled() ||
			len(r.Results) != 1 || r.Results[0].Outcome != "not_sent" {
			t.Fatalf("expired grant at the send boundary: elapsed=%t code=%s sent=%d accepted=%d", crossed, r.Code, r.Dispatched, r.Accepted)
		}
		item, err := x.repo.GetState(t.Context(), stock.ID)
		if err != nil || item.State != "available" || item.Binding != "" || !item.UploadedAt.IsZero() {
			t.Fatal("an unsent expired item retained an upload intent", item.State, err)
		}
	})
}

// A full preflight sees a temporary scheduling block. The final local
// checks can outlive it. Neither source may use the stale count deficit.
func TestDeliveryDeadlineAfterPreflight(t *testing.T) {
	for _, pref := range []string{AccountsFirst, CredentialsFirst} {
		t.Run(pref, func(t *testing.T) {
			// Keep the listener outside the virtual clock. Only the
			// client's admission steps determine when that clock advances.
			u := newMixedSourceUpstream("sub2api", 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u.serve(t, w, r)
			}))
			server.Config.SetKeepAlivesEnabled(false)
			t.Cleanup(server.Close)
			synctest.Test(t, func(t *testing.T) {
				x := setup(t)
				x.c.BaseURL = server.URL
				var err error
				x.c.Adapter, err = remote.NewSub2API(sub2api.Config{BaseURL: server.URL, APIKey: syntheticAdminKey}, sub2api.UploadOptions{})
				if err != nil {
					t.Fatal(err)
				}
				x.svc.deps.AccountSource = u.accounts.hooks(t)
				stock := x.add(t, 1, true)[0]
				p := DefaultPolicy()
				p.Enabled, p.CountEnabled, p.QuotaEnabled, p.TargetCount = true, true, false, 1
				p.SourcePreference, p.ConfigRevision, p.RoundLimit = pref, x.c.Revision, 1
				p, err = x.svc.Save(t.Context(), u.target, p)
				if err != nil {
					t.Fatal(err)
				}
				f := &mixedSourceFixture{x: x, target: u.target, policy: p, accounts: u.accounts, upstream: u}
				end := time.Now().UTC().Add(time.Second)
				f.upstream.mu.Lock()
				f.upstream.sources[stock.Email] = "credential"
				f.upstream.rows["old@example.invalid"] = map[string]any{
					"id": 1, "platform": "openai", "type": "oauth", "group_ids": []int{},
					"status": "active", "schedulable": true,
					"temp_unschedulable_until": end, "temp_unschedulable_reason": "OAuth 401: synthetic",
				}
				f.upstream.mu.Unlock()
				delayed := 0
				delay := func() {
					delayed++
					time.Sleep(time.Until(end))
				}
				hooks := f.x.svc.deps.AccountSource
				acquire := hooks.Acquire
				hooks.Acquire = func(ctx context.Context, req AccountSourceRequest, prepared AccountPreparation) (*AccountGrantLease, error) {
					lease, err := acquire(ctx, req, prepared)
					if err == nil {
						before := lease.BeforeSend
						lease.BeforeSend = func(ctx context.Context) error {
							delay()
							return before(ctx)
						}
					}
					return lease, err
				}
				probes, guards := 0, 0
				f.x.svc.deps.Quality = func(_ context.Context, _ inventory.Item, _ map[string]any, check func() error, _ func(string) error) (func() error, error) {
					probes++
					return func() error {
						guards++
						if guards == 2 {
							delay() // After the durable intent, immediately before send.
						}
						return check()
					}, nil
				}
				r := f.execute(t, "cross-deadline")
				if pref == CredentialsFirst && (probes != 1 || guards != 2) {
					t.Fatalf("quality probes=%d policy reads=%d", probes, guards)
				}
				writes, reads := f.upstream.snapshot()
				if delayed != 1 || len(writes) != 0 || reads != 2 || r.Dispatched != 0 || r.Accepted != 0 || r.Pending != 0 || r.Code != "count_incomplete" {
					t.Fatalf("elapsed gates=%d writes=%d reads=%d sent=%d accepted=%d pending=%d code=%s", delayed, len(writes), reads, r.Dispatched, r.Accepted, r.Pending, r.Code)
				}
				receipt, err := x.svc.RunReceipt(t.Context(), f.target, r.OperationID)
				if err != nil || !receipt.Settled() || receipt.Code != r.Code || receipt.Observation == nil ||
					receipt.Observation.CountComplete || receipt.Observation.CountLow || x.svc.Activity() != 0 {
					t.Fatal("expired demand retained an open intent or stale count", receipt.Code, err)
				}
				item, err := x.repo.Get(t.Context(), stock.ID)
				if err != nil || item.State != "available" {
					t.Fatal("unused stock not released", item.State, err)
				}
				if pref == AccountsFirst {
					if len(receipt.AccountAttempts) != 1 || len(receipt.Claims) != 0 || len(f.accounts.completed) != 1 ||
						f.accounts.completed[0].Outcome != "not_sent" || f.accounts.completed[0].Code != r.Code {
						t.Fatal("unexpected account transfer or fallback")
					}
				} else if len(receipt.AccountAttempts) != 0 || len(receipt.Results) != 1 ||
					receipt.Results[0].Outcome != "not_sent" || receipt.Results[0].Code != "upload_unsent" {
					t.Fatal("credential did not settle as definitely unsent")
				}
				// A new decision needs a fresh listing. Once a real gap
				// reappears the same preferred source remains usable.
				f.upstream.mu.Lock()
				delete(f.upstream.rows, "old@example.invalid")
				f.upstream.mu.Unlock()
				next := f.execute(t, "fresh-demand")
				writes, _ = f.upstream.snapshot()
				source, _ := mixedSourceOrder(pref)
				if next.Accepted != 1 || next.Dispatched != 1 || len(writes) != 1 || writes[0].Source != source {
					t.Fatal("source remained blocked after a new decision", next.Code, len(writes))
				}
				if pref == AccountsFirst {
					// The account filled the deficit. Explicitly selected
					// credential uploads do not require policy demand.
					manual, err := x.svc.ManualUpload(t.Context(), f.target, newID(), p.Revision, x.c.Revision, selections(item))
					writes, _ = u.snapshot()
					if err != nil || manual.Accepted != 1 || len(writes) != 2 || writes[1].Source != "credential" {
						t.Fatal("manual selection inherited the automatic demand gate", manual.Code, err)
					}
				}
			})
		})
	}
}

// Only an independent, still-admissible slot can outlive a quota
// measurement. Hidden confirmed saves cover a nominal count deficit.
func TestDeliveryDeadlineIndependentConditions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, target := range []string{"cpa", "sub2api"} {
			for _, tc := range []struct {
				name          string
				count, hidden bool
				elapsed       time.Duration
				want          error
			}{
				{"just before reset", false, false, time.Second - time.Nanosecond, nil},
				{"at reset", false, false, time.Second, conditionUnavailable("quota_incomplete")},
				{"after reset", false, false, time.Second + time.Nanosecond, conditionUnavailable("quota_incomplete")},
				{"count still low", true, false, time.Second, nil},
				{"count already covered", true, true, time.Second, conditionUnavailable("count_satisfied_pending_visibility")},
			} {
				now := time.Now().UTC()
				p := DefaultPolicy()
				p.CountEnabled, p.TargetCount, p.QuotaEnabled, p.ThresholdPercent = tc.count, 2, true, 10
				w := remote.Window{Source: "test", Status: "known", RemainingBP: 500, UpdatedAt: now, ValidUntil: now.Add(time.Second)}
				row := remote.Record{RemoteID: "1", InScope: true, State: remote.Normal, ObservedAt: now, QuotaID: "one"}
				if target == "sub2api" {
					row.State = remote.Unknown
					row.Account = &remote.AccountSettings{Status: "active", Schedulable: new(true)}
					w.Source = remote.Sub2QuotaSnapshotSource
				}
				row.Short, row.Week = w, w
				row.Week.ValidUntil = now.Add(time.Minute)
				live := remote.Observation{Complete: true, IdentitiesRedacted: target == "sub2api", ObservedAt: now, Records: []remote.Record{row}}
				r := Run{Target: target}
				if tc.hidden {
					r.RoundSaves = []RoundSave{{OperationID: "other", Source: "account", RemoteID: "2", Marker: "hidden"}}
				}
				var service Service
				check := service.newDeliveryCondition(t.Context(), target, p, Connection{}, &r, Summary{})
				if err := check.check(live); err != nil || !r.Observation.QuotaLow || r.Observation.CountLow != tc.count {
					t.Fatalf("%s %s preflight: %v", target, tc.name, err)
				}
				time.Sleep(tc.elapsed)
				err := check.beforeSend(p, &r, time.Time{})
				fresh := tc.elapsed < time.Second
				if err != tc.want || r.Observation.QuotaLow != fresh || r.Observation.QuotaComplete != fresh ||
					r.Observation.CountLow != tc.count || !r.Observation.CountComplete || live.Records[0].Short.Status != "known" ||
					err == nil && (check.quota != nil) != fresh {
					t.Fatalf("%s %s: result=%v reason=%s quota=%v count=%v", target, tc.name, err, r.Observation.Reason, r.Observation.QuotaLow, r.Observation.CountLow)
				}
			}
		}
	})
}

// A quota expiry cannot invalidate an already reserved advance slot.
// Conversely an ordinary quota send cannot silently change into an advance
// send, and losing count evidence cancels even a reserved advance.
func TestDeliveryDeadlineAdvance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x := setup(t)
		p := advanceTestPolicy()
		p.QuotaEnabled, p.ThresholdPercent, p.TargetCount, p.AdvancePercent = true, 25, 1, 100
		d, row := accountReceiptFixture("sub2api", x.c, "100", time.Now().UTC().Add(-110*time.Minute))
		if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
			t.Fatal(err)
		}
		row.Account = &remote.AccountSettings{Status: "active", Schedulable: new(true)}
		row.Short.Source, row.Week.Source = remote.Sub2QuotaSnapshotSource, remote.Sub2QuotaSnapshotSource
		for _, tc := range []struct {
			quotaLow, schedulable bool
			want                  error
		}{
			{false, false, nil},
			{true, false, conditionUnavailable("quota_incomplete")},
			{false, true, conditionUnavailable("advance_count_incomplete")},
		} {
			now := time.Now().UTC()
			end := now.Add(time.Second)
			other := temporarySub2Row(now, end, 429)
			other.Account.Schedulable = new(tc.schedulable)
			row.Short.ValidUntil = end
			row.Short.RemainingBP = 5000
			if tc.quotaLow {
				row.Short.RemainingBP = 500
			}
			live := remote.Observation{ObservedAt: now, Complete: true, IdentitiesRedacted: true, Records: []remote.Record{row, other}}
			r := Run{Target: "sub2api", OperationID: newID()}
			check := x.svc.newDeliveryCondition(t.Context(), r.Target, p, x.c, &r, Summary{})
			if err := check.check(live); err != nil || !r.Observation.AdvanceLow || r.Observation.QuotaLow != tc.quotaLow || (check.advance == nil) != tc.quotaLow {
				t.Fatal("wrong initial advance decision", err)
			}
			time.Sleep(time.Second)
			if err := check.beforeSend(p, &r, time.Time{}); err != tc.want || r.Observation.CountComplete == tc.schedulable || r.Observation.QuotaLow {
				t.Fatalf("quota low=%t independently blocked=%t: result=%v reason=%s", tc.quotaLow, !tc.schedulable, err, r.Observation.Reason)
			}
		}
	})
}
