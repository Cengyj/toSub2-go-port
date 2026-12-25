package jobs

import (
	"context"
	"errors"
	"time"
)

var ErrRotationChanged = errors.New("账号或轮转时间已变化，请刷新后重新确认")

type RotationSelection struct {
	ID, Email  string
	CreatedAt  time.Time
	RotationAt string
}

// SetRotationChecked changes only the local rotation reminder. Clearing it
// selects long-term use without changing either source of account expiry.
func (m *Manager) SetRotationChecked(ctx context.Context, id string, value *time.Time, expected RotationSelection) (*Job, error) {
	rotationAt := ""
	if value != nil {
		var err error
		rotationAt, err = NormalizeExpiry(value.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return nil, errors.New("轮转时间无效")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.jobs[id]
	if !current.MatchesAccountIdentity(expected.ID, expected.Email, expected.CreatedAt) || current.RotationAt != expected.RotationAt {
		return nil, ErrRotationChanged
	}
	return m.editLocalDisplayLocked(ctx, id, func(job *Job) bool {
		changed := job.RotationAt != rotationAt
		job.RotationAt = rotationAt
		return changed
	})
}
