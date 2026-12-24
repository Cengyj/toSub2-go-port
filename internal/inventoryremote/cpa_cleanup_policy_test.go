package inventoryremote

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

type cpaCleanupReply struct {
	row, file     map[string]any
	header        http.Header
	status, outer int
	missingBody   bool
	body          string
}

func TestCPAUpstreamCleanupRequiresRuntimeProof(t *testing.T) {
	now := time.Now()
	r := Record{InScope: true, State: Rejected, UpstreamStatus: 401, CleanupStatus: "upstream_confirmed", ObservedAt: now}
	if CPACleanupEligible(r, true, now) {
		t.Error("an observation without runtime identity proof authorized cleanup")
	}
}

func TestCPAUpstreamCleanupRequiresLiveQuotaProof(t *testing.T) {
	stamp := time.Unix(1_750_000_000, 0).UTC()
	reset := stamp.Add(30 * time.Second)
	r := Record{InScope: true, State: Limited, Reason: "upstream_quota_exhausted", UpstreamStatus: 429,
		CleanupProof: "fixture", CleanupStatus: "upstream_confirmed", ProofAt: stamp, ObservedAt: stamp, cpaQuotaUntil: &reset}
	if !CPACleanupEligible(r, true, reset.Add(-time.Nanosecond)) || CPACleanupEligible(r, true, reset) ||
		CPACleanupEligible(r, true, reset.Add(time.Nanosecond)) || CPACleanupEligible(r, false, stamp) {
		t.Fatal("quota proof was not limited to the enabled period before reset")
	}
	for _, change := range []func(*Record){
		func(r *Record) { r.cpaQuotaUntil = nil },
		func(r *Record) { r.Reason = "upstream_429" },
		func(r *Record) { r.State = Invalid },
		func(r *Record) { r.ProofAt = stamp.Add(-time.Second) },
		func(r *Record) { r.CleanupStatus = "" },
	} {
		row := r
		change(&row)
		if CPACleanupEligible(row, true, stamp) {
			t.Fatal("inconsistent evidence authorized cleanup")
		}
	}
}

func newCPACleanupReply(t *testing.T, d Dispatch, status int) cpaCleanupReply {
	t.Helper()
	file, err := object(d.body)
	if err != nil {
		t.Fatal(err)
	}
	row := cpaFile(1)
	row["name"], row["note"] = d.RemoteID, d.Binding
	row["modtime"] = time.Now().Add(-time.Hour).UTC()
	body, err := json.Marshal(whamBody(1))
	if err != nil {
		t.Fatal(err)
	}
	if status == http.StatusTooManyRequests {
		body = []byte(`{"error":{"type":"usage_limit_reached"}}`)
	}
	return cpaCleanupReply{row: row, file: file, status: status, outer: 200,
		header: http.Header{"Date": {time.Now().UTC().Format(http.TimeFormat)}}, body: string(body)}
}

