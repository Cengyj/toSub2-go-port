package inventory

import (
	"slices"
	"strings"
	"testing"
)

func TestUploadCheckpointUsesTheSameDelivery(t *testing.T) {
	current := Event{OperationID: "original-op", Target: "cpa", Instance: "https://target.invalid",
		Generation: 2, ConfigVersion: 3, PolicyVersion: 4, Binding: "binding-a", Digest: strings.Repeat("a", 64),
		RemoteID: "item@example.invalid.json", State: "verified", Code: "remote_verified"}
	accepted := current
	accepted.State, accepted.Code = "accepted", "remote_accepted"
	quota := current
	quota.State, quota.Code = "quota_pending", "remote_quota_pending"
	before := []Event{accepted, quota, current}
	history := slices.Clone(before)
	label := func(e Event) Update { return Update{State: e.State, Code: e.Code, RemoteID: e.RemoteID} }
	for _, want := range before {
		if got, ok := checkpointHealth(history, current, label(want)); !ok || got != want {
			t.Fatal("lost the original event", want.State)
		}
	}
	if got, ok := checkpointHealth(history, current, Update{}); !ok || got != accepted || !slices.Equal(before, history) {
		t.Fatal("a missing health label supplied a later result or mutated the journal")
	}
	for name, change := range map[string]func(*Event){
		"operation":   func(e *Event) { e.OperationID = "other-op" },
		"target":      func(e *Event) { e.Target = "sub2api" },
		"instance":    func(e *Event) { e.Instance = "https://other.invalid" },
		"config":      func(e *Event) { e.ConfigVersion++ },
		"policy":      func(e *Event) { e.PolicyVersion++ },
		"generation":  func(e *Event) { e.Generation++ },
		"binding":     func(e *Event) { e.Binding = "binding-b" },
		"digest":      func(e *Event) { e.Digest = strings.Repeat("b", 64) },
		"destination": func(e *Event) { e.RemoteID = "other@example.invalid.json" },
		"cleanup":     func(e *Event) { e.CleanupOperationID = "deletion" },
		"intent":      func(e *Event) { e.State, e.Code = "dispatching", "upload_intent" },
		"refusal":     func(e *Event) { e.State, e.Code = "available", "management_denied" },
		"invalid":     func(e *Event) { e.Code = "remote_verified" },
	} {
		t.Run(name, func(t *testing.T) {
			e := accepted
			change(&e)
			in := []Event{e, current}
			if _, ok := checkpointHealth(in, current, Update{}); ok {
				t.Fatal("restored a missing delivery from unrelated evidence")
			}
			if got, ok := checkpointHealth(in, current, label(e)); !ok || got != current {
				t.Fatal("unproven status replaced the item's independent evidence")
			}
		})
	}
}
