package jobs

import (
	"context"
	"errors"
	"time"
)

var ErrPlanDegradationChanged = errors.New("账号或降智标记已变化，请刷新后重新确认")

type PlanDegradationSelection struct {
	ID, Email    string
	CreatedAt    time.Time
	PlanDegraded bool
}

// SetPlanDegradedChecked edits the user's local label independently of a
// subscription, a rotation reminder, or the result of any model probe.
func (m *Manager) SetPlanDegradedChecked(ctx context.Context, id string, degraded bool, expected PlanDegradationSelection) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.jobs[id]
	if !current.MatchesAccountIdentity(expected.ID, expected.Email, expected.CreatedAt) || current.PlanDegraded != expected.PlanDegraded {
		return nil, ErrPlanDegradationChanged
	}
	return m.editLocalDisplayLocked(ctx, id, func(job *Job) bool {
		changed := job.PlanDegraded != degraded
		job.PlanDegraded = degraded
		return changed
	})
}
