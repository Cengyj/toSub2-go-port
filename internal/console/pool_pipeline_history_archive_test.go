package console

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

// Hash the external manifest's literal wire inputs, independently of the
// reader's key generation and timestamp formatting.
func historyFixtureDigest(input string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(input)))
}

func assertArchivePage(t *testing.T, s *Server, path string, total int, expected ...string) {
	t.Helper()
	w := frontendRequest(s, http.MethodGet, path, nil, s.token)
	var page struct {
		Items []poolHistoryTestRow `json:"items"`
		Total int                  `json:"total"`
	}
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Items == nil {
		t.Fatalf("invalid response for %s: HTTP %d", path, w.Code)
	}
	ids := make([]string, len(page.Items))
	for i, row := range page.Items {
		ids[i] = row.OperationID
	}
	if page.Total != total || !slices.Equal(ids, expected) {
		t.Fatalf("%s got total=%d ids=%v, want %d %v", path, page.Total, ids, total, expected)
	}
}

func TestPoolHistoryArchiveFiltersListsBeforePagingAndKeepsExactReceipts(t *testing.T) {
	s := localReadConsole(t, 5, 0)
	base := time.Unix(1700000000, 0).UTC()
	dir := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1")
	cycle := historyPoolCycle("archived-cycle", "sub2api", base.Add(3*time.Second+47*time.Nanosecond))
	cycle.Configuration.Policy.Enabled = true
	child := historyPoolChild(cycle, "archived-repair-child", "not_admitted")
	child.Code = "not_admitted"
	cycle.Children = []poolPipelineChild{child}
	claim := replenish.ClaimRef{ID: strings.Repeat("a", 64), OperationID: "archived-upload-child", Generation: 1}
	run := replenish.Run{Schema: 1, OperationID: "local-00000003", Target: "sub2api", Action: "auto-maintain",
		At: base.Add(3 * time.Second), FinishedAt: cycle.FinishedAt, Pending: 33, Code: "automatic_attention",
		ConfigRevision: cycle.Configuration.ConfigRevision, PolicyRevision: cycle.Configuration.Policy.Revision,
		PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: 5}, Claims: []replenish.ClaimRef{claim},
		CleanupStage:   &replenish.RunStage{Code: "automatic_disabled"},
		ReplenishStage: &replenish.RunStage{Code: "gap_rechecked", Pending: 33},
		Results:        []replenish.UploadResult{{ID: claim.ID, OperationID: claim.OperationID, State: "available", Outcome: "not_sent", Code: "gap_rechecked"}}}
	cycle.Maintenance = poolMaintenanceProjection(run)
	writeSafetyDocument(t, filepath.Join(dir, "sub2api", "runs", run.OperationID+".json"), run)
	writePoolHistoryCycle(t, s, cycle)
	document := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Last: &cycle}
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	// Same operation and instant on a different target.
	other := replenish.Run{Schema: 1, OperationID: "local-00000001", Target: "cpa", Action: "preview", At: base.Add(time.Second), FinishedAt: base.Add(2 * time.Second), Code: "plan_ready"}
	writeSafetyDocument(t, filepath.Join(dir, "cpa", "runs", other.OperationID+".json"), other)
	keys := []string{
		historyFixtureDigest("cycle\nsub2api\narchived-cycle\n2023-11-14T22:13:23.000000047Z"),
		historyFixtureDigest("run\nsub2api\nlocal-00000003\n2023-11-14T22:13:23Z"),
		historyFixtureDigest("run\nsub2api\nlocal-00000001\n2023-11-14T22:13:21Z"),
		historyFixtureDigest("run\nsub2api\nlocal-00000002\n2023-11-14T22:13:22.000000001Z"), // stale
		historyFixtureDigest("cycle\nsub2api\nlocal-00000004\n2023-11-14T22:13:24Z"),         // wrong kind
	}
	path := filepath.Join(s.poolPipeline.root, "history-archive.json")
	writeSafetyDocument(t, path, map[string]any{"schemaVersion": 1, "keys": keys})
	before := poolHistoryFiles(t, s.cfg.OutputRoot)
	for _, prefix := range []string{"/api/pool-monitor/runs?", "/api/inventory/runs?"} {
		assertArchivePage(t, s, prefix+"target=sub2api&page=1&pageSize=2", 3, "local-00000004", "local-00000002")
		assertArchivePage(t, s, prefix+"target=sub2api&page=2&pageSize=2", 3, "local-00000000")
		assertArchivePage(t, s, prefix+"target=sub2api&page=3&pageSize=2", 3)
		assertArchivePage(t, s, prefix+"page=1&pageSize=10", 4, "local-00000004", "local-00000002", "local-00000001", "local-00000000")
		assertArchivePage(t, s, prefix+"target=sub2api&operationId=local-00000001", 1, "local-00000001")
	}
	assertArchivePage(t, s, "/api/inventory/run-summary?target=sub2api&page=2&pageSize=2", 3, "")
	for _, id := range []string{cycle.ID, child.Ref.ChildID, run.OperationID, claim.OperationID} {
		assertArchivePage(t, s, "/api/pool-monitor/runs?operationId="+id, 1, cycle.ID)
	}
	for _, id := range []string{run.OperationID, claim.OperationID} {
		assertArchivePage(t, s, "/api/inventory/runs?operationId="+id, 1, run.OperationID)
	}
	if rows, count, err := s.replenish.RunsContext(t.Context(), "sub2api", "", 1, 10); err != nil || count != 5 || len(rows) != 5 {
		t.Fatal("display archive affected receipt authority", count, err)
	}
	if !reflect.DeepEqual(before, poolHistoryFiles(t, s.cfg.OutputRoot)) {
		t.Fatal("reading archived history modified files")
	}
	// A partial archive cannot hide a nested receipt whose run was not archived.
	writeSafetyDocument(t, path, map[string]any{"schemaVersion": 1, "keys": keys[:1]})
	assertArchivePage(t, s, "/api/pool-monitor/runs?target=sub2api&pageSize=2", 5, "local-00000004", cycle.ID)
}

