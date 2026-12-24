package inventory

import (
	"context"
	"errors"
	"io"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"tosub2-go-port/internal/protocol"
)

// Sub2CleanupIdentity is strictly local evidence from a live account listing.
// Never include this projection in an API response or persist it in a receipt.
type Sub2CleanupIdentity struct {
	RemoteID      string            `json:"-"`
	Email         string            `json:"-"`
	ClientID      string            `json:"-"`
	UserID        string            `json:"-"`
	Workspace     string            `json:"-"`
	Binding       string            `json:"-"`
	ProjectMarker string            `json:"-"`
	Observed      *Sub2MarkerOwners `json:"-"`
	MarkerProof   *Sub2MarkerProof  `json:"-"`
}

// Sub2MarkerOwners indexes the entire live listing, including other groups.
// A marker visible twice or moved to a different ID contradicts a receipt,
// even if the selected record no longer shows a marker.
type Sub2MarkerOwners struct {
	byMarker map[string]string
}

func (o *Sub2MarkerOwners) Add(marker, id string) {
	if marker == "" {
		return
	}
	if o.byMarker == nil {
		o.byMarker = make(map[string]string)
	}
	if _, exists := o.byMarker[marker]; exists {
		id = ""
	}
	o.byMarker[marker] = id
}

func (o *Sub2MarkerOwners) Visible(marker string) bool {
	if o == nil {
		return false
	}
	_, ok := o.byMarker[marker]
	return ok
}

func (o *Sub2MarkerOwners) Compatible(marker, id string) bool {
	return !o.Visible(marker) || id != "" && o.byMarker[marker] == id
}

// Use the same normalization as import. IdentityID covers a member's
// workspace even after a mailbox change. The mailbox lease covers the
// independent inventory rows that may belong to the same email.
func cleanupMailbox(email string) string {
	return "alias/" + hashParts("cleanup-email", strings.ToLower(strings.TrimSpace(email)))
}

// Normalized validates a complete identity for local ownership checks.
func (c Sub2CleanupIdentity) Normalized() (Sub2CleanupIdentity, bool) {
	c, blocker := c.checkIdentity()
	return c, blocker == Sub2CredentialUnconfirmed
}

// A structurally valid identity can still advertise a marker that moved
// to another record. Neither check alone proves local absence.
func (c Sub2CleanupIdentity) checkIdentity() (Sub2CleanupIdentity, Sub2CredentialState) {
	c.Email = strings.ToLower(strings.TrimSpace(c.Email))
	addr, err := mail.ParseAddress(c.Email)
	id, idErr := strconv.ParseInt(c.RemoteID, 10, 64)
	suffix, stock := strings.CutPrefix(c.Binding, "tosub2-stock-")
	valid := err == nil && addr.Address == c.Email && len(c.Email) <= 320 &&
		idErr == nil && id > 0 && id < 1<<53 && strconv.FormatInt(id, 10) == c.RemoteID &&
		c.ClientID != "" && validReference(c.ClientID) && c.UserID != "" && validReference(c.UserID) &&
		c.Workspace != "" && validReference(c.Workspace) && (c.Binding == "" || stock && validID(suffix)) &&
		(c.ProjectMarker == "" || c.Binding == "" && ValidProjectMarker(c.ProjectMarker))
	if !valid {
		return c, Sub2CredentialInvalid
	}
	if !c.Observed.Compatible(c.Binding, c.RemoteID) || !c.Observed.Compatible(c.ProjectMarker, c.RemoteID) {
		return c, Sub2CredentialConflict
	}
	return c, Sub2CredentialUnconfirmed
}

func (c Sub2CleanupIdentity) itemID() string {
	// The local inventory accepts only this client. A different remote
	// client must not hide a local record with the same member/workspace.
	return IdentityID(protocol.DefaultCodexClientID, c.UserID, c.Workspace, "")
}

func (c Sub2CleanupIdentity) emailAlias() string {
	return hashParts("email", protocol.DefaultCodexClientID, c.Workspace, c.Email)
}

// Sub2CredentialState is a local verdict with no identity or material fields.
// Only Sub2CredentialAbsent is positive evidence of absence.
type Sub2CredentialState uint8

