package replenish

import (
	"testing"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
)

// A scheduled stock observation survives local removal. It cannot authorize
// cleanup or replace the original claim, even if the remote ID still agrees.
func TestSub2CleanupStockObservationIsOnlyAVeto(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block bool
	}{
		{"no observation", false}, {"orphan binding", true}, {"different marker same remote", true},
		{"project marker same remote", true}, {"project marker other instance", false},
		{"different instance same remote", false}, {"other resource", false}, {"visible marker moved", true},
		{"matching stock", false}, {"legacy owner key", false}, {"different operation", true}, {"different owner", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			c := inventory.Sub2CleanupIdentity{RemoteID: "51", Email: "51@example.invalid", UserID: "usr", Workspace: "ws", ClientID: protocol.DefaultCodexClientID,
				Binding: "tosub2-stock-" + advanceKey("fixture"), MarkerProof: inventory.NewSub2MarkerProof(true)}
			owner, op := advanceKey("owner"), newID()
			entry := inspectionEntry{Instance: x.c.BaseURL, OperationID: op, Binding: c.Binding, RemoteID: c.RemoteID, Generation: 1}
			key := owner + "/" + op
			switch tc.name {
			case "matching stock", "legacy owner key", "different operation", "different owner":
				if !c.CheckIssuer("stock", owner, op) {
					t.Fatal("failed to pin local stock")
				}
				if tc.name == "legacy owner key" {
					key = owner
				}
				if tc.name == "different operation" {
					entry.OperationID = newID()
				}
				if tc.name == "different owner" {
					key = advanceKey("other") + "/" + op
				}
			default:
				if tc.name == "visible marker moved" {
					entry.RemoteID = "55"
				}
				if tc.name == "project marker same remote" || tc.name == "project marker other instance" {
					c.Binding, c.ProjectMarker = "", "tosub2-upload-v1-"+advanceKey("project")
					if tc.name == "project marker other instance" {
						entry.Instance = "https://unrelated.invalid"
					}
				}
				if tc.name == "other resource" || tc.name == "different instance same remote" || tc.name == "different marker same remote" {
					entry.Binding = "tosub2-stock-" + advanceKey("other")
					if tc.name == "other resource" {
						entry.RemoteID = "55"
					}
					if tc.name == "different instance same remote" {
						entry.Instance = "https://unrelated.invalid"
					}
				}
				if !c.CheckIssuer("", "", "") {
					t.Fatal("failed to plan external marker")
				}
			}
			if tc.name != "no observation" {
				index := inspectionIndex{Schema: 1, Target: "sub2api", Items: map[string]inspectionEntry{key: entry}}
				if err := commit(t.Context(), x.svc.path("sub2api", "auto-inspections"), index); err != nil {
					t.Fatal(err)
				}
			}
			peer := c
			peer.ProjectMarker = ""
			peer.Binding = "tosub2-stock-" + advanceKey("peer")
			peer.RemoteID = "59"
			peer.MarkerProof = inventory.NewSub2MarkerProof(true)
			if !peer.CheckIssuer("", "", "") {
				t.Fatal("failed to pin peer")
			}
			blocked, err := x.svc.ConflictingSub2StockObservations(t.Context(), x.c.BaseURL, []inventory.Sub2CleanupIdentity{c, peer})
			if err != nil || blocked[c.RemoteID] != tc.block || blocked[peer.RemoteID] {
				t.Fatal("wrong inspection veto", blocked, err)
			}
		})
	}
}
