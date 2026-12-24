package inventory

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/authmaterial"
)

// Replay each operation independently to check the streaming projection,
// including the immediately preceding event from a different operation.
func referenceTargetUses(i Item, target, instance string, historical bool) []Event {
	matches := func(e Event) bool {
		return e.Target == target && (instance == "" || e.Instance == instance) && e.OperationID != ""
	}
	var operations []string
	for _, e := range i.History {
		if matches(e) && !slices.Contains(operations, e.OperationID) {
			operations = append(operations, e.OperationID)
		}
	}
	filename := authmaterial.EmailFilename(i.Email)
	var uses []Event
	replaced := map[string]bool{}
	for _, id := range slices.Backward(operations) {
		var attempt UploadAttempt
		var previous Event
		for _, e := range i.History {
			if matches(e) && e.OperationID == id {
				attempt.record(e, previous)
			}
			previous = e
		}
		e := attempt.Result
		if !historical && target == "cpa" && filename != "" && e.RemoteID == filename {
			if replaced[e.Instance] {
				continue
			}
			replaced[e.Instance] = attempt.deleted || e.State == "accepted" || e.State == "verified" || e.State == "quota_pending"
		}
		if !historical && attempt.deleted {
			continue
		}
		if e.State == "claimed" && historical || e.State == "quarantined" && e.RemoteID != "" ||
			slices.Contains([]string{"dispatching", "upload_unknown", "accepted", "verified", "quota_pending", "existing"}, e.State) {
			uses = append(uses, e)
		}
	}
	return uses
}

func TestTargetUsesProjectionMatchesIndependentReplay(t *testing.T) {
	rng := rand.New(rand.NewPCG(187, 625))
	pick := func(values ...string) string { return values[rng.IntN(len(values))] }
	const email = "owner@example.invalid"
	for sample := range 240 {
		item := Item{Email: email, History: make([]Event, rng.IntN(30))}
		for n := range item.History {
			op := pick("", "one", "two", "three", "four")
			if sample%3 == 0 {
				op = "single"
			}
			item.History[n] = Event{
				At: time.Unix(int64(n), 0), OperationID: op, Target: pick("cpa", "sub2api"), Instance: pick("A", "B"),
				State: pick("accepted", "dispatching", "upload_unknown", "verified", "quota_pending", "existing",
					"claimed", "quarantined", "deleted", "deleting", "delete_unknown", "upload_failed", "available"),
				Code:     pick("", "", "CLAIMED", "LOCAL_REMOVED", "management_denied"),
				RemoteID: pick(email+".json", "", "legacy.json"), Binding: op,
			}
		}
		before := slices.Clone(item.History)
		for _, target := range []string{"cpa", "sub2api"} {
			for _, instance := range []string{"", "A", "B"} {
				for _, historical := range []bool{true, false} {
					want := referenceTargetUses(item, target, instance, historical)
					sequence := item.TargetUses(target, instance, historical)
					if got := slices.Collect(sequence); !slices.Equal(got, want) {
						t.Fatalf("sample %d %q/%q historical=%v, got %v, want %v", sample, target, instance, historical, got, want)
					}
					calls := 0
					sequence(func(Event) bool { calls++; return false })
					if calls != min(1, len(want)) {
						t.Fatal("iterator ignored early termination or retained state")
					}
				}
			}
		}
		if !slices.Equal(before, item.History) {
			t.Fatal("projection modified the source history")
		}
	}
}
