package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
	"tosub2-go-port/internal/testsupport"
)

func TestMain(m *testing.M) { os.Exit(testsupport.Run(m)) }
func window(bp int) remote.Window {
	return remote.Window{Status: "known", RemainingBP: bp, Source: "fixture", UpdatedAt: time.Now().UTC().Add(-time.Second), ValidUntil: time.Now().UTC().Add(time.Minute)}
}
func record(id string, bp int) remote.Record {
	return remote.Record{RemoteID: id, ObservedAt: time.Now().UTC(), QuotaID: id, InScope: true, State: remote.Normal, Plan: "plus", AccountID: "workspace", UserID: "user-" + id, Email: id + "@example.invalid", Short: window(bp), Week: window(bp)}
}
func observation(rows []remote.Record) remote.Observation {
	return remote.Observation{Complete: true, ObservedAt: time.Now().UTC(), Records: rows}
}
func TestSummedRemainingQuota(t *testing.T) {
	p := DefaultPolicy()
	p.QuotaEnabled = true
	rows := []remote.Record{}
	for i := range 10 {
		rows = append(rows, record(fmt.Sprint(i), 2000))
	}
	check := func(c int, capacity, percentage float64, lowCount, lowQuota bool) {
		t.Helper()
		v := Evaluate(p, observation(rows), time.Now())
		if v.Normal != c || v.Percent != percentage || v.Capacity != capacity || v.CountLow != lowCount || v.QuotaLow != lowQuota {
			t.Fatalf("normal %d capacity %g percent %g reason %s", v.Normal, v.Capacity, v.Percent, v.Reason)
		}
	}
	check(10, 2, 200, false, false)
	rows = append(rows, record("extra", 10000))
	check(11, 3, 300, false, false)
	for i := range rows {
		rows[i].Short = window(10000)
		rows[i].Week = window(10000)
	}
	check(11, 11, 1100, false, false)
	rows = rows[:8]
	check(8, 8, 800, true, false)
	rows = rows[:1]
	rows[0].Short = window(8000)
	rows[0].Week = window(2000)
	rows = append(rows, rows[0])
	check(1, .2, 20, true, true)
	for _, status := range []string{"missing", "failed", "unsupported", "unlimited", "stale"} {
		rows = rows[:1]
		rows[0].Short.Status = status
		v := Evaluate(p, observation(rows), time.Now())
		if v.QuotaComplete || !v.CountComplete || v.QuotaLow || !v.CountLow {
			t.Fatal(status)
		}
	}
	rows[0].Short = window(0)
	check(1, 0, 0, true, true)
	rows[0].Short.ValidUntil = time.Now().Add(-time.Minute)
	if Evaluate(p, observation(rows), time.Now()).QuotaComplete {
		t.Fatal("expired accepted")
	}
	// An early account read can age out while later pages are in flight.
	rows[0].ObservedAt = time.Now().Add(-11 * time.Minute)
	v := Evaluate(p, observation(rows), time.Now())
	if v.CountComplete || v.CountLow || v.QuotaLow || v.Records[0].State != remote.Stale || rows[0].State != remote.Normal {
		t.Fatal("expired health evidence authorized new inventory demand")
	}
	old := observation(nil)
	old.ObservedAt = time.Now().Add(-11 * time.Minute)
	if empty := Evaluate(p, old, time.Now()); empty.Complete || empty.CountLow || empty.QuotaLow {
		t.Fatal("stale empty listing authorized replenishment")
	}
}

type fixtureRemote struct {
	rows                 []remote.Record
	creates, deletes     int
	uncertain, unhealthy bool
	started, release     chan struct{}
	beforeCreate         func()
	createdRemainingBP   *int
	err                  error
}

