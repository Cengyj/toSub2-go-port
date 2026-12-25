package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

// Selected rows can be off page. A fresh selection count alone cannot prove
// that its account, an earlier directory row and the latest usage still match.
func TestAccountObservationSelectionBindsDirectoryAndBothServices(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	id := f.item.ID
	get := func(path string) map[string]any {
		t.Helper()
		return credentialObservationObject(t, f.request(http.MethodGet, path, nil))
	}
	directoryVersion := func() string {
		t.Helper()
		d := get("/api/account-directory?type=all&pageSize=20")
		var version string
		for _, field := range []string{"items", "selection"} {
			var current string
			for _, v := range d[field].([]any) {
				row := v.(map[string]any)
				if row["id"] == "account:"+id {
					current, _ = row["account"].(map[string]any)["accountVersion"].(string)
				}
			}
			if current == "" || version != "" && version != current {
				t.Fatalf("missing or inconsistent account binding in %s", field)
			}
			version = current
		}
		return version
	}
	status := func() (string, string) {
		t.Helper()
		data := get("/api/account-insights/status?ids=" + url.QueryEscape(id+","+f.subject()+",missing"))
		accounts, _ := data["selectionAccounts"].(map[string]any)
		row, _ := accounts[id].(map[string]any)
		key, _ := row["accountVersion"].(string)
		revision, _ := row["authorizationRevision"].(string)
		encoded, _ := json.Marshal(accounts)
		if len(accounts) != 1 || len(row) != 2 || key == "" || revision == "" || strings.Contains(string(encoded), "@") {
			t.Fatal("selection lacks bounded non-private evidence for just the requested account")
		}
		return key, revision
	}
	key, revision := status()
	if key != directoryVersion() || get("/api/account-insights/status")["selectionAccounts"] != nil {
		t.Fatal("global status leaked selection or could not bind the selected directory row")
	}
	for _, kind := range []string{"insights", "quality"} {
		data := get("/api/account-" + kind + "?ids=" + url.QueryEscape(id+","+f.subject()))
		snapshots := data["snapshots"].(map[string]any)
		row := snapshots[id].(map[string]any)
		if row["accountVersion"] != key || row["authorizationRevision"] != revision ||
			snapshots[f.subject()].(map[string]any)["accountVersion"] != nil {
			t.Fatal("typed summary does not match the presented account", kind)
		}
	}
	if get("/api/account-insights/" + id)["accountVersion"] != key {
		t.Fatal("private usage details lost the directory binding")
	}
	expiry := time.Date(2032, 7, 1, 0, 0, 0, 0, time.UTC)
	if _, err := f.s.jobs.SetManualExpiryContext(t.Context(), id, &expiry); err != nil {
		t.Fatal(err)
	}
	if sameKey, sameRevision := status(); sameKey != key || sameRevision != revision || sameKey != directoryVersion() {
		t.Fatal("a display-only edit retired the observation")
	}
	f.s.jobs.UpdateResult(id, true, "a different saved operation")
	next, current := status()
	if next == key || current == revision || next != directoryVersion() {
		t.Fatal("new operation inherited a presented authorization")
	}
	for _, kind := range []string{"insights", "quality"} {
		for _, version := range []string{key, next} {
			stale := map[string]any{
				"ids": []string{id}, "accountVersions": map[string]string{id: version},
				"authorizationRevisions": map[string]string{id: revision},
			}
			if w := f.request(http.MethodPost, "/api/account-"+kind+"/refresh", stale); w.Code != http.StatusConflict {
				t.Fatal("a later directory read made a stale authorization usable", kind, w.Code)
			}
		}
	}
	if f.requestCount() != 0 {
		t.Fatal("read or refused selection dispatched remote work")
	}
	f.assertNoAccountWorkflow()
}

func TestAccountObservationModelsCheckDirectorySourceBeforeSending(t *testing.T) {
	f := newCredentialObservationHTTPFixture(t)
	var calls atomic.Int32
	f.s.quality.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
		return credentialObservationHTTPDoer(func(context.Context, transport.Request) (*transport.Response, error) {
			calls.Add(1)
			return &transport.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
				Body: []byte(`{"models":[{"slug":"synthetic","supported_reasoning_levels":[{"effort":"high"}]}]}`)}, nil
		}), func() {}, nil
	})
	id := f.item.ID
	initial, _ := f.s.jobs.Get(id)
	f.s.jobs.UpdateResult(id, true, "replacement")
	current, _ := f.s.jobs.Get(id)
	g := f.insights(id)[id].AuthorizationRevision
	path := "/api/account-quality/models?id=" + id + "&accountVersion="
	// A fresh grant cannot repair a stale directory choice, including the
	// settings page where the model source has no previous grant summary.
	for _, test := range []struct {
		query string
		want  int
	}{
		{"", 400},
		{current.AccountVersion() + "&accountVersion=" + current.AccountVersion(), 400},
		{initial.AccountVersion(), 409},
		{initial.AccountVersion() + "&authorizationRevision=" + g, 409},
		{current.AccountVersion() + "&authorizationRevision=" + strings.Repeat("0", 64), 409},
	} {
		w := f.request(http.MethodGet, path+test.query, nil)
		if w.Code != test.want || calls.Load() != 0 {
			t.Errorf("mismatched source: HTTP %d want %d, calls=%d", w.Code, test.want, calls.Load())
		}
	}
	for i, extra := range []string{"", "&authorizationRevision=" + g} {
		w := f.request(http.MethodGet, path+current.AccountVersion()+extra, nil)
		if w.Code != http.StatusOK || calls.Load() != int32(i+1) {
			t.Errorf("matching source: HTTP %d calls=%d", w.Code, calls.Load())
		}
	}
	f.assertNoAccountWorkflow()
}