func TestPoolHistoryArchiveNeverHidesCurrentOrResolvedParent(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	cycle := historyPoolCycle("retained-cycle", "cpa", time.Unix(1700000000, 0).UTC())
	cycle.Maintenance.Code, cycle.Maintenance.FinishedAt = "not_started", time.Time{}
	writePoolHistoryCycle(t, s, cycle)
	writeSafetyDocument(t, filepath.Join(s.poolPipeline.root, "history-archive.json"), map[string]any{
		"schemaVersion": 1, "keys": []string{historyFixtureDigest("cycle\ncpa\nretained-cycle\n2023-11-14T22:13:20Z")},
	})
	current := cycle
	current.Phase, current.FinishedAt = "finalizing", time.Time{}
	document := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: &current}
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 1, cycle.ID)
	document.Current, document.Last = nil, &cycle
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
	// A new receipt contradicting the archived non-admission must still
	// trigger the normal ownership check.
	unexpected := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "cpa", "runs", cycle.Maintenance.OperationID+".json")
	writeSafetyDocument(t, unexpected, replenish.Run{Schema: 1, Target: "cpa", Action: "observe", OperationID: cycle.Maintenance.OperationID, At: cycle.StartedAt})
	if w := frontendRequest(s, http.MethodGet, "/api/pool-monitor/runs", nil, s.token); w.Code < 500 {
		t.Fatal("archived non-admission hid an ownership conflict", w.Code)
	}
	if err := os.Remove(unexpected); err != nil {
		t.Fatal(err)
	}
	cycle.Phase, cycle.Resolution, cycle.ResolvedAt = "resolved", "finish-waiting", cycle.FinishedAt
	if err := s.poolPipeline.saveDocument(t.Context(), &document); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 1, cycle.ID)
}

