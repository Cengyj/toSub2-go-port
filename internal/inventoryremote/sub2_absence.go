package inventoryremote

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/sub2api"
)

var ErrSub2LocalChanged = errors.New("本地账号、凭证或交付记录已变化，已保留远端账号")
var ErrSub2LocalUnavailable = errors.New("本地资料无法复核，已停止清理")

// Sub2AbsenceGuard is short-lived evidence for one new maintenance
// operation. A revision alone cannot authorize deletion. Both observations
// must have positive proof. Keep the first veto to explain a retained row.
type Sub2AbsenceGuard struct {
	Revisions map[string]string                                                                  `json:"-"`
	Initial   map[string]Sub2AbsenceState                                                        `json:"-"`
	Verify    func(context.Context, []inventory.Sub2CleanupIdentity) map[string]Sub2AbsenceState `json:"-"`
	Hold      func(context.Context, inventory.Sub2CleanupIdentity) (func(), error)               `json:"-"`
}

func WithSub2LocalAbsence(ctx context.Context, local *Sub2AbsenceGuard) context.Context {
	prior, _ := ctx.Value(sub2RepairFailuresKey{}).(*sub2RepairGuard)
	if prior == nil || local == nil || local.Verify == nil || local.Hold == nil {
		return ctx
	}
	guard := *prior
	guard.absence = local
	return context.WithValue(ctx, sub2RepairFailuresKey{}, &guard)
}

func Sub2CleanupCandidate(a sub2api.RepairAccount) (inventory.Sub2CleanupIdentity, bool) {
	c := inventory.Sub2CleanupIdentity{RemoteID: strconv.Itoa(a.ID), Email: a.Email, ClientID: a.ClientID, UserID: a.UserID, Workspace: a.Workspace}
	if bindingPattern.MatchString(a.Note) {
		c.Binding = a.Note
	} else if inventory.ValidProjectMarker(a.Note) {
		c.ProjectMarker = a.Note
	} else {
		// A regular note carries no ownership. Malformed local markers and
		// unexpected DTO types cannot establish that a binding is absent.
		note := strings.ToLower(strings.TrimSpace(a.Note))
		if a.InvalidNote || strings.HasPrefix(note, bindingPrefix) || strings.HasPrefix(note, "tosub2-upload-") {
			return c, false
		}
	}
	return c, true
}

// Sub2Markers includes out-of-scope owners. Do not filter by group, error
// status or eligibility until after collecting marker locations.
func Sub2Markers(rows []Record) *inventory.Sub2MarkerOwners {
	var owners inventory.Sub2MarkerOwners
	for i := range rows {
		owners.Add(rows[i].Binding, rows[i].RemoteID)
		owners.Add(rows[i].ProjectMarker, rows[i].RemoteID)
	}
	return &owners
}

// A rejected login and a verified absence are mutually exclusive. The
// original skipped IDs remain vetoes for every non-401 diagnostic.
func (g *sub2RepairGuard) bind401(row *Record, raw map[string]any) {
	revision, child := g.revisions[row.RemoteID]
	if !child && g.absence != nil && g.absence.Initial[row.RemoteID] == Sub2LocalAbsent {
		revision = g.absence.Revisions[row.RemoteID]
	}
	if revision == "" {
		return
	}
	a, err := sub2api.InspectRepairAccount(raw)
	if err != nil || !a.NeedsRelogin || a.Revision != revision {
		return
	}
	if !child {
		if _, ok := slices.BinarySearch(g.skipped, int64(a.ID)); !ok {
			return
		}
		c, ok := Sub2CleanupCandidate(a)
		if !ok {
			return
		}
		row.sub2Absent = &c
	}
	row.sub2RepairEvidence = g
}

// Sub2AbsenceState separates a changed remote version from a veto by the
// local directory. The zero value never proves absence.
type Sub2AbsenceState uint8

const (
	Sub2LocalUnconfirmed Sub2AbsenceState = iota
	Sub2RemoteChanged
	Sub2LocalAbsent
	Sub2AccountRetained
	Sub2AccountOutputMatch
	Sub2AccountOccupied
	Sub2AccountIndexUnavailable
	Sub2AccountOutputUnavailable
	Sub2AccountUnavailable
	Sub2CredentialPresent
	Sub2CredentialPending
	Sub2CredentialConflict
	Sub2CredentialUnavailable
	Sub2DeliveryConflict
	Sub2DeliveryUnavailable
	Sub2IdentityConflict
	Sub2IdentityInvalid
)

// RetentionCode returns only a public, stable explanation. Unknown states
// and missing results never imply an account exists or authorize a send.
func (s Sub2AbsenceState) RetentionCode() string {
	switch s {
	case Sub2RemoteChanged:
		return "cleanup_account_changed"
	case Sub2AccountRetained:
		return "cleanup_account_retained"
	case Sub2AccountOutputMatch:
		return "cleanup_account_output_match"
	case Sub2AccountOccupied:
		return "cleanup_account_occupied"
	case Sub2AccountIndexUnavailable:
		return "cleanup_account_index_unavailable"
	case Sub2AccountOutputUnavailable:
		return "cleanup_account_output_unavailable"
	case Sub2AccountUnavailable:
		return "cleanup_account_unavailable"
	case Sub2CredentialPresent:
		return "cleanup_credential_present"
	case Sub2CredentialPending:
		return "cleanup_credential_pending"
	case Sub2CredentialConflict:
		return "cleanup_credential_conflict"
	case Sub2CredentialUnavailable:
		return "cleanup_credential_unavailable"
	case Sub2DeliveryConflict:
		return "cleanup_delivery_conflict"
	case Sub2DeliveryUnavailable:
		return "cleanup_delivery_unavailable"
	case Sub2IdentityConflict:
		return "cleanup_identity_conflict"
	case Sub2IdentityInvalid:
		return "cleanup_identity_invalid"
	default:
		return "cleanup_local_unconfirmed"
	}
}

// CheckSub2Absence rechecks the complete local candidate set after the fresh
// listing and before any slot is assigned. Other 401s use their own rules.
func CheckSub2Absence(ctx context.Context, rows []Record) map[string]Sub2AbsenceState {
	g, _ := ctx.Value(sub2RepairFailuresKey{}).(*sub2RepairGuard)
	if g == nil || g.absence == nil {
		return nil
	}
	local := make(map[string]Sub2AbsenceState, len(g.absence.Revisions))
	var candidates []inventory.Sub2CleanupIdentity
	for _, row := range rows {
		if revision, found := g.absence.Revisions[row.RemoteID]; found && row.InScope {
			state := g.absence.Initial[row.RemoteID]
			if state == Sub2LocalAbsent {
				state = Sub2LocalUnconfirmed
				if revision != "" && row.sub2Absent != nil && row.sub2RepairEvidence == g {
					candidates = append(candidates, *row.sub2Absent)
				} else if revision != "" {
					state = Sub2RemoteChanged
				}
			}
			local[row.RemoteID] = state
		}
	}
	if len(candidates) > 0 {
		markers := Sub2Markers(rows)
		for i := range candidates {
			candidates[i].Observed = markers
		}
		states := g.absence.Verify(ctx, candidates)
		for _, c := range candidates {
			local[c.RemoteID] = states[c.RemoteID]
		}
	}
	return local
}
