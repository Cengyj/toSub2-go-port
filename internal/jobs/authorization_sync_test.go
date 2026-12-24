package jobs

import (
	"testing"
	"time"
)

func TestFindUploadAccountPreservesSelectionAndReportsAmbiguity(t *testing.T) {
	manager := NewManager(t.Context(), 1, nil, nil)
	defer manager.cancel()
	const email = "owner@example.test"
	now := time.Now()
	manager.jobs = map[string]*Job{
		"sibling-a": {ID: "sibling-a", Email: " OWNER@example.test ", CreatedAt: now},
		"sibling-b": {ID: "sibling-b", Email: email, CreatedAt: now},
		"older":     {ID: "older", Email: email, CreatedAt: now.Add(-time.Hour)},
		"unrelated": {ID: "unrelated", Email: "other@example.test", CreatedAt: now},
	}
	for _, c := range []struct {
		name, email, wantID  string
		selection            map[string]struct{}
		wantKnown, ambiguous bool
	}{
		{name: "all matches", email: email, wantID: "older", wantKnown: true, ambiguous: true},
		{name: "same creation time", email: email, wantID: "sibling-a", wantKnown: true, ambiguous: true, selection: map[string]struct{}{"sibling-a": {}, "sibling-b": {}}},
		{name: "explicit selection", email: " OWNER@example.test ", wantID: "sibling-b", wantKnown: true, selection: map[string]struct{}{"sibling-b": {}, "unrelated": {}}},
		{name: "excluded known account", email: email, wantKnown: true, selection: map[string]struct{}{"unrelated": {}}},
		{name: "unknown account", email: "unknown@example.test"},
		{name: "missing identity"},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, known, ambiguous := manager.FindUploadAccount(c.email, c.selection)
			if id != c.wantID || known != c.wantKnown || ambiguous != c.ambiguous {
				t.Fatalf("FindUploadAccount returned %q, %t, %t, want %q, %t, %t", id, known, ambiguous, c.wantID, c.wantKnown, c.ambiguous)
			}
		})
	}
}