func TestPoolHistoryArchiveKeepsOtherReceiptsAfterRestart(t *testing.T) {
	s := localReadConsole(t, 1, 0)
	writeSafetyDocument(t, filepath.Join(s.poolPipeline.root, "history-archive.json"), map[string]any{
		"schemaVersion": 1, "keys": []string{historyFixtureDigest("run\nsub2api\nlocal-00000000\n2023-11-14T22:13:20Z")},
	})
	start := time.Unix(1699999999, 0).UTC()
	waiting := replenish.Run{Schema: 1, Target: "sub2api", Action: "execute", OperationID: "waiting-receipt", At: start, Code: "waiting_account"}
	unknown := replenish.Run{Schema: 1, Target: "sub2api", Action: "execute", OperationID: "uncertain-receipt", At: start.Add(-time.Second), FinishedAt: start, Code: "upload_result_unknown", Pending: 1}
	for _, run := range []replenish.Run{waiting, unknown} {
		writeSafetyDocument(t, filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", run.OperationID+".json"), run)
	}
	restored := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(restored.Close)
	for _, server := range []*Server{s, restored} {
		for _, path := range []string{"/api/pool-monitor/runs", "/api/inventory/runs"} {
			assertArchivePage(t, server, path, 2, waiting.OperationID, unknown.OperationID)
			assertArchivePage(t, server, path+"?operationId=local-00000000", 1, "local-00000000")
		}
	}
}

func TestPoolHistoryArchiveInvalidFileShowsFullHistory(t *testing.T) {
	s := localReadConsole(t, 1, 0)
	path := filepath.Join(s.poolPipeline.root, "history-archive.json")
	key := historyFixtureDigest("run\nsub2api\nlocal-00000000\n2023-11-14T22:13:20Z")
	valid := fmt.Sprintf(`{"schemaVersion":1,"keys":[%q]}`, key)
	showAll := func() {
		t.Helper()
		assertArchivePage(t, s, "/api/pool-monitor/runs", 1, "local-00000000")
		assertArchivePage(t, s, "/api/inventory/runs", 1, "local-00000000")
	}
	showAll()
	for _, body := range []string{
		"{", valid + "{}", strings.Replace(valid, "1,", "2,", 1),
		strings.Replace(valid, "1,", "1,\"schemaVersion\":1,", 1),
		strings.Replace(valid, "1,", "1,\"other\":true,", 1),
		strings.Replace(valid, "]", ",null]", 1),
		strings.Replace(valid, "]", ",\"invalid\"]", 1),
		strings.Replace(valid, "]", ",\""+key+"\"]", 1),
	} {
		if err := privatefile.Write(t.Context(), path, []byte(body)); err != nil {
			t.Fatal(err)
		}
		showAll()
	}
	if err := privatefile.Write(t.Context(), path, []byte(valid)); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 0)
	assertArchivePage(t, s, "/api/inventory/runs", 0)
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		showAll()
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	showAll()
}

func writeArchiveFixture(tb testing.TB, path string, n int) {
	tb.Helper()
	keys := make([]string, n)
	for i := range keys {
		keys[i] = historyFixtureDigest(fmt.Sprintf("run\nsub2api\nsynthetic-%08d\n2023-11-14T22:13:20Z", i))
	}
	data, err := json.Marshal(map[string]any{"schemaVersion": 1, "keys": keys})
	if err != nil {
		tb.Fatal(err)
	}
	if err := privatefile.Write(tb.Context(), path, data); err != nil {
		tb.Fatal(err)
	}
}