func (f *fixtureRemote) Observe(ctx context.Context) (remote.Observation, error) {
	if f.started != nil {
		close(f.started)
		ch := f.release
		f.started = nil
		select {
		case <-ch:
		case <-ctx.Done():
			return remote.Observation{}, ctx.Err()
		}
	}
	return observation(f.rows), f.err
}
func (f *fixtureRemote) Prepare(a map[string]any, op string) (remote.Dispatch, error) {
	c := a["credentials"].(map[string]any)
	return remote.Dispatch{Digest: strings.Repeat("b", 64), Binding: op, RemoteID: op, Email: c["email"].(string), UserID: c["chatgpt_user_id"].(string), AccountID: c["chatgpt_account_id"].(string)}, nil
}
func (f *fixtureRemote) Create(ctx context.Context, d remote.Dispatch) (string, error) {
	if e := remote.CheckBeforeSend(ctx); e != nil {
		return "", e
	}
	if f.beforeCreate != nil {
		f.beforeCreate()
	}
	f.creates++
	remaining := 10000
	if f.createdRemainingBP != nil {
		remaining = *f.createdRemainingBP
	}
	r := record(d.RemoteID, remaining)
	r.Binding = d.Binding
	r.Email, r.UserID, r.AccountID = d.Email, d.UserID, d.AccountID
	if f.unhealthy {
		r.State = remote.Unknown
	}
	f.rows = append(f.rows, r)
	if f.uncertain {
		return "", remote.ErrOutcomeUnknown
	}
	return d.RemoteID, nil
}
func (f *fixtureRemote) Delete(ctx context.Context, r remote.Record) error {
	if err := remote.CheckBeforeSend(ctx); err != nil {
		return err
	}
	f.deletes++
	return nil
}

type fixture struct {
	svc   *Service
	repo  *inventory.Repository
	c     Connection
	p     Policy
	f     *fixtureRemote
	calls int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	prot, e := credentials.NewMemoryStateProtector()
	if e != nil {
		t.Fatal(e)
	}
	return setupWithProtector(t, prot)
}
func setupWithProtector(t *testing.T, prot credentials.StateProtector) *fixture {
	t.Helper()
	root := t.TempDir()
	x := &fixture{f: &fixtureRemote{}, repo: inventory.New(root, prot)}
	x.c = Connection{Configured: true, BaseURL: "https://target.invalid", Revision: "abc001", Version: Version("abc001"), Adapter: x.f}
	var e error
	x.svc, e = New(root, x.repo, Dependencies{Origin: "https://isolated.invalid", Connection: func(target string) Connection {
		c := x.c
		if target == "sub2api" && c.Sub2APIUpload == nil {
			c.Sub2APIUpload = &sub2api.UploadOptions{}
		}
		return c
	}, Guard: func(context.Context, inventory.Item) error { return nil }, Quality: func(ctx context.Context, i inventory.Item, a map[string]any, check func() error, record func(string) error) (func() error, error) {
		x.calls++
		return check, check()
	}, Refresh: func(context.Context, inventory.Item, map[string]any) (protocol.TokenSet, error) {
		return protocol.TokenSet{}, errors.New("unexpected refresh")
	}})
	if e != nil {
		t.Fatal(e)
	}
	x.p = DefaultPolicyForTarget("cpa")
	x.p.Enabled = true
	x.p.QuotaEnabled = true
	x.p.CooldownMinutes = 0
	x.p.ConfigRevision = x.c.Revision
	x.p, e = x.svc.Save(t.Context(), "cpa", x.p)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { x.svc.Close(context.Background()) })
	return x
}
func (x *fixture) add(t *testing.T, n int, activate bool) []inventory.Item {
	t.Helper()
	return x.addWithExpiry(t, n, activate, "2099-01-01T00:00:00Z")
}
func (x *fixture) addWithExpiry(t *testing.T, n int, activate bool, expiry string) []inventory.Item {
	t.Helper()
	rows := []any{}
	for i := range n {
		rows = append(rows, map[string]any{"type": "oauth", "platform": "openai", "credentials": map[string]any{"client_id": protocol.DefaultCodexClientID, "access_token": fmt.Sprintf("synthetic-a-%d", i), "refresh_token": fmt.Sprintf("synthetic-r-%d", i), "email": fmt.Sprintf("stock-%d@example.invalid", i), "chatgpt_user_id": fmt.Sprintf("stock-%d", i), "chatgpt_account_id": "workspace", "expires_at": expiry}})
	}
	b, _ := json.Marshal(rows)
	batch, e := x.repo.Import(t.Context(), newID(), []inventory.File{{Name: "synthetic.json", Data: b}})
	if e != nil || batch.Status != "complete" {
		t.Fatalf("import %v %v", batch, e)
	}
	items := []inventory.Item{}
	for _, r := range batch.Results {
		i, e := x.repo.Get(t.Context(), r.ID)
		if e != nil {
			t.Fatal(e)
		}
		if r.Status == "saved" && (r.Code != "SAVED_AVAILABLE" || i.State != "available") {
			t.Fatalf("new stock was not available: %s / %s", r.Code, i.State)
		}
		if !activate && r.Status == "saved" {
			testsupport.LegacyPendingStock(t, x.svc.dataRoot, i.ID)
			i, e = x.repo.Get(t.Context(), i.ID)
			if e != nil || i.State != "pending" {
				t.Fatal("legacy pending fixture", e)
			}
		}
		items = append(items, i)
	}
	return items
}

