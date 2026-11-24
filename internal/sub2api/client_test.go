package sub2api

import (
	"testing"
)

func TestAccountEmailReadsPublicMonitorSummary(t *testing.T) {
	if got := AccountEmail(map[string]any{"id": int64(4), "email": "A@example.com"}); got != "a@example.com" {
		t.Fatalf("email=%q", got)
	}
}
