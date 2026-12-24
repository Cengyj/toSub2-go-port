package console

import (
	"errors"
	"slices"
	"strings"

	"tosub2-go-port/internal/jobs"
)

// Explicit uploads can finish a paused repair. Only a completely successful
// upload to its original backend, confirming every pending ID, acknowledges
// the saved intent. Stale snapshots never clear a newer operation's state.
func (s *Server) finishManualRepairTransfers(selected []*jobs.Job, updatedByEmail map[string][]int64) error {
	for _, job := range selected {
		ids := updatedByEmail[strings.ToLower(strings.TrimSpace(job.Email))]
		complete := len(job.AutoRepairPendingAccountIDs) > 0
		for _, id := range job.AutoRepairPendingAccountIDs {
			complete = complete && slices.Contains(ids, int64(id))
		}
		if !complete {
			continue
		}
		if _, err := s.jobs.CommitAutoRepair(job, nil, "", true); err != nil && !errors.Is(err, jobs.ErrAutoRepairSuperseded) {
			return err
		}
	}
	return nil
}
