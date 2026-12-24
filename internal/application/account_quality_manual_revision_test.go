package application

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func TestManualProbeSelectionIsCheckedBeforeAndAfterAcquiringOwnership(t *testing.T) {
	f, c := newQualityControllerFixture(t)
	c.StartManualProbes(t.Context())
	enableQualityFixture(t, c, nil)
	id := f.job.ID
	subject, ok, err := c.subjects.Lookup(id)
	if err != nil || !ok || !subject.CanQuery || subject.AccountVersion == "" || subject.Revision == "" {
		t.Fatal("missing account projection", err)
	}
	var clients, requests atomic.Int32
	c.transportFactory = func(string) (protocol.Doer, func(), error) {
		clients.Add(1)
		return qualityDoer(func(_ context.Context, request transport.Request) (*transport.Response, error) {
			requests.Add(1)
			return manualResponse(request, manualDrawing), nil
		}), func() {}, nil
	}
	const request = "manual-versioned"
	start := func(version, revision string) (ManualProbeRecord, error) {
		return c.StartManualProbeForSelection(t.Context(), id, request, modelprobe.PelicanTask, nil, version, revision)
	}
	for _, cond := range [][2]string{{"replaced", subject.Revision}, {subject.AccountVersion, "old-grant"}, {subject.AccountVersion, ""}} {
		if got, err := start(cond[0], cond[1]); !errors.Is(err, accountquality.ErrSuperseded) || got.RequestID != "" {
			t.Fatal("incorrect or incomplete selection admitted", err)
		}
	}
	// Simulate either revision changing after selection, with a real local
	// query lease. The next attempt also proves rejection released ownership.
	for _, change := range []string{"directory", "authorization"} {
		before := subject
		if change == "directory" {
			before.AccountVersion = "replaced"
		} else {
			before.Revision = "old-grant"
		}
		if grant, err := c.acquireManualProbeGrant(t.Context(), before); !errors.Is(err, accountquality.ErrSuperseded) || grant != nil {
			t.Fatal("grant for a replacement was accepted", change, err)
		}
	}
	if clients.Load() != 0 || requests.Load() != 0 || c.Activity() != 0 || c.ManualProbe(id).RequestID != "" {
		t.Fatal("a rejection opened a transport, claimed a request or leaked ownership")
	}
	first, err := start(subject.AccountVersion, subject.Revision)
	if err != nil || first.State != "running" || first.AccountVersion != subject.AccountVersion || first.AuthorizationRevision != subject.Revision {
		t.Fatal("current selection was not admitted", err)
	}
	if got := waitManual(t, c, id); got.State != "success" || got.SVG != manualDrawing {
		t.Fatal("current drawing did not settle")
	}
	replay, err := start(subject.AccountVersion, subject.Revision)
	if err != nil || replay.State != "success" || replay.RequestID != request || clients.Load() != 1 || requests.Load() != 1 || c.Activity() != 0 {
		t.Fatal("same selection did not reuse the original receipt exactly once", err)
	}
}

func TestManualProbeDoesNotAdoptReusedAccountIDWithMatchingGrant(t *testing.T) {
	f, c := newQualityControllerFixture(t)
	c.StartManualProbes(t.Context())
	enableQualityFixture(t, c, nil)
	id := f.job.ID
	row, ok := f.manager.QueryAccount(id)
	if !ok {
		t.Fatal("missing account")
	}
	current := readOnlyAccountEntry(f.store.Root, row)
	// Hold ID, operation clock and file statistics fixed. Only the email
	// changed, so the existing authorization revision deliberately collides.
	row.Email = "previous@example.test"
	old := readOnlyAccountEntry(f.store.Root, row)
	if current.Revision != old.Revision || current.AccountVersion() == old.AccountVersion() {
		t.Fatal("fixture did not isolate identity from authorization")
	}
	const request = "original-request"
	finished := time.Now().UTC()
	previous := &manualProbeAttempt{accountRevision: old.Revision,
		record: ManualProbeRecord{ID: id, AccountVersion: old.AccountVersion(), AuthorizationRevision: old.Revision, RequestID: request, Task: modelprobe.PelicanTask,
			State: "success", SVG: manualDrawing, FinishedAt: &finished}}
	m := c.manual
	m.mu.Lock()
	m.records[id], m.seen[id+"|"+request] = previous, previous
	m.observeHTTP(previous)
	m.mu.Unlock()
	if got, err := c.ManualProbeWithAuthorization(id, "", current.Revision); err != nil || got.State != "idle" || got.RequestID != "" || got.SVG != "" {
		t.Error("current account adopted the previous drawing", err)
	}
	if got, err := c.ManualProbeWithAuthorization(id, request, old.Revision); err != nil || !got.Stale || got.RequestID != request || got.SVG != "" {
		t.Error("original receipt exposed old drawing or lost its request ID", err)
	}
	if got, err := c.CancelManualProbeWithAuthorization(t.Context(), id, request, old.Revision); err != nil || !got.Stale || got.SVG != "" {
		t.Error("late cancellation exposed old drawing", err)
	}
	if got, err := c.StartManualProbeWithAuthorization(t.Context(), id, request, modelprobe.PelicanTask, nil, current.Revision); !errors.Is(err, accountquality.ErrSuperseded) || got.SVG != "" {
		t.Error("request replay adopted an old drawing", err)
	}
	if got := observedHTTP(t, c, id); got != nil {
		t.Error("manual HTTP observation leaked to new account")
	}
}