func (x *fixture) addDistinctStock(t *testing.T, suffix string) inventory.Item {
	t.Helper()
	rows := []any{map[string]any{"type": "oauth", "platform": "openai", "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "access_token": "synthetic-a-" + suffix, "refresh_token": "synthetic-r-" + suffix,
		"email": "stock-" + suffix + "@example.invalid", "chatgpt_user_id": "stock-" + suffix,
		"chatgpt_account_id": "workspace", "expires_at": "2099-01-01T00:00:00Z",
	}}}
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := x.repo.Import(t.Context(), newID(), []inventory.File{{Name: "synthetic-" + suffix + ".json", Data: encoded}})
	if err != nil || batch.Status != "complete" || len(batch.Results) != 1 {
		t.Fatalf("import distinct stock: batch=%+v error=%v", batch, err)
	}
	item, err := x.repo.Get(t.Context(), batch.Results[0].ID)
	if err != nil || item.State != "available" {
		t.Fatalf("distinct stock unavailable: item=%+v error=%v", item, err)
	}
	return item
}

func (x *fixture) act(t *testing.T, action string) Run {
	t.Helper()
	r, e := x.svc.Act(t.Context(), "cpa", action, newID(), x.p.Revision, x.c.Revision)
	if e != nil {
		t.Fatal(e)
	}
	return r
}

