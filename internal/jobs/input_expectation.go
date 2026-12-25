package jobs

import (
	"strconv"
	"time"
)

// PromptVersion is process-local. Progress within a prompt leaves it intact,
// but leaving and reentering the same stage opens a different prompt.
func (j *Job) PromptVersion() string {
	if j == nil || j.promptRevision == 0 || operationStatusForEvent(j.Status) != "waiting" {
		return ""
	}
	return strconv.FormatUint(j.promptRevision, 10)
}

func (j *Job) SameAccountPrompt(expected *Job) bool {
	return j.SameAccountAttempt(expected) && j.Status == expected.Status && j.promptRevision == expected.promptRevision
}

// InputExpectation binds a response to the exact operation and prompt shown
// to its operator. A reused job ID does not grant authority over a later run.
type InputExpectation struct {
	OperationAt   time.Time `json:"operationAt"`
	Stage         string    `json:"stage"`
	RecordVersion string    `json:"-"`
	PromptVersion string    `json:"-"`
}

// InputExpectation identifies the displayed prompt. An inactive record
// supplies no authority to respond, even if a caller still has its ID.
func (j *Job) InputExpectation() InputExpectation {
	if j == nil || j.PromptVersion() == "" || j.LastOperationAt.IsZero() {
		return InputExpectation{}
	}
	return InputExpectation{OperationAt: j.LastOperationAt, Stage: j.Status, RecordVersion: j.AccountRecordVersion(), PromptVersion: j.PromptVersion()}
}

func (expected InputExpectation) matchesRecord(job *Job) bool {
	return job != nil && expected.RecordVersion != "" && expected.RecordVersion == job.AccountRecordVersion()
}

func (m *Manager) matchesInputExpectationLocked(id string, expected InputExpectation) bool {
	job := m.jobs[id]
	return expected.matchesRecord(job) && !expected.OperationAt.IsZero() && expected.Stage != "" &&
		job.LastOperationAt.Equal(expected.OperationAt) && job.Status == expected.Stage &&
		expected.PromptVersion != "" && job.PromptVersion() == expected.PromptVersion &&
		!m.active[id].canceled()
}

// InputForStageExpected checks the displayed context and commits its input in
// one critical section.
func (m *Manager) InputForStageExpected(id string, expected InputExpectation, values map[string]any) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.matchesInputExpectationLocked(id, expected) {
		return false
	}
	return m.inputLocked(id, expected.Stage, values)
}
