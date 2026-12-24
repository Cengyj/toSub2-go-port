package jobs

import (
	"fmt"
	"testing"
	"time"
)

func TestPublicAccountsScratchNeverRetainsOrRestoresAJob(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	defer m.cancel()
	at := time.Unix(1700000000, 0).UTC()
	for _, id := range []string{"first", "second"} {
		m.jobs[id] = &Job{ID: id, Email: "owner@example.test", CreatedAt: at, Status: StatusSucceeded, ResultSaved: true}
	}
	read := func(want string) {
		t.Helper()
		got := m.PublicAccountsFiltered([]string{" OWNER@example.test "})
		if got.Total != 1 || got.Stats.Completed != 1 || len(got.Accounts) != 1 || got.Accounts[0].Job.ID != want {
			t.Fatal("latest record changed", got.Total, got.Stats)
		}
		if found, ok := m.FindByEmail("owner@example.test"); !ok || found.ID != want {
			t.Fatal("lookup and list disagree")
		}
		if len(m.accountScratch) != 0 {
			t.Fatal("jobs retained between snapshots")
		}
	}
	read("second")
	delete(m.jobs, "second")
	read("first")
	delete(m.jobs, "first")
	if got := m.PublicAccountsFiltered(nil); got.Total != 0 || got.Stats != (AccountStatistics{}) || len(got.Accounts) != 0 || got.Accounts == nil {
		t.Fatal("deleted or stale rows returned")
	}
	for i := range maxAccountScratchJobs + 1 {
		id := fmt.Sprint(i)
		m.jobs[id] = &Job{ID: id, Email: id + "@example.test", Status: StatusImported}
	}
	if got := m.PublicAccountsFiltered([]string{"missing@example.test"}); got.Total != len(m.jobs) || len(got.Accounts) != 0 || m.accountScratch != nil {
		t.Fatal("oversized scratch table retained or filtered count changed")
	}
	clear(m.jobs)
	m.PublicAccounts()
	if err := m.Shutdown(t.Context()); err != nil || m.accountScratch != nil {
		t.Fatal("closing retained scratch space", err)
	}
}

func TestPublicAccountsSummarySharesIdentityWithoutRetainingRows(t *testing.T) {
	m := NewManager(t.Context(), 1, nil, nil)
	defer m.cancel()
	for i, email := range []string{" FIRST@example.test ", "first@example.test", "second@example.test", "", "  "} {
		id := fmt.Sprint(i)
		m.jobs[id] = &Job{ID: id, Email: email, Status: StatusImported}
		if got, want := m.PublicAccountSummary().Total, m.PublicAccountsFiltered([]string{"absent@example.test"}).Total; got != want || len(m.accountScratch) != 0 {
			t.Fatal("navigation and filtered page disagree", got, want)
		}
	}
	for i := range maxAccountScratchJobs + 1 {
		id := fmt.Sprint(i)
		m.jobs[id] = &Job{ID: id, Email: id + "@example.test"}
	}
	if m.PublicAccountSummary().Total != len(m.jobs) || m.accountScratch != nil {
		t.Fatal("retained oversized scratch")
	}
	clear(m.jobs)
	if m.PublicAccountSummary().Total != 0 || m.accountScratch == nil {
		t.Fatal("missing explicit zero or reusable table")
	}
	if err := m.Shutdown(t.Context()); err != nil || m.PublicAccountSummary().Total != 0 || m.accountScratch != nil {
		t.Fatal("shutdown retained account data", err)
	}
}