func TestManualProbeCurrentReadSeparatesReceiptAndCleanup(t *testing.T) {
	f, c := newQualityControllerFixture(t)
	id := f.job.ID
	current, ok, err := c.subjects.Lookup(id)
	if err != nil || !ok || !current.CanQuery || current.Revision == "" {
		t.Fatal("missing current account", err)
	}
	// Control the response and the later worker release independently. No
	// transport is needed to exercise the read-only projection.
	const previous, request = "previous-revision", "previous-request"
	finished := time.Now().UTC()
	cooldown := finished.Add(time.Hour)
	m := c.manual
	for _, phase := range []string{"executing", "cleanup", "settled", "replaced"} {
		t.Run(phase, func(t *testing.T) {
			old := &manualProbeAttempt{accountRevision: previous,
				record: ManualProbeRecord{ID: id, AccountVersion: current.AccountVersion, AuthorizationRevision: previous, RequestID: request,
					Task: modelprobe.PelicanTask, State: "running", Model: "previous-model"}}
			if phase != "executing" {
				old.record.State, old.record.HTML = "success", "previous-picture"
				old.record.FinishedAt, old.record.NextAllowedAt = &finished, &cooldown
			}
			busy := phase == "executing" || phase == "cleanup"
			m.mu.Lock()
			m.records[id], m.seen[id+"|"+request], m.active = old, old, 0
			if busy {
				m.active = 1
				old.cancel = func() { t.Error("read cancelled the original operation") }
			}
			if phase == "replaced" {
				now := &manualProbeAttempt{accountRevision: current.Revision, record: ManualProbeRecord{
					ID: id, AccountVersion: current.AccountVersion, AuthorizationRevision: current.Revision, RequestID: "current-request", State: "success",
					Task: modelprobe.PelicanTask, SVG: manualDrawing,
				}}
				m.records[id], m.seen[id+"|"+now.record.RequestID] = now, now
			}
			before := old.record
			m.mu.Unlock()
			observed, err := c.ManualProbeWithAuthorization(id, "", current.Revision)
			if busy {
				if !errors.Is(err, accountquality.ErrBusy) || observed.RequestID != "" || observed.State == "running" || c.Activity() != 1 {
					t.Errorf("old work reported as current or released early: %s, %v", observed.State, err)
				}
			} else if phase == "settled" {
				want := ManualProbeRecord{ID: id, AccountVersion: current.AccountVersion, AuthorizationRevision: current.Revision, State: "idle",
					Task: modelprobe.PelicanTask, NextAllowedAt: &cooldown}
				if err != nil || !reflect.DeepEqual(observed, want) || c.Activity() != 0 {
					t.Errorf("old work blocked current read or lost cooldown: %s, %v", observed.State, err)
				}
			} else if err != nil || observed.RequestID != "current-request" || observed.Stale || observed.SVG != manualDrawing {
				t.Error("new result was hidden by a previous attempt", err)
			}
			original, err := c.ManualProbeWithAuthorization(id, request, previous)
			if err != nil || !original.Stale || original.RequestID != request || original.AuthorizationRevision != previous ||
				original.HTML != "" || original.SVG != "" || (original.State == "running") != busy {
				t.Error("original receipt exposed a drawing or lost its state", err)
			}
			if legacy := c.ManualProbe(id); phase != "replaced" && !reflect.DeepEqual(legacy, original) ||
				phase == "replaced" && !reflect.DeepEqual(legacy, observed) {
				t.Error("ID-only read lost its legacy result")
			}
			for _, invalid := range [][2]string{{request, current.Revision}, {"", previous}} {
				row, err := c.ManualProbeWithAuthorization(id, invalid[0], invalid[1])
				if !errors.Is(err, accountquality.ErrSuperseded) || row.HTML != "" || row.SVG != "" {
					t.Error("obsolete ordinary read or mismatched receipt was accepted", err)
				}
			}
			if old.record != before {
				t.Fatal("a read amended the stored receipt")
			}
		})
	}
}