func TestRecoveryRechecksReadableItemRevision(t *testing.T) {
	x := setup(t)
	item := x.add(t, 1, true)[0]
	claimed, err := x.repo.ClaimSelected(t.Context(), "cpa", x.c.BaseURL, x.c.Version, x.p.Revision, newID(), selections(item)[0])
	if err != nil {
		t.Fatal(err)
	}
	stale := claimed
	stale.Revision--
	if _, err := x.svc.Recover(t.Context(), stale); !errors.Is(err, inventory.ErrConflict) {
		t.Fatal("recovery accepted an outdated revision", err)
	}
	path := filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "items", item.ID+".json")
	if err := os.WriteFile(path, []byte("unreadable"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := x.svc.Recover(t.Context(), claimed); !errors.Is(err, inventory.ErrUnavailable) {
		t.Fatal("unreadable journal was treated as a changed revision", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "unreadable" || x.f.creates+x.f.deletes != 0 {
		t.Fatal("failed recovery mutated local or remote state", err)
	}
}
func TestDemandAndExplicitActivation(t *testing.T) {
	x := setup(t)
	items := x.add(t, 2, false)
	x.p.TargetCount = 3
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	remaining := 700
	x.f.createdRemainingBP = &remaining
	x.f.rows = []remote.Record{record("one", 500), record("two", 1000), record("three", 800)}
	if r := x.act(t, "automatic"); r.Code != "inventory_empty" || r.StockShortfall == nil || *r.StockShortfall != (StockShortfall{Total: 2, Pending: 2}) || x.f.creates != 0 || r.Observation == nil || r.Observation.Percent != 23 || r.Observation.CountLow || !r.Observation.QuotaLow {
		t.Fatal(r)
	}
	for _, i := range items {
		if _, e := x.repo.Activate(t.Context(), []inventory.Selection{{ID: i.ID, Revision: i.Revision}}, true); e != nil {
			t.Fatal(e)
		}
	}
	r := x.act(t, "preview")
	if r.Code != "plan_ready" || x.calls != 0 || x.f.creates != 0 {
		t.Fatal(r)
	}
	r = x.act(t, "automatic")
	if r.Code != "satisfied" || r.Dispatched != 1 || r.Accepted != 1 || r.Observation.Normal != 4 || r.Observation.Percent != 30 || x.f.creates != 1 {
		t.Fatal(r)
	}
	if x.act(t, "automatic").Dispatched != 0 || x.calls != 1 {
		t.Fatal("extra dispatch")
	}
	x.p.TargetCount, x.p.ThresholdPercent = 5, 80
	if _, err := x.svc.Save(t.Context(), "cpa", x.p); err != nil {
		t.Fatal(err)
	}
	runs, _, err := x.svc.Runs("cpa", r.OperationID, 1, 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("read historical run: %v", err)
	}
	got := runs[0]
	start, end := got.InitialObservation, got.Observation
	if got.PolicySnapshot == nil || got.PolicySnapshot.TargetCount != 3 || got.PolicySnapshot.ThresholdPercent != 30 ||
		start == nil || start.ObservedRecords == nil || *start.ObservedRecords != 3 || start.CountLow || !start.QuotaLow || start.Percent != 23 ||
		end == nil || end.ObservedRecords == nil || *end.ObservedRecords != 4 || end.QuotaLow || end.Percent != 30 ||
		len(start.Records) != 0 || len(end.Records) != 0 {
		t.Fatalf("historical run lost its original policy or observation: %+v", got)
	}
}
func TestUnresolvedDispatchSurvivesRestart(t *testing.T) {
	x := setup(t)
	x.add(t, 3, true)
	x.f.uncertain = true
	x.f.unhealthy = true
	r := x.act(t, "execute")
	if r.Code != "upload_result_unknown" || x.f.creates != 1 {
		t.Fatal(r)
	}
	old := x.svc
	old.Close(context.Background())
	var e error
	x.svc, e = New(old.dataRoot, x.repo, old.deps)
	if e != nil {
		t.Fatal(e)
	}
	again, e := x.svc.Act(t.Context(), "cpa", "execute", r.OperationID, x.p.Revision, x.c.Revision)
	if e != nil || again.Code != r.Code {
		t.Fatal(again, e)
	}
	if r = x.act(t, "execute"); r.Code != "count_incomplete" || x.f.creates != 1 {
		t.Fatal(r)
	}
	x.f.rows[0].State = remote.Normal
	x.f.rows[0].QuotaID = "recovered-quota"
	x.f.rows[0].Week.Status = "missing"
	// The known independent identity enters the count even though one
	// quota window is missing. A separate available item can fill the gap.
	r = x.act(t, "execute")
	if r.Code != "upload_result_unknown" || x.f.creates != 2 || r.InitialObservation == nil || r.InitialObservation.Normal != 1 || r.InitialObservation.QuotaComplete {
		if r.InitialObservation != nil {
			t.Fatalf("code=%s creates=%d summary normal=%d count-complete=%v quota-complete=%v reason=%s rows=%+v", r.Code, x.f.creates,
				r.InitialObservation.Normal, r.InitialObservation.CountComplete, r.InitialObservation.QuotaComplete, r.InitialObservation.Reason, r.InitialObservation.Records)
		}
		t.Fatal(r)
	}
}
func TestCleanupRequiresBindingAndFreshProof(t *testing.T) {
	x := setup(t)
	x.p.TargetCount = 1
	x.p.QuotaEnabled = false
	var e error
	x.p, e = x.svc.Save(t.Context(), "cpa", x.p)
	if e != nil {
		t.Fatal(e)
	}
	x.add(t, 1, true)
	if r := x.act(t, "execute"); r.Accepted != 1 {
		t.Fatal(r)
	}
	_, e = x.svc.Act(t.Context(), "cpa", "cleanup", newID(), x.p.Revision, x.c.Revision)
	if !errors.Is(e, ErrPaused) {
		t.Fatal(e)
	}
	x.p.CleanupEnabled = true
	x.p, e = x.svc.Save(t.Context(), "cpa", x.p)
	if e != nil {
		t.Fatal(e)
	}
	x.f.rows[0].State = remote.Rejected
	if x.act(t, "cleanup").Cleaned != 0 {
		t.Fatal("one 401")
	}
	x.f.rows[0].State = remote.Invalid
	x.f.rows[0].CleanupProof = "current"
	x.f.rows[0].ProofAt = time.Now()
	original := x.f.rows[0]
	x.f.rows[0].UserID = "replacement"
	if x.act(t, "cleanup").Cleaned != 0 {
		t.Fatal("replaced identity")
	}
	x.f.rows[0] = original
	if x.act(t, "cleanup-preview").Planned != 1 || x.f.deletes != 0 {
		t.Fatal("preview mutated")
	}
	if x.act(t, "cleanup").Cleaned != 1 || x.f.deletes != 1 {
		t.Fatal("owned cleanup missing")
	}
}

func TestCleanupRejectsAmbiguousBindingAndExpiredProof(t *testing.T) {
	x, _, remoteTarget := prepareCleanup(t)
	original := remoteTarget.rows[0]
	copy := original
	copy.RemoteID = "copied-binding"
	copy.InScope = false
	remoteTarget.rows = append(remoteTarget.rows, copy)
	if preview := x.act(t, "cleanup-preview"); preview.Planned != 0 {
		t.Fatal("preview accepted a duplicated binding", preview)
	}
	if run := x.act(t, "cleanup"); run.CleanupDispatched != 0 || remoteTarget.deletes != 0 {
		t.Fatal("cleanup sent a delete for a duplicated binding", run)
	}
	remoteTarget.rows = []remote.Record{original}
	remoteTarget.rows[0].ProofAt = time.Now().Add(-11 * time.Minute)
	if preview := x.act(t, "cleanup-preview"); preview.Planned != 0 {
		t.Fatal("preview accepted expired evidence", preview)
	}
	remoteTarget.rows[0] = original
	if run := x.act(t, "cleanup"); run.Cleaned != 1 || remoteTarget.deletes != 1 {
		t.Fatal("cleanup did not accept a unique binding with fresh evidence", run)
	}
}

type cleanupFixture struct {
	*fixtureRemote
	preflight, receipt, absenceErr error
	reads, lookups                 int
	present                        bool
}

func (f *cleanupFixture) Observe(ctx context.Context) (remote.Observation, error) {
	f.reads++
	return f.fixtureRemote.Observe(ctx)
}

func (f *cleanupFixture) Delete(ctx context.Context, record remote.Record) error {
	if f.preflight != nil {
		return errors.Join(remote.ErrUnsent, f.preflight)
	}
	if e := f.fixtureRemote.Delete(ctx, record); e != nil {
		return e
	}
	return f.receipt
}

func (f *cleanupFixture) Absent(context.Context, string) (bool, error) {
	f.lookups++
	if f.present {
		return false, nil
	}
	return f.absenceErr == nil, f.absenceErr
}

func prepareCleanup(t *testing.T) (*fixture, inventory.Item, *cleanupFixture) {
	t.Helper()
	x := setup(t)
	item := x.add(t, 1, true)[0]
	x.p.TargetCount, x.p.QuotaEnabled, x.p.CleanupEnabled = 1, false, true
	var e error
	x.p, e = x.svc.Save(t.Context(), "cpa", x.p)
	if e != nil {
		t.Fatal(e)
	}
	if r := x.act(t, "execute"); r.Accepted != 1 {
		t.Fatal(r)
	}
	x.f.rows[0].State, x.f.rows[0].CleanupProof, x.f.rows[0].ProofAt = remote.Invalid, "terminal", time.Now()
	f := &cleanupFixture{fixtureRemote: x.f}
	x.c.Adapter = f
	return x, item, f
}

func TestCleanupManagementStageAndFence(t *testing.T) {
	for _, rejected := range []error{remote.ErrManagementForbidden, remote.ErrManagementLocked} {
		for _, sent := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/sent=%t", code(rejected), sent), func(t *testing.T) {
				x, item, f := prepareCleanup(t)
				wantState, wantSends := "verified", 0
				if sent {
					f.receipt, wantSends = rejected, 1
				} else {
					f.preflight = rejected
				}
				r := x.act(t, "cleanup")
				got, e := x.repo.Get(t.Context(), item.ID)
				if e != nil || got.State != wantState || r.CleanupDispatched != wantSends || f.deletes != wantSends || r.Code != code(rejected) || r.Cleaned != 0 || r.Pending != 0 {
					t.Fatalf("state=%s sends=%d run=%+v error=%v", got.State, f.deletes, r, e)
				}
				reads := f.reads
				f.preflight, f.receipt = nil, nil
				if next := x.act(t, "automatic"); next.Code == r.Code || reads >= f.reads {
					t.Fatal("scheduled check did not recover on the same connection", next.Code)
				}
				if observed := x.act(t, "observe"); observed.Observation == nil || !observed.Observation.Complete {
					t.Fatal("explicit observation did not recheck target", observed.Code)
				}
				if next := x.act(t, "auto-cleanup"); next.Code != "cleanup_complete" || next.Cleaned != 1 {
					t.Fatal("target did not honor the ownership state after manual reconciliation", next)
				}
			})
		}
	}
}