func TestAccountObservationRefreshBindsAccountIndependentlyOfGrant(t *testing.T) {
	for _, kind := range []string{"insights", "quality"} {
		t.Run(kind, func(t *testing.T) {
			f := newCredentialObservationHTTPFixture(t)
			id := f.item.ID
			row := f.insights(id)[id]
			before := *f.account
			// An otherwise current grant must not override the mailbox
			// chosen in the directory, even when ID and times match.
			before.Email = "other@synthetic.invalid"
			if before.AccountVersion() == row.AccountVersion {
				t.Fatal("same-ID replacement retained the directory identity")
			}
			path := "/api/account-" + kind + "/refresh"
			body := map[string]any{
				"ids": []string{id}, "accountVersions": map[string]string{id: before.AccountVersion()},
				"authorizationRevisions": map[string]string{id: row.AuthorizationRevision},
			}
			if w := f.request(http.MethodPost, path, body); w.Code != http.StatusConflict || f.requestCount() != 0 {
				t.Errorf("mismatched owner: HTTP %d calls=%d", w.Code, f.requestCount())
			}
			body["accountVersions"] = map[string]string{id: row.AccountVersion}
			w := f.request(http.MethodPost, path, body)
			var r struct {
				QueryID, CheckID string
				Accepted         []string
			}
			if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &r) != nil || len(r.Accepted) != 1 || r.Accepted[0] != id {
				t.Fatal("confirmed owner not admitted exactly once", w.Code)
			}
			attempt := r.QueryID
			if kind == "quality" {
				attempt = r.CheckID
			}
			if attempt == "" {
				t.Fatal("missing attempt ID")
			}
			f.pending = map[string]credentialObservationAttempt{kind: {id: id, attemptID: attempt}}
			f.waitIdle(kind)
			calls := f.requestOperations()
			if kind == "insights" {
				if len(calls) != 2 || calls["GET https://chatgpt.com/backend-api/wham/usage"] != 1 ||
					calls["GET https://chatgpt.com/backend-api/accounts/check/v4-2023-04-27"] != 1 {
					t.Fatal("one accepted usage query must read usage and account status once each")
				}
			} else if len(calls) != 1 || calls["POST https://chatgpt.com/backend-api/codex/responses"] != 1 {
				t.Fatal("one accepted probe must dispatch once")
			}
			f.assertNoAccountWorkflow()
		})
	}
}

func TestAccountObservationMixedRefreshValidatesEntireSelection(t *testing.T) {
	for _, kind := range []string{"insights", "quality"} {
		t.Run(kind, func(t *testing.T) {
			f := newCredentialObservationHTTPFixture(t)
			account, credential := f.account.ID, f.subject()
			rows := f.insights(account, credential)
			versions := map[string]string{account: rows[account].AccountVersion}
			revisions := map[string]string{account: rows[account].AuthorizationRevision, credential: rows[credential].AuthorizationRevision}
			path := "/api/account-" + kind + "/refresh"
			submit := func(v, r map[string]string, want int) []string {
				t.Helper()
				body := map[string]any{"ids": []string{account, credential}, "authorizationRevisions": r}
				if v != nil {
					body["accountVersions"] = v
				}
				w := f.request(http.MethodPost, path, body)
				var receipt struct{ Accepted []string }
				if w.Code != want || json.Unmarshal(w.Body.Bytes(), &receipt) != nil {
					t.Fatalf("mixed selection status = %d, want %d", w.Code, want)
				}
				if want != http.StatusAccepted && (len(receipt.Accepted) != 0 || f.requestCount() != 0) {
					t.Fatal("a rejected mixed batch admitted work")
				}
				return receipt.Accepted
			}
			submit(nil, revisions, http.StatusBadRequest)
			submit(map[string]string{account: versions[account], credential: "unexpected"}, revisions, http.StatusBadRequest)
			submit(versions, map[string]string{account: revisions[account]}, http.StatusBadRequest)
			submit(versions, map[string]string{credential: revisions[credential]}, http.StatusBadRequest)
			submit(versions, map[string]string{account: revisions[account], credential: strings.Repeat("0", 64)}, http.StatusConflict)
			accepted := submit(versions, revisions, http.StatusAccepted)
			if len(accepted) != 2 || accepted[0] != account || accepted[1] != credential {
				t.Fatal("mixed selection lost one of the two distinct records")
			}
			waitAccountInsightAPI(t, func() bool {
				if kind == "quality" {
					probes := f.quality(account, credential)
					return probes[account].LastAttempt.FinishedAt != nil && probes[credential].LastAttempt.FinishedAt != nil && f.s.quality.Activity() == 0
				}
				queries := f.insights(account, credential)
				queued, active := f.s.insights.Activity()
				return queries[account].LastAttempt.FinishedAt != nil && queries[credential].LastAttempt.FinishedAt != nil && queued+active == 0
			})
			wantCalls := 4 // One usage read and one account read per subject.
			if kind == "quality" {
				wantCalls = 2
			}
			if f.requestCount() != wantCalls {
				t.Fatalf("mixed selection dispatched %d requests, want %d", f.requestCount(), wantCalls)
			}
			f.assertNoAccountWorkflow()
		})
	}
}
