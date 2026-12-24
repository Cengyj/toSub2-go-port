package replenish

import (
	"context"
	"errors"
	"iter"
	"slices"
	"sort"
	"strings"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

var ErrProjectUploads = errors.New("当前项目的上传归属无法核实")
var ErrProjectIdentity = errors.New("带有本地上传标记的远端身份无法唯一核实")

// Each upload owns its binding independently of the item's current operation.
// Existing accounts discovered by identity and an unbound quarantine are not
// evidence that this project wrote a remote record.
func uploadBindings(i inventory.Item, target, instance string) iter.Seq[inventory.Item] {
	return func(yield func(inventory.Item) bool) {
		for e := range i.TargetUses(target, instance, false) {
			if e.Binding == "" || e.State == "existing" || e.State == "quarantined" {
				continue
			}
			owner := i
			owner.Target, owner.Instance, owner.OperationID = e.Target, e.Instance, e.OperationID
			owner.Binding, owner.RemoteID, owner.UploadedAt = e.Binding, e.RemoteID, e.UploadedAt
			owner.Generation, owner.State = e.Generation, e.State
			if !yield(owner) {
				return
			}
		}
	}
}

// A repeated projection is safe only when it still describes the same
// operation, local account and remote resource. A zero value marks a conflict.
type projectBinding struct {
	item      *inventory.Item
	remoteID  string
	operation string
}

func (b projectBinding) matches(owner inventory.Item) bool {
	return b.item != nil && b.item.ID == owner.ID && b.operation == owner.OperationID &&
		b.remoteID == owner.RemoteID && b.item.UserID == owner.UserID && b.item.Workspace == owner.Workspace &&
		strings.EqualFold(b.item.Email, owner.Email)
}

// sourceEvidence belongs to one listing. Scope and advance clocks interpret
// the same receipts differently. Neither may reuse them on the next listing.
type sourceEvidence struct {
	items                 []inventory.Item
	markers               map[string]string
	project               projectReceipts
	scoped                bool // an empty but verified project ledger is still a snapshot
	partialAccountMarkers bool // old Sub2API caches omitted out-of-scope project notes
}

type projectReceipts struct {
	accounts []AccountDelivery
	manual   []inventory.ProjectUpload
}

// Scoping always needs the manual ledger. Otherwise we need it only to
// exclude a collision between an account clock and an independent upload.
func (s *Service) projectReceipts(ctx context.Context, target, instance, scope string, rowCount int) (projectReceipts, error) {
	accounts, err := s.listAccountDeliveries(ctx, target, instance)
	if err != nil {
		return projectReceipts{}, err
	}
	if scope != SourceProject && (len(accounts) == 0 || rowCount == 0) {
		return projectReceipts{accounts: accounts}, nil
	}
	manual, err := s.repo.ProjectUploads(ctx, target, instance)
	return projectReceipts{accounts, manual}, err
}

// listAccountDeliveries retains os.ReadDir's filename order after filtering
// by instance. Include the suffix in the comparison for IDs with a common
// prefix. Even an empty remote listing needs its outstanding reservations.
func (p projectReceipts) accountOutcome(operation string) (string, bool) {
	n := sort.Search(len(p.accounts), func(i int) bool {
		id := p.accounts[i].OperationID
		if len(id) == len(operation) {
			return id >= operation // generated IDs have equal width
		}
		return id+".json" >= operation+".json"
	})
	if n == len(p.accounts) || p.accounts[n].OperationID != operation {
		return "", false
	}
	return accountDeliveryOutcome(p.accounts[n]), true
}

func (s *Service) scopeObservation(ctx context.Context, target string, p Policy, c Connection, obs remote.Observation, items []inventory.Item) (remote.Observation, error) {
	if p.SourceScope != SourceProject {
		return obs, nil
	}
	// Reconciliation can borrow an adapter's listing from another preflight.
	obs.Records = slices.Clone(obs.Records)
	return s.scopeProjectRows(ctx, target, c, obs, &sourceEvidence{items: items})
}

// scopeProjectRows edits only InScope, retaining all rows for duplicate
// checks. Its caller must own the top-level record slice.
func (s *Service) scopeProjectRows(ctx context.Context, target string, c Connection, obs remote.Observation, evidence *sourceEvidence) (remote.Observation, error) {
	receipts, err := s.projectReceipts(ctx, target, c.BaseURL, SourceProject, len(obs.Records))
	if err != nil {
		return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectUploads
	}
	// An older restricted listing can hide the note on a known ID. A marker
	// visible anywhere else in the listing cannot justify that fallback.
	restricted := target == "sub2api" && obs.IdentitiesRedacted
	var visible *inventory.Sub2MarkerOwners
	if restricted {
		visible = remote.Sub2Markers(obs.Records)
	}
	// One operation may appear in several projections of the same item. A
	// conflicting local marker cannot be resolved by iteration order. Keep
	// the conflict local to rows that actually depend on that evidence.
	inventoryByBinding := make(map[string]projectBinding)
	ambiguousIDs := make(map[string]bool)
	conflict := func(marker, first, second string) {
		if !visible.Visible(marker) {
			if first != "" {
				ambiguousIDs[first] = true
			}
			if second != "" {
				ambiguousIDs[second] = true
			}
		}
	}
	items := evidence.items
	for n := range items {
		if len(items[n].History) == 0 {
			continue
		}
		for owner := range uploadBindings(items[n], target, c.BaseURL) {
			prior, found := inventoryByBinding[owner.Binding]
			if found && !prior.matches(owner) {
				inventoryByBinding[owner.Binding] = projectBinding{}
				conflict(owner.Binding, prior.remoteID, owner.RemoteID)
				continue
			}
			inventoryByBinding[owner.Binding] = projectBinding{&items[n], owner.RemoteID, owner.OperationID}
		}
	}
	// Key presence identifies a known file for CPA. A true value means at
	// least one independent receipt supports a hidden Sub2API note.
	byRemoteID := make(map[string]bool)
	remember := func(id, marker string) {
		if id != "" {
			byRemoteID[id] = byRemoteID[id] || !visible.Visible(marker)
		}
	}
	for marker, owner := range inventoryByBinding {
		remember(owner.remoteID, marker)
	}
	manualByMarker := make(map[string]inventory.ProjectUpload, len(receipts.manual))
	for _, ref := range receipts.manual {
		if prior, found := manualByMarker[ref.Marker]; found && prior != ref {
			manualByMarker[ref.Marker] = inventory.ProjectUpload{}
			conflict(ref.Marker, prior.RemoteID, ref.RemoteID)
		} else {
			manualByMarker[ref.Marker] = ref
		}
	}
	accountByMarker := make(map[string]AccountDelivery, len(receipts.accounts))
	for _, ref := range receipts.accounts {
		if outcome := accountDeliveryOutcome(ref); outcome != "saved" && outcome != "unknown" {
			continue
		}
		if prior, found := accountByMarker[ref.Marker]; found && prior.OperationID != ref.OperationID {
			accountByMarker[ref.Marker] = AccountDelivery{}
			first, _ := accountDeliveryClock(prior)
			second, _ := accountDeliveryClock(ref)
			conflict(ref.Marker, first, second)
		} else if prior, found := manualByMarker[ref.Marker]; found {
			// A per-child marker cannot also name an independent legacy upload.
			manualByMarker[ref.Marker] = inventory.ProjectUpload{}
			accountByMarker[ref.Marker] = AccountDelivery{}
			id, _ := accountDeliveryClock(ref)
			conflict(ref.Marker, prior.RemoteID, id)
		} else {
			accountByMarker[ref.Marker] = ref
		}
	}
	for marker, ref := range manualByMarker {
		remember(ref.RemoteID, marker)
	}
	for marker, ref := range accountByMarker {
		// Only a positive receipt can identify a row whose note is hidden.
		id, _ := accountDeliveryClock(ref)
		remember(id, marker)
	}
	seenMarker := make(map[string]bool)
	for n := range obs.Records {
		row := &obs.Records[n]
		legacy, knownID := byRemoteID[row.RemoteID]
		if row.InScope && row.Reason == "file_identity_unconfirmed" && (knownID || ambiguousIDs[row.RemoteID]) {
			return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
		}
		owner, exists := inventoryByBinding[row.Binding]
		manual, found := manualByMarker[row.ProjectMarker]
		account, accountFound := accountByMarker[row.ProjectMarker]
		var marker string
		switch {
		case exists:
			if row.InScope && owner.item == nil {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			row.InScope = row.InScope && (owner.remoteID == "" || owner.remoteID == row.RemoteID)
			if row.InScope && !obs.IdentitiesRedacted && !identity(*owner.item, *row) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			marker = row.Binding
		case accountFound:
			if row.InScope && account.Marker == "" {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			id := account.RemoteID
			if account.ConfirmedRemoteID != "" {
				id = account.ConfirmedRemoteID
			}
			row.InScope = row.InScope && (id == "" || id == row.RemoteID)
			if row.InScope && !obs.IdentitiesRedacted && !accountDeliveryIdentity(account, row) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			marker = row.ProjectMarker
		case found:
			if row.InScope && manual.Marker == "" {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			row.InScope = row.InScope && (manual.RemoteID == "" || manual.RemoteID == row.RemoteID)
			if row.InScope && !obs.IdentitiesRedacted && (!strings.EqualFold(manual.Email, row.Email) || manual.UserID != row.UserID || manual.AccountID != row.AccountID) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			marker = row.ProjectMarker
		case restricted && row.Binding == "" && row.ProjectMarker == "" && !row.UnrecognizedNote:
			if legacy {
				marker = row.RemoteID
			} else if row.InScope && ambiguousIDs[row.RemoteID] {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
		}
		row.InScope = row.InScope && marker != ""
		if marker != "" {
			// Keep copies on other IDs and outside the selected groups in
			// the ambiguity check, even when they do not themselves qualify.
			if priorInScope, duplicate := seenMarker[marker]; duplicate && (priorInScope || row.InScope) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			seenMarker[marker] = row.InScope
		}
	}
	evidence.project, evidence.scoped = receipts, true
	return obs, nil
}