const (
	Sub2CredentialUnconfirmed Sub2CredentialState = iota
	Sub2CredentialAbsent
	// Blockers are ordered by precedence so that the result does not
	// depend on directory order or which association was observed first.
	Sub2CredentialPresent
	Sub2CredentialPending
	Sub2CredentialConflict
	Sub2CredentialInvalid
)

// AbsentSub2Credentials projects only the IDs proven absent from this
// inventory. The result is a planning snapshot, never a lease for a send.
func (r *Repository) AbsentSub2Credentials(ctx context.Context, instance string, candidates []Sub2CleanupIdentity) (map[string]bool, error) {
	states, err := r.Sub2CredentialAbsence(ctx, instance, candidates)
	if err != nil {
		return nil, err
	}
	absent := make(map[string]bool)
	for id, state := range states {
		if state == Sub2CredentialAbsent {
			absent[id] = true
		}
	}
	return absent, nil
}

// Sub2CredentialAbsence returns one verdict per supplied remote ID. A failed
// scan cannot attribute every owner, so it never returns partial verdicts.
func (r *Repository) Sub2CredentialAbsence(ctx context.Context, instance string, candidates []Sub2CleanupIdentity) (map[string]Sub2CredentialState, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validTarget("sub2api", instance) {
		return nil, ErrInvalid
	}
	states := make(map[string]Sub2CredentialState, len(candidates))
	if len(candidates) == 0 {
		return states, nil
	}
	rows, err := r.scanRecords(ctx)
	if err != nil {
		return nil, err
	}
	// Index the (usually much smaller) candidate set, not the inventory.
	byID := make(map[string]Sub2CleanupIdentity, len(candidates))
	byMarker := make(map[string]string)
	seenMarker := make(map[string]*sub2StockEvidence)
	block := func(id string, reason Sub2CredentialState) {
		if prev, ok := states[id]; ok && reason > prev {
			states[id] = reason
		}
	}
	type member struct{ user, workspace string }
	type mailbox struct{ email, workspace string }
	ids := make(map[member]string)
	aliases := make(map[mailbox]string)
	emails, owners := make(map[string]Sub2CredentialState), make(map[string]Sub2CredentialState)
	for _, raw := range candidates {
		c, reason := raw.checkIdentity()
		if _, duplicate := states[c.RemoteID]; duplicate {
			reason = Sub2CredentialInvalid
		}
		states[c.RemoteID] = reason
		if reason != Sub2CredentialUnconfirmed {
			continue
		}
		byID[c.RemoteID] = c
		id := c.itemID()
		ids[member{c.UserID, c.Workspace}], aliases[mailbox{c.Email, c.Workspace}] = id, ""
		emails[c.Email], owners[id] = Sub2CredentialUnconfirmed, Sub2CredentialUnconfirmed
		if marker := c.Marker(); marker != "" {
			if prev, exists := byMarker[marker]; exists {
				block(prev, Sub2CredentialConflict)
				block(c.RemoteID, Sub2CredentialConflict)
			} else {
				byMarker[marker] = c.RemoteID
			}
		}
	}
	// A mailbox can span workspaces. Neither the material directory ID
	// nor its email alias reveals the mailbox when the item is missing.
	// Validate the full set of owners without opening any private material.
	var areas []string
	for _, area := range []string{"materials", "refreshes"} {
		dir := filepath.Join(r.root, area)
		present, err := checkPathComponent(dir, true)
		if err != nil {
			return nil, err
		}
		if present {
			areas = append(areas, dir)
		}
	}
	if len(areas) > 0 {
		// Reuse the request's slice. Keep memory bounded even with a large
		// inventory or a damaged directory containing many unexpected IDs.
		slices.SortFunc(rows, func(a, b *record) int { return strings.Compare(a.Item.ID, b.Item.ID) })
		for _, area := range areas {
			if err := checkSub2MaterialOwners(ctx, area, rows); err != nil {
				return nil, err
			}
		}
	}
	confirmRemoval := false
	for _, rec := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		i := &rec.Item
		email := strings.ToLower(strings.TrimSpace(i.Email))
		_, sameEmail := emails[email]
		_, sameOwner := owners[i.ID]
		// A renamed or damaged identity projection must not conceal an
		// existing owner under a different file name (or vice versa).
		if sameEmail || sameOwner || ids[member{i.UserID, i.Workspace}] != "" {
			if i.ClientID != protocol.DefaultCodexClientID || i.Workspace == "" ||
				i.ID != IdentityID(i.ClientID, i.UserID, i.Workspace, email) {
				return nil, ErrUnavailable
			}
		}
		removed := !i.RemovedAt.IsZero()
		if removed && (sameOwner || sameEmail) {
			confirmRemoval = true
			k := mailbox{email, i.Workspace}
			if prev, relevant := aliases[k]; relevant {
				if prev != "" && prev != i.ID {
					return nil, ErrUnavailable
				}
				aliases[k] = i.ID
			}
		}
		// A missing material file or unfinished purge is not a tombstone.
		// A tombstone retains every earlier operation, even when a later
		// local replacement cleared the current binding.
		var reason Sub2CredentialState
		switch {
		case !removed && i.RemovalRequestedAt.IsZero():
			reason = Sub2CredentialPresent
		case !removed || !i.confirmedLocalRemoval() || i.unsettledSub2History(instance):
			reason = Sub2CredentialPending
		}
		if sameOwner || sameEmail || byID[i.RemoteID].RemoteID != "" || byMarker[i.Binding] != "" {
			projection := i.sub2ProjectionBlocker(instance)
			reason = max(reason, projection)
			block(i.RemoteID, projection)
			block(byMarker[i.Binding], projection)
		}
		for use := range i.TargetUses("sub2api", instance, false) {
			pending := use.State == "dispatching" || use.State == "upload_unknown" || use.State == "quarantined"
			if pending {
				reason = max(reason, Sub2CredentialPending)
			}
			if id := byMarker[use.Binding]; id != "" {
				// An active local reference must have one confirmed issuer.
				// Historical references and independent receipts are checked
				// below before considering a different source.
				switch {
				case seenMarker[id] != nil || use.RemoteID != "" && id != use.RemoteID:
					block(id, Sub2CredentialConflict)
				case pending:
					// An unanswered write can still lack its assigned ID.
					block(id, Sub2CredentialPending)
				case id != use.RemoteID || !i.confirmedSub2Use(use):
					block(id, Sub2CredentialConflict)
				default:
					block(id, reason)
				}
				seenMarker[id] = &sub2StockEvidence{item: i, use: use}
			}
			if c := byID[use.RemoteID]; c.RemoteID != "" {
				if c.Email != email || c.ClientID != i.ClientID || c.UserID != i.UserID || c.Workspace != i.Workspace ||
					c.ProjectMarker != "" || c.Binding != "" && c.Binding != use.Binding || !c.Observed.Compatible(use.Binding, use.RemoteID) {
					block(use.RemoteID, Sub2CredentialConflict)
				} else if !removed {
					block(use.RemoteID, reason)
				}
			}
		}
		if reason == Sub2CredentialUnconfirmed && (sameOwner || sameEmail) && !sub2MaterialAbsent(areas, i.ID) {
			reason = Sub2CredentialPending
		}
		if sameEmail {
			emails[email] = max(emails[email], reason)
		}
		if sameOwner {
			owners[i.ID] = max(owners[i.ID], reason)
		}
	}
	// A previous rename can be readable before the directory is durable.
	if confirmRemoval && r.syncDirectory(filepath.Dir(r.itemPath("x"))) != nil {
		return nil, ErrUncertain
	}
	// A new repository ordinarily has neither index. Probe each directory
	// once before attempting any per-candidate lookups.
	hasAliases, err := checkPathComponent(filepath.Dir(r.aliasPath("x")), true)
	if err != nil {
		return nil, err
	}
	legacyDir := filepath.Dir(r.legacyUploadPath("x"))
	hasLegacy, err := checkPathComponent(legacyDir, true)
	if err != nil {
		return nil, err
	}
	confirmLegacy := false
	stock := make(map[string]*sub2StockEvidence)
	for _, c := range byID {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := ids[member{c.UserID, c.Workspace}]
		block(c.RemoteID, max(emails[c.Email], owners[id]))
		if states[c.RemoteID] != Sub2CredentialUnconfirmed {
			continue
		}
		if hasAliases {
			// An intact import always reserves its row before publishing
			// aliases. A dangling alias is evidence of a missing row.
			var a alias
			_, err := r.readRecord(ctx, r.aliasPath(c.emailAlias()), &a)
			if !errors.Is(err, ErrNotFound) && (err != nil || a.Schema != 1 || a.ID == "" || a.ID != aliases[mailbox{c.Email, c.Workspace}]) {
				return nil, ErrUnavailable
			}
		}
		if hasLegacy {
			key := hashParts("legacy-identity", id)
			intent, err := r.readLegacyIntent(ctx, r.legacyUploadPath(key), key)
			if err != nil {
				return nil, err
			}
			if intent.Schema != 0 && !intent.Confirmed {
				block(c.RemoteID, Sub2CredentialPending)
				continue
			}
			confirmLegacy = confirmLegacy || intent.Confirmed
		}
		if marker := c.Marker(); marker != "" {
			issuer := seenMarker[c.RemoteID]
			if issuer == nil {
				issuer = &sub2StockEvidence{}
			}
			stock[marker] = issuer
		} else {
			states[c.RemoteID] = Sub2CredentialAbsent
		}
	}
	if confirmLegacy && r.syncDirectory(legacyDir) != nil {
		return nil, ErrUncertain
	}
	if len(stock) != 0 {
		if err := r.verifySub2Stock(ctx, instance, rows, stock, byMarker); err != nil {
			return nil, err
		}
		for marker, issuer := range stock {
			id := byMarker[marker]
			if issuer.check(byID[id]) {
				states[id] = Sub2CredentialAbsent
			} else {
				states[id] = Sub2CredentialConflict
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return states, nil
}

func checkSub2MaterialOwners(ctx context.Context, area string, rows []*record) error {
	f, err := os.Open(area)
	if err != nil {
		return ErrUnavailable
	}
	defer f.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, err := f.ReadDir(128)
		for _, entry := range entries {
			if !entry.IsDir() {
				return ErrUnavailable
			}
			if _, ok := slices.BinarySearchFunc(rows, entry.Name(), func(row *record, id string) int {
				return strings.Compare(row.Item.ID, id)
			}); !ok {
				return ErrUnavailable
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return ErrUnavailable
		}
	}
}

func sub2MaterialAbsent(areas []string, id string) bool {
	for _, area := range areas {
		dir := filepath.Join(area, id)
		present, err := checkPathComponent(dir, true)
		if err != nil {
			return false
		}
		if !present {
			continue
		}
		f, err := os.Open(dir)
		if err != nil {
			return false
		}
		_, err = f.Readdirnames(1)
		if f.Close() != nil || !errors.Is(err, io.EOF) {
			return false
		}
	}
	return true
}

func (i *Item) confirmedLocalRemoval() bool {
	n := len(i.History)
	return !i.RemovalRequestedAt.IsZero() && !i.RemovedAt.IsZero() && n >= 2 && i.Code == "LOCAL_REMOVED" &&
		i.History[n-1].Code == i.Code && i.History[n-1].State == i.State && i.History[n-2].Code == "LOCAL_REMOVAL_PENDING" &&
		sameIntentIdentity(i.History[n-2], i.History[n-1]) && sameIntentIdentity(i.History[n-1], i.event(i.RemovedAt, i.State, i.Code))
}

// A health label can follow an acceptance, but can never replace it. Use the
// same claim and unique dispatch validation as receipt recovery. Only the
// original reply may assign the remote ID.
func (i *Item) confirmedSub2Use(use Event) bool {
	if use.State != "accepted" && use.State != "verified" && use.State != "quota_pending" {
		return false
	}
	for n, intent := range i.History {
		if intent.OperationID != use.OperationID || intent.State != "dispatching" {
			continue
		}
		if _, ok := i.receiptOrigin(intent); !ok {
			return false
		}
		for _, reply := range i.History[n+1:] {
			// A legacy quarantine can precede restoreRejectedUpload's
			// projection of the original successful receipt.
			if reply.State == "upload_unknown" || reply.State == "quarantined" && (reply.Code == "management_denied" || reply.Code == "management_locked") {
				if !sameIntentIdentity(intent, reply) {
					return false
				}
				continue
			}
			if reply.State != "accepted" || !validReceiptUpdate(intent, Update{State: reply.State, Code: reply.Code, RemoteID: reply.RemoteID}) {
				return false
			}
			intent.RemoteID = reply.RemoteID
			return sameIntentIdentity(intent, reply) && sameIntentIdentity(reply, use)
		}
	}
	return false
}

// Local removal events are intentionally ignored by TargetUses. A damaged
// journal can therefore look empty even though its current projection still
// names an unanswered write. Check that projection independently.
func (i *Item) sub2ProjectionBlocker(instance string) Sub2CredentialState {
	if i.Target != "" && i.Target != "sub2api" || i.Instance != "" && i.Instance != instance {
		return Sub2CredentialUnconfirmed
	}
	switch i.State {
	case "dispatching", "upload_unknown", "deleting", "delete_unknown":
		return Sub2CredentialPending
	case "accepted", "quota_pending", "verified":
		// A legacy transfer has no scoped binding or operation ID. Its
		// separate identity intent is checked under the alias lease.
		if i.Target == "" && i.Instance == "" && i.OperationID == "" && i.Binding == "" && i.RemoteID == "" {
			return Sub2CredentialUnconfirmed
		}
		if !i.confirmedSub2Use(i.event(i.RemovedAt, i.State, i.Code)) {
			return Sub2CredentialConflict
		}
	case "quarantined":
		if i.Binding != "" {
			current := i.event(i.RemovedAt, i.State, i.Code)
			for n, event := range i.History {
				if n > 0 && event.State == "quarantined" && UploadRejected(event.Code) && sameIntentIdentity(event, current) &&
					i.History[n-1].State == "dispatching" && sameIntentIdentity(i.History[n-1], event) {
					return Sub2CredentialUnconfirmed
				}
			}
			return Sub2CredentialConflict
		}
	}
	return Sub2CredentialUnconfirmed
}

// TargetUses describes upload ownership. A pending deletion still shows
// its original acceptance there. A quarantined dispatch can lack a remote
// ID, and a legacy upload may have no target at all.
func (i *Item) unsettledSub2History(instance string) bool {
	var intent, prior *Event
	for n := range i.History {
		e := &i.History[n]
		if e.Code == "LEGACY_UPLOAD_INTENT" {
			return true
		}
		if !e.matchesTarget("sub2api", instance) {
			continue
		}
		if e.State == "quarantined" && (strings.EqualFold(e.Code, "identity_conflict") ||
			n > 0 && i.History[n-1].State == "dispatching" && !UploadRejected(e.Code)) {
			return true
		}
		if e.State == "delete_unknown" && intent == nil {
			return true
		}
		if intent != nil {
			switch {
			case e.State == "delete_unknown" && sameIntentIdentity(*intent, *e):
				continue
			case e.State == "deleted" && sameIntentIdentity(*intent, *e), restoredCleanup(*intent, *prior, *e):
				if !validReceiptUpdate(*intent, Update{State: e.State, Code: e.Code}) {
					return true
				}
				intent = nil
			default:
				return true
			}
		}
		if e.State == "deleting" {
			if n == 0 || e.Code != "delete_intent" || e.CleanupOperationID == "" || !sameUploadIdentity(*e, i.History[n-1]) {
				return true
			}
			intent, prior = e, &i.History[n-1]
		}
	}
	return intent != nil
}

// HoldAbsentSub2Credential rechecks under the same mailbox, alias and item
// leases as import and legacy transfer. Keep release through the final use.
func (r *Repository) HoldAbsentSub2Credential(ctx context.Context, instance string, candidate Sub2CleanupIdentity) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, valid := candidate.Normalized()
	if !valid || !validTarget("sub2api", instance) || c.MarkerProof != nil && c.Observed == nil {
		return nil, ErrInvalid
	}
	leave, err := r.lock(cleanupMailbox(c.Email))
	if err != nil {
		return nil, err
	}
	id := c.itemID()
	unlock, err := r.aliasLocks([]string{hashParts("legacy-identity", id), c.emailAlias()})
	if err != nil {
		_ = leave()
		return nil, err
	}
	releaseItem, err := r.lock("item/" + id)
	if err != nil {
		unlock()
		_ = leave()
		return nil, err
	}
	release := func() {
		_ = releaseItem()
		unlock()
		_ = leave()
	}
	states, err := r.Sub2CredentialAbsence(ctx, instance, []Sub2CleanupIdentity{c})
	if err != nil || states[c.RemoteID] != Sub2CredentialAbsent {
		release()
		if err != nil {
			return nil, err
		}
		return nil, ErrGrantOwned
	}
	return release, nil
}
