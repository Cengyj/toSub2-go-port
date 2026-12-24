package replenish

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
)

func TestSub2ProjectScopeChecksHiddenMarkersAcrossWholeListing(t *testing.T) {
	x := setup(t)
	p := x.p
	p.SourceScope = SourceProject
	now := time.Now().UTC()
	owner, row := advanceTestOwner("sub2api", x.c, "42", now.Add(-time.Minute), now)
	legacy := remote.Record{RemoteID: row.RemoteID, InScope: true}
	moved := remote.Record{RemoteID: "43", Binding: row.Binding}
	copyMarker := remote.Record{RemoteID: "44", Binding: row.Binding}
	other := owner.History[0]
	other.Binding, other.OperationID = "later", "later"
	multiple := owner
	multiple.History = []inventory.Event{owner.History[0], other}
	latest := row
	latest.Binding = other.Binding
	for _, tc := range []struct {
		name string
		item inventory.Item
		rows []remote.Record
		want bool
		err  error
	}{
		{"hidden note", owner, []remote.Record{legacy}, true, nil},
		{"marker moved outside group", owner, []remote.Record{legacy, moved}, false, nil},
		{"marker copied outside group", owner, []remote.Record{moved, legacy, copyMarker}, false, nil},
		{"marker duplicated in another group", owner, []remote.Record{row, moved}, false, ErrProjectIdentity},
		{"second local operation has no conflict", multiple, []remote.Record{legacy, moved}, true, nil},
		{"second operation is visible", multiple, []remote.Record{latest, moved}, true, nil},
		{"both operations conflict", multiple, []remote.Record{moved, legacy, {RemoteID: "44", Binding: other.Binding}}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := remote.Observation{ObservedAt: now, Records: tc.rows, IdentitiesRedacted: true, Complete: true}
			scoped, err := x.svc.scopeObservation(t.Context(), "sub2api", p, x.c, raw, []inventory.Item{tc.item})
			if !errors.Is(err, tc.err) {
				t.Fatalf("scope error = %v, want %v", err, tc.err)
			}
			if err != nil {
				return
			}
			if !scoped.Complete || len(scoped.Records) != len(raw.Records) {
				t.Fatal("project scope discarded collision evidence")
			}
			for n := range raw.Records {
				isLocal := raw.Records[n].RemoteID == "42"
				if raw.Records[n].InScope != isLocal || scoped.Records[n].InScope != (isLocal && tc.want) {
					t.Fatalf("wrong scope or observation mutation for %s", raw.Records[n].RemoteID)
				}
			}
		})
	}
}

func TestSub2ProjectScopeSeparatesManualAndInventoryEvidence(t *testing.T) {
	x := setup(t)
	p := x.p
	p.SourceScope = SourceProject
	now := time.Now().UTC()
	owner, row := advanceTestOwner("sub2api", x.c, "42", now.Add(-time.Minute), now)
	account := map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
		"client_id": protocol.DefaultCodexClientID, "email": row.Email, "chatgpt_user_id": row.UserID,
		"chatgpt_account_id": row.AccountID, "access_token": "synthetic-a", "refresh_token": "synthetic-r",
		"expires_at": "2099-01-01T00:00:00Z",
	}}
	marker, err := x.repo.ProjectUploadMarker(t.Context(), "sub2api", x.c.BaseURL, account, row.RemoteID)
	if err != nil || marker == "" {
		t.Fatal("missing synthetic manual proof", err)
	}
	legacy := remote.Record{RemoteID: row.RemoteID, InScope: true}
	moved := remote.Record{RemoteID: "43", Binding: row.Binding}
	movedManual := remote.Record{RemoteID: "44", ProjectMarker: marker}
	manual := remote.Record{RemoteID: row.RemoteID, InScope: true, ProjectMarker: marker}
	for _, tc := range []struct {
		name string
		rows []remote.Record
		want bool
	}{
		{"manual marker confirms account", []remote.Record{manual, moved}, true},
		{"stock marker confirms account", []remote.Record{row, movedManual}, true},
		{"manual proof supports legacy account", []remote.Record{legacy, moved}, true},
		{"stock receipt supports legacy account", []remote.Record{legacy, movedManual}, true},
		{"neither proof supports legacy account", []remote.Record{legacy, movedManual, moved}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := remote.Observation{ObservedAt: now, Records: tc.rows, IdentitiesRedacted: true, Complete: true}
			scoped, err := x.svc.scopeObservation(t.Context(), "sub2api", p, x.c, raw, []inventory.Item{owner})
			if err != nil || !scoped.Complete || scoped.Records[0].InScope != tc.want {
				t.Fatalf("mixed evidence, want project membership %v, complete=%v, err=%v", tc.want, scoped.Complete, err)
			}
		})
	}

	// Simulate two independently valid manual proof files with a copied
	// marker. Their filenames still identify different remote accounts.
	if _, err := x.repo.ProjectUploadMarker(t.Context(), "sub2api", x.c.BaseURL, account, "43"); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(x.svc.dataRoot, "credential-inventory", "v1", "project-uploads", "*", "*.json"))
	if err != nil || len(files) != 2 {
		t.Fatal("expected two isolated project proof files", err)
	}
	for _, path := range files {
		var proof inventory.ProjectUpload
		if err := read(path, &proof); err != nil {
			t.Fatal(err)
		}
		if proof.RemoteID == "43" {
			proof.Marker = marker
			if err := commit(t.Context(), path, proof); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, selected := range []remote.Record{manual, legacy} {
		raw := remote.Observation{ObservedAt: now, Records: []remote.Record{selected}, IdentitiesRedacted: true, Complete: true}
		if _, err := x.svc.scopeObservation(t.Context(), "sub2api", p, x.c, raw, nil); !errors.Is(err, ErrProjectIdentity) {
			t.Errorf("copied manual marker treated as reliable ownership: %v", err)
		}
	}
}

func TestProjectScopeConflictingLocalBindingFailsOnlyForRelevantRows(t *testing.T) {
	x := setup(t)
	p := x.p
	p.SourceScope = SourceProject
	now := time.Now().UTC()
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			owner, row := advanceTestOwner(target, x.c, "42", now.Add(-time.Minute), now)
			other, _ := advanceTestOwner(target, x.c, "43", now.Add(-time.Minute), now)
			other.History[0].Binding = owner.Binding
			hidden := remote.Record{RemoteID: row.RemoteID, InScope: true}
			unrelated := remote.Record{RemoteID: "44", InScope: true, Binding: "unrelated"}
			outside := row
			outside.InScope = false
			check := func(rows []remote.Record, items []inventory.Item, want bool, wantErr error) {
				t.Helper()
				raw := remote.Observation{ObservedAt: now, Records: rows, IdentitiesRedacted: target == "sub2api", Complete: true}
				got, err := x.svc.scopeObservation(t.Context(), target, p, x.c, raw, items)
				if !errors.Is(err, wantErr) || err == nil && (!got.Complete || got.Records[0].InScope != want) {
					t.Errorf("conflicting binding result err=%v, want err=%v, membership=%v", err, wantErr, want)
				}
			}
			check([]remote.Record{row}, []inventory.Item{owner, owner}, true, nil)
			for _, items := range [][]inventory.Item{{owner, other}, {other, owner}} {
				check([]remote.Record{row}, items, false, ErrProjectIdentity)
				if target == "sub2api" {
					check([]remote.Record{hidden}, items, false, ErrProjectIdentity)
				}
				check([]remote.Record{outside, unrelated}, items, false, nil)
				check([]remote.Record{unrelated}, items, false, nil)
			}
		})
	}
}
