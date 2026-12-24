package jobs

import (
	"context"
	"reflect"
	"testing"
)

func TestHasLegacyAutomaticWorkIncludesCleanupButIgnoresManualWork(t *testing.T) {
	for _, scenario := range []struct {
		name, status            string
		pending, active, manual bool
		unified, expected       bool
	}{
		{name: "legacy-queued", status: StatusQueued, expected: true},
		{name: "legacy-pending-working", status: "working", pending: true, expected: true},
		{name: "legacy-running", status: StatusRunning, active: true, expected: true},
		{name: "legacy-waiting-input", status: StatusWaitingInput, active: true, expected: true},
		{name: "legacy-terminal-cleanup", status: StatusSucceeded, active: true, expected: true},
		{name: "legacy-canceled-cleanup", status: StatusCanceled, active: true, expected: true},
		{name: "legacy-finished", status: StatusSucceeded},
		{name: "legacy-interrupted-restored", status: "interrupted"},
		{name: "manual-queued", status: StatusQueued, pending: true, manual: true},
		{name: "manual-running", status: StatusRunning, active: true, manual: true},
		{name: "unified-queued", status: StatusQueued, pending: true, unified: true},
		{name: "unified-cleanup", status: StatusSucceeded, active: true, unified: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			m := NewManager(t.Context(), 2, nil, nil)
			job := &Job{ID: "legacy-repair", Email: "legacy@example.test", Operation: "relogin", LastOperationType: "automatic_relogin", Status: scenario.status}
			if scenario.manual {
				job.LastOperationType = "relogin"
			}
			if scenario.unified {
				job.Automation = AutomationRef{CycleID: "cycle", ChildID: "child", Purpose: AutomaticPurposeRepair401, PolicyRevision: 1, Target: UploadTargetCPA, ConfigRevision: "config"}
			}
			m.jobs[job.ID] = job
			if scenario.pending {
				m.pending = append(m.pending, job)
			}
			if scenario.active {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				m.active[job.ID] = &executionAttempt{ctx: ctx, cancel: cancel, finalizing: automaticTerminalStatus(scenario.status)}
			}
			before, activity := cloneJob(job), m.ActivitySnapshot()
			if found := m.HasLegacyAutomaticWork(); found != scenario.expected {
				t.Fatal("legacy migration blocker mismatch", found, scenario.expected)
			}
			if !reflect.DeepEqual(before, job) || m.ActivitySnapshot() != activity {
				t.Fatal("legacy ownership query changed an admitted operation")
			}
			m.cancel()
		})
	}
}