func TestCPAUpstreamCleanupRechecksTheSelectedFileAndInnerStatus(t *testing.T) {
	d, err := (&cpaTarget{}).Prepare(syntheticAccount(1), "fixture-upstream-cleanup")
	if err != nil {
		t.Fatal(err)
	}
	type scenario struct {
		name             string
		status           int
		ordinaryObserve  bool
		ordinaryDelete   bool
		initial, recheck func(*cpaCleanupReply)
		eligible, sent   bool
		noUpstreamStatus bool
		expireInGuard    bool
		wantErr          error
	}
	cases := []scenario{
		{name: "bare 429", status: 429, initial: func(p *cpaCleanupReply) { p.body = "{}" }},
		{name: "expired quota", status: 429, initial: func(p *cpaCleanupReply) {
			p.body = `{"error":{"type":"usage_limit_reached","resets_at":1}}`
		}},
		{name: "reset between probe and receipt", status: 429, initial: func(p *cpaCleanupReply) {
			p.header.Set("Date", time.Now().Add(-30*time.Second).UTC().Format(http.TimeFormat))
			p.body = `{"error":{"type":"usage_limit_reached","resets_in_seconds":10}}`
		}},
		{name: "reset during durable intent", status: 429, eligible: true, expireInGuard: true},
		{name: "quota flag cannot explain 429", status: 429, initial: func(p *cpaCleanupReply) {
			p.row["quota_blocked"], p.body = true, "{}"
		}},
		{name: "ordinary throttle", status: 429, initial: func(p *cpaCleanupReply) {
			p.body = `{"error":{"code":"rate_limit_exceeded","message":"quota exceeded"}}`
		}},
		{name: "model throttle", status: 429, initial: func(p *cpaCleanupReply) {
			p.body = `{"error":{"type":"usage_limit_reached","model":"fixture"}}`
		}},
		{name: "changed 429 reason", status: 429, eligible: true, recheck: func(p *cpaCleanupReply) {
			p.body = `{"error":{"code":"rate_limit_exceeded"}}`
		}},
		{name: "new quota reason", status: 429, eligible: true, recheck: func(p *cpaCleanupReply) {
			p.body = `{"error":{"code":"insufficient_quota"}}`
		}},
		{name: "quota exhausted twice", status: 429, eligible: true, sent: true, initial: func(p *cpaCleanupReply) {
			p.body = `{"error":{"code":"insufficient_quota","type":"billing_error"}}`
		}},
		{name: "conflicting identity", status: 429, initial: func(p *cpaCleanupReply) {
			p.body = `{"error":{"code":"insufficient_quota"},"account_id":"another"}`
		}},
		{name: "incomplete 429 recheck", status: 429, eligible: true, recheck: func(p *cpaCleanupReply) { p.body = "{}" }},
		{name: "changed model recheck", status: 429, eligible: true, recheck: func(p *cpaCleanupReply) {
			p.body = `{"error":{"type":"usage_limit_reached"},"model":"another"}`
		}},
		{name: "explicit WHAM quota", status: 429, eligible: true, sent: true, initial: func(p *cpaCleanupReply) {
			p.body = `{"user_id":"fixture-user-1","account_id":"shared-fixture","rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":100,"limit_window_seconds":18000}}}`
		}},
		{name: "WHAM quota window changed", status: 429, eligible: true, initial: func(p *cpaCleanupReply) {
			p.body = `{"user_id":"fixture-user-1","account_id":"shared-fixture","rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":100,"limit_window_seconds":18000}}}`
		}, recheck: func(p *cpaCleanupReply) {
			p.body = `{"user_id":"fixture-user-1","account_id":"shared-fixture","rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":100,"limit_window_seconds":604800}}}`
		}},
		{name: "WHAM recovered while 429 persists", status: 429, eligible: true, initial: func(p *cpaCleanupReply) {
			p.body = `{"user_id":"fixture-user-1","account_id":"shared-fixture","rate_limit":{"allowed":false,"limit_reached":true,"primary_window":{"used_percent":100,"limit_window_seconds":18000}}}`
		}, recheck: func(p *cpaCleanupReply) {
			p.body = `{"user_id":"fixture-user-1","account_id":"shared-fixture","rate_limit":{"allowed":true,"limit_reached":false,"primary_window":{"used_percent":20,"limit_window_seconds":18000}}}`
		}},
		{name: "default observation", status: 429, ordinaryObserve: true},
		{name: "default delete", status: 403, ordinaryDelete: true, eligible: true},
		{name: "quota flag, confirmed by WHAM", status: 429, initial: func(p *cpaCleanupReply) { p.row["quota_blocked"] = true }, eligible: true, sent: true},
		{name: "quota flag, ordinary observation", status: 429, ordinaryObserve: true, noUpstreamStatus: true, initial: func(p *cpaCleanupReply) { p.row["quota_blocked"] = true }},
		{name: "quota flag, undated forwarded 429", status: 429, noUpstreamStatus: true, initial: func(p *cpaCleanupReply) {
			p.row["quota_blocked"] = true
			p.header.Del("Date")
		}},
		{name: "quota flag, invalid forwarded date", status: 429, noUpstreamStatus: true, initial: func(p *cpaCleanupReply) {
			p.row["quota_blocked"] = true
			p.header.Set("Date", "invalid")
		}},
		{name: "quota flag, WHAM healthy", status: 200, initial: func(p *cpaCleanupReply) { p.row["quota_blocked"] = true }},
		{name: "quota flag, payment required", status: 402, initial: func(p *cpaCleanupReply) { p.row["quota_blocked"] = true }, eligible: true, sent: true},
		{name: "quota flag, authorization rejected", status: 401, initial: func(p *cpaCleanupReply) { p.row["quota_blocked"] = true }, eligible: true, sent: true},
		{name: "quota flag, failed forwarding", status: 429, noUpstreamStatus: true, initial: func(p *cpaCleanupReply) {
			p.row["quota_blocked"], p.outer = true, 503
		}},
		{name: "quota flag, incomplete forward receipt", status: 429, noUpstreamStatus: true, initial: func(p *cpaCleanupReply) {
			p.row["quota_blocked"], p.missingBody = true, true
		}},
		{name: "quota flag, stale forward receipt", status: 429, initial: func(p *cpaCleanupReply) {
			p.row["quota_blocked"] = true
			p.header.Set("Date", time.Now().Add(-20*time.Minute).UTC().Format(http.TimeFormat))
		}},
		{name: "quota flag, failed upstream", status: 503, initial: func(p *cpaCleanupReply) { p.row["quota_blocked"] = true }},
		{name: "stale directly forwarded reply", status: 401, initial: func(p *cpaCleanupReply) {
			p.header.Set("Date", time.Now().Add(-2*time.Minute).UTC().Format(http.TimeFormat))
		}},
		{name: "missing upstream date", status: 403, initial: func(p *cpaCleanupReply) { p.header.Del("Date") }},
		{name: "incomplete forward receipt", status: 429, noUpstreamStatus: true, initial: func(p *cpaCleanupReply) { p.missingBody = true }},
		{name: "another source", status: 429, initial: func(p *cpaCleanupReply) { p.row["note"] = "external" }},
		{name: "unknown runtime identity", status: 403, initial: func(p *cpaCleanupReply) { delete(p.row, "id") }},
		{name: "runtime only", status: 402, initial: func(p *cpaCleanupReply) { p.row["runtime_only"] = true }},
		{name: "memory source", status: 401, initial: func(p *cpaCleanupReply) { p.row["source"] = "memory" }},
		{name: "refresh in progress", status: 401, initial: func(p *cpaCleanupReply) { p.row["recovery_stage"] = "refreshing" }},
		{name: "refresh result unknown", status: 401, initial: func(p *cpaCleanupReply) {
			p.row["refresh_error"] = map[string]string{"code": "refresh_outcome_unknown"}
		}},
		{name: "disabled", status: 429, initial: func(p *cpaCleanupReply) { p.row["disabled"] = true }},
		{name: "file identity changed", status: 401, initial: func(p *cpaCleanupReply) { p.file["email"] = "another@example.test" }},
		{name: "changed upstream code", status: 401, recheck: func(p *cpaCleanupReply) { p.status = 403 }, eligible: true},
		{name: "recovered", status: 429, recheck: func(p *cpaCleanupReply) { p.status = 200 }, eligible: true},
		{name: "recheck inconclusive", status: 403, recheck: func(p *cpaCleanupReply) { p.status = 503 }, eligible: true},
		{name: "cached recheck", status: 402, recheck: func(p *cpaCleanupReply) { p.header.Set("Age", "1") }, eligible: true},
		{name: "file replaced", status: 429, recheck: func(p *cpaCleanupReply) { p.file["refresh_token"] = "fixture-new-refresh" }, eligible: true},
		{name: "runtime account replaced", status: 401, recheck: func(p *cpaCleanupReply) { p.row["id"] = "new-runtime-account" }, eligible: true},
		{name: "WHAM auth index changed", status: 403, recheck: func(p *cpaCleanupReply) { p.row["auth_index"] = "index-2" }, eligible: true},
		{name: "manager denied recheck", status: 429, recheck: func(p *cpaCleanupReply) { p.outer = 403 }, eligible: true, wantErr: ErrManagementForbidden},
	}
	for _, status := range []int{401, 402, 403, 429} {
		cases = append(cases, scenario{name: strconv.Itoa(status), status: status, eligible: true, sent: true})
	}
	stamp := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Second)
	cases = append(cases,
		scenario{name: "backdated quota recheck", status: 429, eligible: true, initial: func(p *cpaCleanupReply) {
			p.header.Set("Date", stamp.Format(http.TimeFormat))
		}, recheck: func(p *cpaCleanupReply) {
			p.header.Set("Date", stamp.Add(-time.Second).Format(http.TimeFormat))
		}},
		scenario{name: "generation missing file clock", status: 429, initial: func(p *cpaCleanupReply) { delete(p.row, "modtime") }},
		scenario{name: "generation invalid clock", status: 429, initial: func(p *cpaCleanupReply) { p.row["last_refresh"] = "invalid" }},
		scenario{name: "generation metadata only", status: 429, eligible: true, sent: true, recheck: func(p *cpaCleanupReply) {
			p.row["updated_at"] = time.Now().UTC()
		}},
	)
	for _, clock := range []string{"modtime", "created_at", "adopted_at", "last_refresh", "last_renewal_verified_at"} {
		setClock := func(offset time.Duration) func(*cpaCleanupReply) {
			return func(p *cpaCleanupReply) {
				p.header.Set("Date", stamp.Format(http.TimeFormat))
				p.row[clock] = stamp.Add(offset)
			}
		}
		cases = append(cases,
			scenario{name: "generation newer than response " + clock, status: 429, initial: setClock(time.Second)},
			scenario{name: "generation same HTTP second " + clock, status: 429, initial: setClock(time.Millisecond), eligible: true, sent: true},
			scenario{name: "generation new before recheck " + clock, status: 429, initial: setClock(-time.Minute), recheck: setClock(time.Second), eligible: true},
			scenario{name: "generation changed within prior second " + clock, status: 429, initial: setClock(-time.Minute),
				recheck: setClock(-time.Minute + time.Millisecond), eligible: true},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current, after := newCPACleanupReply(t, d, tc.status), newCPACleanupReply(t, d, tc.status)
			after.row["modtime"] = current.row["modtime"]
			if tc.initial != nil {
				tc.initial(&current)
				tc.initial(&after)
			}
			if tc.recheck != nil {
				tc.recheck(&after)
			}
			var recheck atomic.Bool
			var probes, sends atomic.Int32
			a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				p := current
				if recheck.Load() {
					p = after
				}
				switch {
				case r.Method == "GET" && r.URL.Path == credentialsPath:
					cpaPage(w, r, []map[string]any{p.row})
				case r.Method == "GET" && r.URL.Path == credentialsPath+"/download":
					if r.URL.Query().Get("name") != d.RemoteID {
						t.Error("wrong download filename")
					}
					sendJSON(w, p.file)
				case r.Method == "POST" && r.URL.Path == cpaUsagePath:
					probes.Add(1)
					readForward(t, r)
					if p.outer != 200 {
						w.WriteHeader(p.outer)
						return
					}
					reply := map[string]any{"status_code": p.status, "header": p.header}
					if !p.missingBody {
						reply["body"] = p.body
					}
					sendJSON(w, reply)
				case r.Method == "DELETE" && r.URL.Path == credentialsPath:
					if r.URL.Query().Get("name") != d.RemoteID || len(r.URL.Query()) != 1 {
						t.Error("wrong delete filename")
					}
					sends.Add(1)
					sendJSON(w, map[string]string{"status": "ok"})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			observeCtx := t.Context()
			if !tc.ordinaryObserve {
				observeCtx = WithCPAUpstreamCleanup(observeCtx)
			}
			o, err := a.Observe(observeCtx)
			if err != nil || !o.Complete || len(o.Records) != 1 {
				t.Fatal("incomplete observation", err)
			}
			selected := o.Records[0]
			if tc.noUpstreamStatus && selected.UpstreamStatus != 0 {
				t.Errorf("published upstream HTTP %d at %s without a dated response", selected.UpstreamStatus, selected.ObservedAt)
			}
			if (selected.CleanupStatus == "upstream_confirmed") != tc.eligible || CPACleanupEligible(selected, true, time.Now()) != tc.eligible ||
				CPACleanupEligible(selected, false, time.Now()) || selected.State == Invalid {
				t.Fatalf("unexpected eligibility for %d: state=%s cleanup=%s", selected.UpstreamStatus, selected.State, selected.CleanupStatus)
			}
			if current.row["quota_blocked"] == true {
				if tc.ordinaryObserve && probes.Load() != 0 {
					t.Error("ordinary observation queried a quota-blocked account")
				}
				if tc.status == 200 && selected.State != Limited {
					t.Error("a healthy probe overrode the manager's active quota block")
				}
				if selected.State != Limited && selected.State != Rejected && selected.State != Invalid && selected.State != Disabled {
					t.Errorf("optional cleanup probe erased the known zero contribution: state=%s reason=%s", selected.State, selected.Reason)
				}
			}
			recheck.Store(true)
			deleteCtx := t.Context()
			if !tc.ordinaryDelete {
				deleteCtx = WithCPAUpstreamCleanup(deleteCtx)
			}
			if tc.expireInGuard {
				deleteCtx = WithBeforeSend(deleteCtx, func() error {
					if selected.cpaQuotaUntil != nil {
						*selected.cpaQuotaUntil = selected.ObservedAt
					}
					return nil
				})
			}
			err = a.Delete(deleteCtx, selected)
			if tc.sent {
				if err != nil || sends.Load() != 1 || probes.Load() != 2 {
					t.Fatalf("successful delete: error=%v, deletes=%d, probes=%d", err, sends.Load(), probes.Load())
				}
			} else {
				want := tc.wantErr
				if want == nil {
					want = ErrNotOwned
				}
				if !errors.Is(err, want) || sends.Load() != 0 {
					t.Fatalf("refused preflight: error=%v, deletes=%d", err, sends.Load())
				}
			}
		})
	}
}
