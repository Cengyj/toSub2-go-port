package replenish

import (
	"strconv"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// A name in the CPA list is enough to count one physical file. Establishing
// whose delivery it was requires the operation marker and the full identity.
func TestRoundPhysicalAndDeliveryVisibility(t *testing.T) {
	p := DefaultPolicy()
	p.TotalLimit, p.TargetCount = 4, 3
	for _, source := range []string{"account", "credentials"} {
		for _, shape := range []string{"checkpoint", "live", "both"} {
			if source == "account" && shape != "checkpoint" {
				continue
			}
			for _, tc := range []struct {
				name      string
				free, gap int
			}{
				{"missing", 3, 2},
				{"matching", 3, 3},
				{"opaque exact file", 3, 2},
				{"opaque different file", 2, 2},
				{"wrong owner", 3, 2},
				{"other source", 3, 2},
				{"unknown note", 3, 2},
				{"copied marker", 2, 2},
				{"duplicate id", 2, 2},
			} {
				t.Run(source+"/"+shape+"/"+tc.name, func(t *testing.T) {
					const name = "member@example.invalid.json"
					saved := RoundSave{Source: source, OperationID: "one", RemoteID: name, Marker: "original", Email: "member@example.invalid", UserID: "member", WorkspaceID: "workspace"}
					run := Run{Target: "cpa"}
					if shape != "live" {
						run.RoundSaves = []RoundSave{saved}
					}
					if shape != "checkpoint" {
						run.savedThisRound = []inventory.Item{{OperationID: "one", RemoteID: name, Binding: "original",
							Email: saved.Email, UserID: saved.UserID, Workspace: saved.WorkspaceID}}
					}
					row := remote.Record{RemoteID: name, Email: saved.Email, UserID: saved.UserID, AccountID: saved.WorkspaceID, State: remote.Disabled}
					if source == "account" {
						row.ProjectMarker = saved.Marker
					} else {
						row.Binding = saved.Marker
					}
					rows := []remote.Record{row}
					switch tc.name {
					case "missing":
						rows = nil
					case "opaque exact file":
						rows[0].RemoteID = remote.CPAFileReference(name)
						rows[0].Binding, rows[0].ProjectMarker = "", ""
					case "opaque different file":
						rows[0].RemoteID = remote.CPAFileReference("other@example.invalid.json")
						rows[0].Binding, rows[0].ProjectMarker = "", ""
					case "wrong owner":
						rows[0].UserID = "someone-else"
					case "other source":
						rows[0].Binding, rows[0].ProjectMarker = rows[0].ProjectMarker, rows[0].Binding
					case "unknown note":
						rows[0].UnrecognizedNote = true
					case "copied marker":
						row.RemoteID = "copy@example.invalid.json"
						rows = append(rows, row)
					case "duplicate id":
						rows = append(rows, row)
					}
					o := Summary{CountLow: true, Records: rows}
					got := run.capacity(p, o)
					if got.countGap != tc.gap || got.totalFree != tc.free {
						t.Fatalf("free=%d gap=%d, want free=%d gap=%d", got.totalFree, got.countGap, tc.free, tc.gap)
					}
				})
			}
		}
	}
}

func TestRoundOpaqueCPAVisibilityAtFinalReview(t *testing.T) {
	const name = "member@example.invalid.json"
	for _, tc := range []struct {
		name, file string
		need       int
		want       error
	}{
		{"independent free slot", name, 2, nil},
		{"physical limit", "unrelated@example.invalid.json", 2, errTotalLimit},
		{"no ownership proof", name, 1, ErrGapClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultPolicy()
			p.TargetCount, p.TotalLimit = tc.need, 2
			r := Run{Target: "cpa", Accepted: 1, Dispatched: 1, RoundSaves: []RoundSave{{Source: "account", OperationID: "original", RemoteID: name, Marker: "account-marker"}}}
			row := remote.Record{RemoteID: remote.CPAFileReference(tc.file), InScope: true, State: remote.Disabled, Reason: "manager_disabled", ObservedAt: time.Now().UTC()}
			live := remote.Observation{Complete: true, ObservedAt: row.ObservedAt, Records: []remote.Record{row}}
			var service Service
			c := service.newDeliveryCondition(t.Context(), r.Target, p, Connection{}, &r, Summary{CountLow: true})
			if err := c.check(live); err != tc.want || !c.checked || r.Accepted != 1 || r.Dispatched != 1 {
				t.Fatal("incorrect preflight decision", err, r.Accepted, r.Dispatched)
			}
		})
	}
}

