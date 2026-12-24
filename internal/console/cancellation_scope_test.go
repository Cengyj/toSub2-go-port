package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"tosub2-go-port/internal/jobs"
)

// An accepted stop does not end execution ownership. While cleanup is held,
// two tabs must not both count the same stop, release the order or rewrite
// the metadata. A later queue entry still needs an independent stop.
func TestStopAllDuringWorkerCleanup(t *testing.T) {
	s, m, root := trashConsole(t)
	hold := make(chan struct{})
	finish := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(func() { finish(); _ = m.Shutdown(context.Background()) })
	m.SetRunner(func(ctx context.Context, _ *jobs.Job, emit func(jobs.JobEvent)) error {
		emit(jobs.JobEvent{Stage: "phone_otp", Status: jobs.StatusWaitingInput})
		<-ctx.Done()
		<-hold
		return ctx.Err()
	})
	j, err := m.Submit(jobs.Spec{ID: "a-active", Email: "active@synthetic.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	m.Start()
	waitConsoleState(t, m, j.ID, func(j *jobs.Job) bool { return j.Status == "phone_otp" })
	p := &smsTestProvider{blocking: true}
	order, _ := p.GetNumber(t.Context())
	if !s.installSMSLease(j.ID, p, order) {
		t.Fatal("missing active lease")
	}
	scope := func() jobs.CancellationScope { return m.PublicAccountsFiltered(nil).Cancellation }
	stop := func(version string) *httptest.ResponseRecorder {
		return selectedActionPost(s, "cancel-all", "", http.Header{"X-Account-Cancellation-Version": {version}})
	}
	selected := scope()
	if selected.Count != 1 || selected.Version == "" || stop("wrong-scope").Code != 409 || p.releases.Load() != 0 {
		t.Fatal("an unrelated confirmation could affect the active order")
	}
	start := make(chan struct{})
	replies := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { <-start; replies <- stop(selected.Version) }()
	}
	close(start)
	status := map[int]int{}
	for range 2 {
		res := <-replies
		status[res.Code]++
		if res.Code == 200 {
			var receipt struct {
				Canceled            int
				CancellationVersion string
			}
			if json.Unmarshal(res.Body.Bytes(), &receipt) != nil || receipt.Canceled != 1 || receipt.CancellationVersion != selected.Version {
				t.Error("stop receipt did not bind the one selected worker")
			}
		}
	}
	if status[200] != 1 || status[409] != 1 || p.releases.Load() != 1 || p.completes.Load() != 0 {
		t.Errorf("two requests for one stop: HTTP %v, releases %d, completions %d", status, p.releases.Load(), p.completes.Load())
	}
	if current := scope(); current.Count != 0 || current.Version != "empty" || m.ActivitySnapshot().Running != 1 {
		t.Errorf("cleanup should retain activity only, actionable count %d", current.Count)
	}
	metadata := filepath.Join(root, "job-meta.json")
	before, err := os.Stat(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if stop(selected.Version).Code != 409 {
		t.Error("replayed stop was accepted")
	}
	if canceled, err := m.CancelWithError(j.ID); canceled || err != nil {
		t.Error("single stop counted the same cancellation again")
	}
	if n, err := m.CancelAllWithError(); n != 0 || err != nil {
		t.Error("legacy stop counted the same cancellation again")
	}
	if after, err := os.Stat(metadata); err != nil || !os.SameFile(before, after) {
		t.Error("replaying a settled stop rewrote account metadata")
	}
	next, err := m.Submit(jobs.Spec{ID: "b-queued", Email: "queued@synthetic.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	current := scope()
	ids, err := m.CancelAllSelected(current.Version)
	if err != nil || current.Count != 1 || current.Version == selected.Version || len(ids) != 1 || ids[0] != next.ID {
		t.Errorf("expected only the new queue entry, scope %d, returned %d, error %v", current.Count, len(ids), err)
	}
	if activity := m.ActivitySnapshot(); activity.Running != 1 || activity.Queued != 0 || p.releases.Load() != 1 {
		t.Fatal("stopping the queued job disturbed the worker in cleanup")
	}
}
