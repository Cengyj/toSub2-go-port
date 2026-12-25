package accountplan

import "time"

// DefaultRotationAt fixes the first reminder at creation. Existing records,
// including an explicit switch to long-term, keep their stored value.
func DefaultRotationAt(createdAt time.Time) string {
	return createdAt.UTC().Add(5 * time.Hour).Format(time.RFC3339Nano)
}