func TestUncertainCleanupRecoversViaSingleResourceWithoutRepeatingDelete(t *testing.T) {
	x, item, f := prepareCleanup(t)
	x.c.Revision = "def002"
	x.c.Version = Version(x.c.Revision)
	x.p.ConfigRevision = x.c.Revision
	var err error
	x.p, err = x.svc.Save(t.Context(), "cpa", x.p)
	if err != nil {
		t.Fatal(err)
	}
	f.receipt = remote.ErrOutcomeUnknown
	r := x.act(t, "cleanup")
	if r.Code != "delete_result_unknown" || r.CleanupDispatched != 1 || r.Pending != 1 || r.Cleaned != 0 {
		t.Fatal(r)
	}
	old := x.svc
	if err := old.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	var e error
	x.svc, e = New(old.dataRoot, x.repo, old.deps)
	if e != nil {
		t.Fatal(e)
	}
	f.rows = nil
	f.absenceErr = remote.ErrManagementForbidden
	if checked := x.act(t, "observe"); checked.Observation == nil || !checked.Observation.CountComplete || checked.Code != checked.Observation.Reason || checked.InspectionCode != "management_forbidden" || f.deletes != 1 || f.lookups != 1 {
		t.Fatal(checked, f.deletes, f.lookups)
	}
	got, e := x.repo.Get(t.Context(), item.ID)
	if e != nil || got.State != "delete_unknown" {
		t.Fatal("absence check failure erased recovery evidence", got.State, e)
	}
	f.absenceErr = nil
	if again := x.act(t, "auto-cleanup"); again.Code != "cleanup_complete" || f.lookups != 2 {
		t.Fatal("automatic job did not retry the read-only absence check", again.Code)
	}
	x.act(t, "observe")
	got, e = x.repo.Get(t.Context(), item.ID)
	if e != nil || got.State != "deleted" || got.Code != "absence_confirmed" || f.deletes != 1 || f.lookups != 2 || got.CleanupOperationID != r.OperationID || got.CleanupConfigVersion != x.c.Version || got.CleanupPolicyVersion != x.p.Revision || got.ConfigVersion == x.c.Version {
		t.Fatal("local recovery did not bind the exact deletion", got.State, got.Code, f.deletes, f.lookups, e)
	}
	checkReceipt := func(run Run) {
		t.Helper()
		if run.OperationID != r.OperationID || run.Code != "delete_result_unknown" || run.Pending != 1 ||
			len(run.CleanupResults) != 1 || run.CleanupResults[0].Outcome != "unknown" || run.CleanupResults[0].VerificationCode != "absence_confirmed" {
			t.Fatal("missing subsequent absence check or changed original delivery result", run.Code, run.CleanupResults)
		}
	}
	for _, filter := range []string{r.OperationID, ""} {
		runs, _, err := x.svc.Runs("cpa", filter, 1, 100)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, run := range runs {
			if run.OperationID == r.OperationID {
				checkReceipt(run)
				found = true
			}
		}
		if !found {
			t.Fatal("original cleanup missing from run history")
		}
	}
	replay, err := x.svc.Act(t.Context(), "cpa", r.Action, r.OperationID, r.PolicyRevision, r.ConfigRevision)
	if err != nil || f.deletes != 1 || f.lookups != 2 {
		t.Fatal("original receipt required more remote I/O", err, f.deletes, f.lookups)
	}
	checkReceipt(replay)
}