func TestPoolHistoryArchiveVersionedReuse(t *testing.T) {
	s := localReadConsole(t, 2, 0)
	path := filepath.Join(s.poolPipeline.root, "history-archive.json")
	a := historyFixtureDigest("run\nsub2api\nlocal-00000000\n2023-11-14T22:13:20Z")
	b := historyFixtureDigest("run\nsub2api\nlocal-00000001\n2023-11-14T22:13:21Z")
	data := writeSafetyDocument(t, path, map[string]any{"schemaVersion": 1, "keys": []string{a}})
	if runtime.GOOS == "linux" {
		// Recent Linux ctimes cannot be reused, even after repeated reads.
		one, two := s.readPoolHistoryArchive(t.Context()), s.readPoolHistoryArchive(t.Context())
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(one) != 1 || len(two) != 1 || privatefile.VersionOf(info).Inode == 0 && reflect.ValueOf(one).Pointer() == reflect.ValueOf(two).Pointer() {
			t.Fatal("recent Linux change was trusted")
		}
		time.Sleep(1100 * time.Millisecond)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	first, second := s.readPoolHistoryArchive(t.Context()), s.readPoolHistoryArchive(t.Context())
	reused := reflect.ValueOf(first).Pointer() == reflect.ValueOf(second).Pointer()
	versioned := privatefile.VersionOf(info).Inode != 0
	if len(first) != 1 || len(second) != 1 || reused != versioned {
		t.Fatalf("strong version=%t, reused=%t", versioned, reused)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if archive := s.readPoolHistoryArchive(ctx); archive != nil {
		t.Fatal("canceled read exposed the cached archive")
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 1, "local-00000001")
	assertArchivePage(t, s, "/api/inventory/runs", 1, "local-00000001")
	replace := []byte(strings.Replace(string(data), a, b, 1))
	if len(replace) != len(data) || string(data) == string(replace) {
		t.Fatal("bad replacement fixture")
	}
	if err := os.WriteFile(path, replace, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/inventory/runs", 1, "local-00000000")
	assertArchivePage(t, s, "/api/pool-monitor/runs", 1, "local-00000000")
	if !first.includes("run", "sub2api", "local-00000000", time.Unix(1700000000, 0)) {
		t.Fatal("refresh changed an in-use archive")
	}
	if err := privatefile.Write(t.Context(), path, data); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/pool-monitor/runs", 1, "local-00000001")
	if err := privatefile.Write(t.Context(), path, []byte("{")); err != nil {
		t.Fatal(err)
	}
	assertArchivePage(t, s, "/api/inventory/runs", 2, "local-00000001", "local-00000000")
}

func TestPoolHistoryArchiveCacheBoundAndInvalidation(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	path := filepath.Join(s.poolPipeline.root, "history-archive.json")
	cache := &s.poolPipeline.history.archive
	writeArchiveFixture(t, path, 1)
	// No version proof must never match a real file, including on a
	// platform where this particular file has no inode/ctime evidence.
	cache.Store(&poolHistoryArchiveSnapshot{keys: poolHistoryArchive{[32]byte{}: {}}})
	if got := s.readPoolHistoryArchive(t.Context()); !got.includes("run", "sub2api", "synthetic-00000000", time.Unix(1700000000, 0)) {
		t.Fatal("unverified snapshot displaced the manifest")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := s.readPoolHistoryArchive(t.Context()); got != nil || cache.Load() != nil {
		t.Fatal("removed manifest kept cached keys")
	}
	writeArchiveFixture(t, path, 16385)
	if got := s.readPoolHistoryArchive(t.Context()); len(got) != 16385 || cache.Load() != nil {
		t.Fatal("larger manifest must stay readable without entering cache")
	}
}

func TestPoolHistoryArchiveConcurrentReplacement(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	path := filepath.Join(s.poolPipeline.root, "history-archive.json")
	keys := []string{historyFixtureDigest("run\nsub2api\nfirst-key\n2023-11-14T22:13:20Z"),
		historyFixtureDigest("run\nsub2api\nsecond-key\n2023-11-14T22:13:20Z")}
	replace := func(n int) { writeSafetyDocument(t, path, map[string]any{"schemaVersion": 1, "keys": keys[n : n+1]}) }
	at := time.Unix(1700000000, 0)
	replace(0)
	first := s.readPoolHistoryArchive(t.Context())
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for range 32 {
				got := s.readPoolHistoryArchive(t.Context())
				// A file change during validation may show everything.
				if got != nil && (len(got) != 1 || got.includes("run", "sub2api", "first-key", at) == got.includes("run", "sub2api", "second-key", at)) {
					t.Error("concurrent read observed a mixed generation")
					return
				}
			}
		})
	}
	for i := range 8 {
		replace(i % 2)
	}
	readers.Wait()
	if !first.includes("run", "sub2api", "first-key", at) || !s.readPoolHistoryArchive(t.Context()).includes("run", "sub2api", "second-key", at) {
		t.Fatal("concurrent replacement lost the old or new snapshot")
	}
}

func BenchmarkPoolHistoryArchiveRead12288(b *testing.B) {
	s := localReadConsole(b, 0, 0)
	path := filepath.Join(s.poolPipeline.root, "history-archive.json")
	writeArchiveFixture(b, path, 12288)
	if runtime.GOOS == "linux" {
		time.Sleep(1100 * time.Millisecond)
	}
	if len(s.readPoolHistoryArchive(b.Context())) != 12288 {
		b.Fatal("invalid fixture")
	}
	b.ReportAllocs()
	for b.Loop() {
		if len(s.readPoolHistoryArchive(b.Context())) != 12288 {
			b.Fatal("incomplete archive")
		}
	}
}

func TestPoolHistoryArchiveNeverHidesPendingRunOnSameKey(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	at := time.Unix(1700000000, 0).UTC()
	cycle := historyPoolCycle("archive-parent", "sub2api", at)
	run := replenish.Run{Schema: 1, OperationID: "archive-operation", Target: "sub2api", Action: "observe", Code: "satisfied",
		At: at, FinishedAt: cycle.FinishedAt, PolicyRevision: cycle.Configuration.Policy.Revision, ConfigRevision: cycle.Configuration.ConfigRevision,
		PolicySnapshot: &replenish.RunPolicy{IntervalMinutes: 5}}
	cycle.Maintenance = poolMaintenanceProjection(run)
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", run.OperationID+".json")
	writeSafetyDocument(t, filepath.Join(s.poolPipeline.root, "history-archive.json"), map[string]any{
		"schemaVersion": 1, "keys": []string{
			historyFixtureDigest("run\nsub2api\narchive-operation\n2023-11-14T22:13:20Z"),
			historyFixtureDigest("cycle\nsub2api\narchive-parent\n2023-11-14T22:13:20Z"),
		},
	})
	const pool = "/api/pool-monitor/runs?target=sub2api"
	const inventory = "/api/inventory/runs?target=sub2api"
	const summary = "/api/inventory/run-summary?target=sub2api&page=1&pageSize=10"
	for _, nested := range []bool{false, true} {
		id := run.OperationID
		if nested {
			writePoolHistoryCycle(t, s, cycle)
			id = cycle.ID
		}
		writeSafetyDocument(t, path, run)
		assertArchivePage(t, s, pool, 0)
		assertArchivePage(t, s, inventory, 0)
		for _, code := range []string{"waiting_account", "local_commit_pending", "upload_result_unknown", "delete_unknown", "account_preparation_review", "account_wait_ended_review", "automatic_attention"} {
			changed := run
			changed.Code = code
			switch code {
			case "waiting_account":
				changed.FinishedAt = time.Time{}
			case "automatic_attention":
				changed.ReplenishStage = &replenish.RunStage{Code: "local_commit_pending"}
			}
			writeSafetyDocument(t, path, changed)
			for name, check := range map[string]struct{ path, id string }{
				"unified": {pool, id}, "legacy": {inventory, run.OperationID}, "summary": {summary, ""},
			} {
				t.Run(fmt.Sprintf("nested=%t/%s/%s", nested, code, name), func(t *testing.T) {
					assertArchivePage(t, s, check.path, 1, check.id)
				})
			}
			assertArchivePage(t, s, pool+"&operationId="+run.OperationID, 1, id)
		}
		// A positive pending count can refer exclusively to older holds.
		confirmed := run
		confirmed.Pending = 33
		writeSafetyDocument(t, path, confirmed)
		assertArchivePage(t, s, pool, 0)
		assertArchivePage(t, s, inventory, 0)
		assertArchivePage(t, s, summary, 0)
		// The same older holds with a different final code still settle
		// this run, but conflict with an existing parent's original result.
		confirmed.Code = "automatic_attention"
		writeSafetyDocument(t, path, confirmed)
		if nested {
			assertArchivePage(t, s, pool, 1, id)
		} else {
			assertArchivePage(t, s, pool, 0)
		}
		assertArchivePage(t, s, inventory, 0)
		assertArchivePage(t, s, summary, 0)
	}
}

func TestPoolHistoryArchiveObsoleteReviewCannotHideUnsettledReceipt(t *testing.T) {
	s := localReadConsole(t, 0, 0)
	at := time.Unix(1700000000, 0).UTC()
	run := replenish.Run{Schema: 1, OperationID: "older-operation", Target: "sub2api", Action: "automatic", Code: "quota_incomplete",
		At: at, FinishedAt: at.Add(time.Second), Planned: 1, Dispatched: 1, Accepted: 1}
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", run.OperationID+".json")
	writeSafetyDocument(t, path, run)
	const pool = "/api/pool-monitor/runs?target=sub2api"
	assertClearHistory(t, s, "sub2api", 0, 1)
	writeReview := func(r replenish.Run) {
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		writeSafetyDocument(t, filepath.Join(s.poolPipeline.root, poolArchiveFilename), poolArchiveFile{SchemaVersion: 1, Keys: []string{
			historyFixtureDigest("legacy-review\nsub2api\nolder-operation\n2023-11-14T22:13:20Z"),
			historyFixtureDigest("legacy-receipt\n" + string(data)),
		}})
	}
	writeReview(run)
	assertArchivePage(t, s, pool, 1, run.OperationID)
	assertArchivePage(t, s, "/api/inventory/runs?target=sub2api", 1, run.OperationID)
	assertArchivePage(t, s, "/api/inventory/run-summary?target=sub2api&page=1&pageSize=10", 1, "")
	assertArchivePage(t, s, pool+"&operationId="+run.OperationID, 1, run.OperationID)
	assertClearHistory(t, s, "sub2api", 0, 1)
	if got, err := s.replenish.InspectRunReceipt(t.Context(), run.Target, run.OperationID); err != nil || got.Settled() || got.Accepted != 1 {
		t.Fatal("display review changed delivery evidence")
	}
	run.Pending++
	writeSafetyDocument(t, path, run)
	assertArchivePage(t, s, pool, 1, run.OperationID)
	run.Code = "upload_result_unknown"
	writeSafetyDocument(t, path, run)
	writeReview(run)
	assertArchivePage(t, s, pool, 1, run.OperationID)
}