// A hidden note is permissible only for an otherwise unambiguous restricted
// listing. Copies in other groups are just as relevant as in-scope copies.
func TestRoundSub2VisibilityAcrossGroups(t *testing.T) {
	p := DefaultPolicy()
	p.TargetCount = 1
	for _, source := range []string{"account", "credentials"} {
		for _, tc := range []struct {
			name string
			gap  int
		}{
			{"visible", 1}, {"hidden", 1}, {"other group", 1},
			{"copied", 0}, {"moved", 0}, {"unrecognized", 0}, {"other source", 0},
		} {
			t.Run(source+"/"+tc.name, func(t *testing.T) {
				save := RoundSave{Source: source, OperationID: "confirmed", RemoteID: "1", Marker: "original"}
				r := Run{Target: "sub2api", RoundSaves: []RoundSave{save}}
				row := remote.Record{RemoteID: "1", InScope: true, State: remote.Disabled}
				if source == "account" {
					row.ProjectMarker = save.Marker
				} else {
					row.Binding = save.Marker
				}
				rows := []remote.Record{row}
				switch tc.name {
				case "hidden":
					rows[0].Binding, rows[0].ProjectMarker = "", ""
				case "other group":
					rows[0].InScope = false
				case "copied", "moved":
					row.RemoteID, row.InScope = "2", false
					if tc.name == "moved" {
						rows[0].Binding, rows[0].ProjectMarker = "", ""
					}
					rows = append(rows, row)
				case "unrecognized":
					rows[0].Binding, rows[0].ProjectMarker, rows[0].UnrecognizedNote = "", "", true
				case "other source":
					rows[0].Binding, rows[0].ProjectMarker = rows[0].ProjectMarker, rows[0].Binding
				}
				o := Summary{CountLow: true, IdentitiesRedacted: true, Records: rows}
				got := r.capacity(p, o)
				if got.countGap != tc.gap || got.totalFree != p.TotalLimit-len(rows) {
					t.Fatal("wrong visibility", got)
				}
			})
		}
	}
}

// Exercise a resumed round under the same limits as the service. All rows
// except the matched IDs are unrelated visible records, including other groups.
func BenchmarkRoundCheckpointVisibility(b *testing.B) {
	for _, n := range []int{1, 64} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			p := DefaultPolicy()
			p.TargetCount, p.TotalLimit, p.RoundLimit = 100, 10000, 100
			run := Run{Target: "sub2api"}
			o := Summary{CountLow: true, IdentitiesRedacted: true, Records: make([]remote.Record, 8192)}
			for i := range o.Records {
				o.Records[i].RemoteID = strconv.Itoa(i + 1)
			}
			for i := range n {
				id := strconv.Itoa(i + 1)
				row := &o.Records[i]
				row.ProjectMarker = "account-" + id
				run.RoundSaves = append(run.RoundSaves, RoundSave{Source: "account", OperationID: "op-" + id, RemoteID: id, Marker: row.ProjectMarker})
			}
			b.ReportAllocs()
			for b.Loop() {
				got := run.capacity(p, o)
				if got.countGap != 100 || got.totalFree != 1808 {
					b.Fatalf("capacity=%v", got)
				}
			}
		})
	}
}