func TestRunLookupFromAnotherProcess(t *testing.T) {
	const id = "isolated-live-inspection"
	if root := os.Getenv("TOSUB2_RUN_LOOKUP_FIXTURE"); root != "" {
		reader, err := New(root, nil, Dependencies{})
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close(t.Context())
		rows, total, err := reader.Runs("cpa", id, 1, 10)
		if err != nil || total != 1 || rows[0].Code != "started" {
			t.Fatal("running inspection was reported interrupted", err, rows)
		}
		return
	}
	x := setup(t)
	started, resume := make(chan struct{}), make(chan struct{})
	x.f.started, x.f.release = started, resume
	finished := make(chan error, 1)
	go func() {
		_, err := x.svc.Act(t.Context(), "cpa", "observe", id, x.p.Revision, x.c.Revision)
		finished <- err
	}()
	<-started
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRunLookupFromAnotherProcess$")
	child.Env = append(os.Environ(), "TOSUB2_RUN_LOOKUP_FIXTURE="+x.svc.dataRoot)
	output, err := child.CombinedOutput()
	close(resume)
	if runErr := <-finished; err != nil || runErr != nil {
		t.Fatal(err, runErr, string(output))
	}
}
func TestConcurrentAdmissionAndPolicyChanges(t *testing.T) {
	x := setup(t)
	x.add(t, 1, true)
	started, release := make(chan struct{}), make(chan struct{})
	x.f.started, x.f.release = started, release
	end := make(chan Run, 1)
	p := x.p
	go func() {
		r, _ := x.svc.Act(t.Context(), "cpa", "automatic", newID(), p.Revision, x.c.Revision)
		end <- r
	}()
	<-started
	if _, e := x.svc.Act(t.Context(), "cpa", "observe", newID(), p.Revision, x.c.Revision); !errors.Is(e, ErrBusy) {
		t.Fatal(e)
	}
	p.Enabled = false
	if _, e := x.svc.Save(t.Context(), "cpa", p); e != nil {
		t.Fatal(e)
	}
	close(release)
	if r := <-end; r.Code != "revision_changed" || x.f.creates != 0 {
		t.Fatal(r)
	}
	x.svc.Pause(true)
	if _, e := x.svc.Act(t.Context(), "cpa", "execute", newID(), p.Revision, x.c.Revision); !errors.Is(e, ErrPaused) {
		t.Fatal(e)
	}
}
func TestIncompleteManagementNeverMutates(t *testing.T) {
	x := setup(t)
	x.add(t, 1, true)
	x.f.err = remote.ErrManagementForbidden
	r := x.act(t, "automatic")
	if r.Code != "management_forbidden" || r.Observation.CountComplete || x.f.creates != 0 {
		t.Fatal(r)
	}
}

