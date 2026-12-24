package replenish

import (
	"slices"
	"testing"

	"tosub2-go-port/internal/inventory"
)

func TestCPAEmailFilenameKeepsOneLiveFileAcrossRetries(t *testing.T) {
	const instance = "https://cpa.example.test"
	const email = "owner@example.test"
	const filename = email + ".json"
	event := func(operation, name, state string) inventory.Event {
		return inventory.Event{Target: "cpa", Instance: instance, OperationID: operation,
			RemoteID: name, Binding: operation + "-marker", State: state}
	}
	item := inventory.Item{Email: email, OperationID: "other-target"}
	item.History = []inventory.Event{
		event("legacy", "tosub2-stock-legacy.json", "accepted"),
		event("first", filename, "accepted"),
		event("second", filename, "upload_unknown"),
	}
	check := func(wantPossible, wantReservations []string) {
		t.Helper()
		var possible, reservations []string
		for e := range item.TargetUses("cpa", instance, false) {
			possible = append(possible, e.OperationID)
		}
		for e := range detachedUploads(item, "cpa", instance) {
			reservations = append(reservations, e.OperationID)
		}
		if !slices.Equal(possible, wantPossible) || !slices.Equal(reservations, wantReservations) {
			t.Fatalf("possible bindings %v, detached reservations %v", possible, reservations)
		}
	}
	check([]string{"second", "first", "legacy"}, []string{"second", "legacy"})
	item.History = append(item.History, event("second", filename, "accepted"))
	check([]string{"second", "legacy"}, []string{"second", "legacy"})
	item.OperationID = "second" // current operation is already reviewed separately
	check([]string{"second", "legacy"}, []string{"legacy"})
	item.History = append(item.History, event("second", filename, "deleted"))
	check([]string{"legacy"}, []string{"legacy"})
	if count := len(slices.Collect(item.TargetUses("cpa", instance, true))); count != 3 {
		t.Fatalf("historical ownership has %d uses, want 3", count)
	}
}

func TestCPAEmailFilenameCanBeReusedAfterConfirmedDeletion(t *testing.T) {
	const instance = "https://cpa.example.test"
	const email = "owner@example.test"
	const filename = email + ".json"
	item := func(workspace string) inventory.Item {
		event := inventory.Event{Target: "cpa", Instance: instance, RemoteID: filename, Binding: workspace, OperationID: workspace, State: "accepted"}
		return inventory.Item{ID: workspace, Email: email, Workspace: workspace, Target: event.Target, Instance: instance,
			RemoteID: filename, Binding: workspace, OperationID: workspace, State: event.State, History: []inventory.Event{event}}
	}
	items := []inventory.Item{item("old-workspace"), item("new-workspace")}
	if owner := indexCPACleanupOwners(items, "cpa", instance).byID[filename]; owner != nil {
		t.Fatal("two live claims for one filename require review")
	}
	old := &items[0]
	deleted := old.History[0]
	deleted.State = "deleted"
	old.State, old.History = "deleted", append(old.History, deleted)
	owners := indexCPACleanupOwners(items, "cpa", instance)
	if owners.byID[filename] != &items[1] || owners.byBinding[old.Binding] != old {
		t.Fatal("a historical deletion obscured the new file owner or lost its original binding")
	}
}