func TestQuotaUnknownIndependentCountAndExisting(t *testing.T) {
	x := setup(t)
	x.p.TargetCount = 2
	x.p.ConfigRevision = x.c.Revision
	var e error
	x.p, e = x.svc.Save(t.Context(), "cpa", x.p)
	if e != nil {
		t.Fatal(e)
	}
	row := record("named", 1000)
	row.Short.Status = "missing"
	x.f.rows = []remote.Record{row}
	x.add(t, 2, true)
	r := x.act(t, "execute")
	if r.Dispatched != 1 || r.Observation.Normal != 2 || r.Code != "quota_incomplete" {
		t.Fatal(r)
	}
	x.p.TargetCount = 3
	x.p, e = x.svc.Save(t.Context(), "cpa", x.p)
	if e != nil {
		t.Fatal(e)
	}
	all, e := x.repo.Snapshot(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	for _, i := range all {
		if i.State == "available" {
			existing := record("preexisting", 1000)
			existing.Email, existing.UserID, existing.AccountID = i.Email, i.UserID, i.Workspace
			existing.InScope = false
			x.f.rows = append(x.f.rows, existing)
		}
	}
	r = x.act(t, "execute")
	if r.Code != "inventory_empty" || len(r.CandidateSkips) != 1 || r.CandidateSkips[0].Code != "remote_exists" || r.Dispatched != 0 || x.f.creates != 1 {
		t.Fatal(r)
	}
}
func TestLateAcceptedDuringShutdownAndDrain(t *testing.T) {
	x := setup(t)
	x.add(t, 1, true)
	arrived := make(chan struct{})
	release := make(chan struct{})
	x.f.beforeCreate = func() { close(arrived); <-release }
	complete := make(chan Run, 1)
	go func() {
		r, _ := x.svc.Act(context.Background(), "cpa", "execute", newID(), x.p.Revision, x.c.Revision)
		complete <- r
	}()
	<-arrived
	x.svc.Pause(true)
	if x.svc.Activity() != 1 {
		t.Fatal("active dispatch omitted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if !errors.Is(x.svc.Close(ctx), context.DeadlineExceeded) {
		t.Fatal("early drain claim")
	}
	close(release)
	r := <-complete
	if r.Accepted != 1 {
		t.Fatal(r)
	}
	rows, e := x.repo.Snapshot(context.Background())
	if e != nil || rows[0].State != "accepted" || x.svc.Activity() != 0 {
		t.Fatal(rows, e)
	}
}

func TestManualReceiptInspectionOnlyReadsSelectedUploads(t *testing.T) {
	x, old, f := prepareCleanup(t)
	f.receipt = remote.ErrOutcomeUnknown
	if run := x.act(t, "cleanup"); run.Pending != 1 || f.deletes != 1 {
		t.Fatal(run, f.deletes)
	}
	f.rows = nil
	f.absenceErr = remote.ErrManagementForbidden
	items := x.add(t, 2, true)
	var selected inventory.Item
	for _, i := range items {
		if i.ID != old.ID {
			selected = i
		}
	}
	run := x.manual(t, "cpa", newID(), selections(selected))
	if run.Code != "manual_upload_complete" || run.InspectionCode != "" || run.Accepted != 1 || len(run.Results) != 1 ||
		run.Results[0].ID != selected.ID || run.Results[0].State != "verified" || f.lookups != 0 || f.deletes != 1 || f.creates != 2 {
		t.Fatalf("manual receipt crossed into another operation: code=%s inspection=%s results=%+v reads=%d deletes=%d creates=%d", run.Code, run.InspectionCode, run.Results, f.lookups, f.deletes, f.creates)
	}
	got, err := x.repo.Get(t.Context(), old.ID)
	if err != nil || got.State != "delete_unknown" {
		t.Fatal("unrelated delete receipt changed", got.State, err)
	}
}
