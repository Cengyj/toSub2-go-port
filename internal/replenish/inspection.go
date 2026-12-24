package replenish

import (
	"context"
	"crypto/sha256"
	"errors"
	"iter"
	"maps"
	"os"
	"time"
	"unicode/utf8"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

// Inspection evidence is separate from eligibility, item revisions and the
// per-grant journal. One target run holds the OS lease across the update.
type inspectionEntry struct {
	inventory.AutoInspection
	Instance    string `json:"instance"`
	OperationID string `json:"operationId"`
	Binding     string `json:"binding,omitempty"`
	RemoteID    string `json:"remoteId"`
	Generation  int64  `json:"generation"`
	ProblemOpen bool   `json:"problemOpen,omitempty"`
	// FirstSeenAt records a complete listing independently of scheduled
	// health inspection. An old scheduled observation also proves presence.
	FirstSeenAt time.Time `json:"firstSeenAt,omitzero"`
	EvidenceAt  time.Time `json:"evidenceAt,omitzero"`
	// Preserve visibility fields written by earlier releases when updating
	// this index. Current Sub2API admission uses the current listing.
	OutsideScopeAt time.Time `json:"outsideScopeAt,omitzero"`
	ScopeRevision  string    `json:"scopeRevision,omitempty"`
	SourceScope    string    `json:"sourceScope,omitempty"`
}

func (e inspectionEntry) matches(i inventory.Item) bool {
	return e.Instance == i.Instance && e.OperationID == i.OperationID && e.Generation == i.Generation &&
		e.Binding == i.Binding && e.RemoteID != "" && (e.RemoteID == i.RemoteID || i.Binding != "" && i.RemoteID == "")
}

type inspectionIndex struct {
	Schema int                        `json:"schema"`
	Target string                     `json:"target"`
	Items  map[string]inspectionEntry `json:"items"`
}

// The index spans multiple observations and can contain more than 100,000
// uploads. Bound the typed map as well as the expanded JSON. Only newly
// supported oversized files use this limit. Never drop earlier bindings.
const maxPackedInspections = 1 << 19

func decodeInspections(data []byte, dst *inspectionIndex) error {
	plain, err := unpackMetadata(data, packedInspectionSchema)
	if err != nil || dst == nil {
		return ErrStorage
	}
	if len(plain) <= maxMetadataSize {
		return authmaterial.DecodeMetadata(plain, dst)
	}
	var index inspectionIndex
	var count int
	prepare := func(n int) {
		count = n
		if n > 0 {
			index.Items = make(map[string]inspectionEntry, n)
		}
	}
	if authmaterial.DecodeMetadataCollection(plain, &index, []string{"items"}, maxPackedInspections, prepare) != nil ||
		len(index.Items) != count {
		return ErrStorage
	}
	*dst = index
	return nil
}

// Early indexes kept only the latest inspection for an item. New entries
// are keyed by both item and upload so observing a retry cannot erase proof
// that an earlier account reached the listing.
func (idx inspectionIndex) lookup(i inventory.Item) inspectionEntry {
	for _, key := range []string{i.ID + "/" + i.OperationID, i.ID} {
		if entry := idx.Items[key]; entry.matches(i) {
			return entry
		}
	}
	return inspectionEntry{}
}

// These bindings no longer have a live material operation to transition.
// Count and observation can still use their independent delivery evidence.
func detachedUploads(i inventory.Item, target, instance string) iter.Seq[inventory.Item] {
	return func(yield func(inventory.Item) bool) {
		var filename string
		var seenFile bool
		for owner := range uploadBindings(i, target, instance) {
			if target == "cpa" && filename == "" {
				filename = authmaterial.EmailFilename(i.Email)
			}
			if filename != "" && owner.RemoteID == filename {
				// Unanswered reuploads can have several possible bindings, but
				// only the newest such operation can reserve this physical file.
				if seenFile {
					continue
				}
				seenFile = true
			}
			if owner.OperationID == i.OperationID && i.RemovalRequestedAt.IsZero() && i.State != "save_pending" && i.State != "quarantined" {
				continue
			}
			if !yield(owner) {
				return
			}
		}
	}
}

type cachedInspections struct {
	version privatefile.Version
	data    inspectionIndex
	// Unversioned writer hints never authorize a stat-only cache hit.
	digest [sha256.Size]byte
}

// Each published map is immutable. File identity lets another local process
// replace the snapshot without leaving a polling page on an older generation.
func (s *Service) inspectionIndex(target string) (inspectionIndex, error) {
	path := s.path(target, "auto-inspections")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return inspectionIndex{Schema: 1, Target: target, Items: map[string]inspectionEntry{}}, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return inspectionIndex{}, ErrStorage
	}
	version := privatefile.VersionOf(info)
	var cached cachedInspections
	if value, ok := s.inspections.Load(target); ok {
		cached = value.(cachedInspections)
		if cached.version.Matches(version) {
			return cached.data, nil
		}
	}
	data, opened, err := readMetadataFile(path, os.Open)
	if err != nil {
		return inspectionIndex{}, ErrStorage
	}
	// A content match is useful only when the checked file is itself
	// versionable. Coarse or unsupported filesystems always decode on read.
	verified := version.Matches(privatefile.VersionOf(opened))
	var index inspectionIndex
	if verified && cached.version.Inode == 0 && cached.data.Items != nil && sha256.Sum256(data) == cached.digest {
		index = cached.data
	} else if decodeInspections(data, &index) != nil {
		return inspectionIndex{}, ErrStorage
	}
	if index.Schema != 1 || index.Target != target || index.Items == nil {
		return inspectionIndex{}, ErrStorage
	}
	if verified {
		s.inspections.Store(target, cachedInspections{version: version, data: index})
	} else if cached.data.Items != nil {
		s.inspections.Delete(target)
	}
	return index, nil
}

// AnnotateAutoInspections joins the requested public items to previously
// committed inspection evidence. It needs neither the vault nor a connection.
func (s *Service) AnnotateAutoInspections(ctx context.Context, items []inventory.Item) error {
	indexes := map[string]inspectionIndex{}
	for n := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		i := &items[n]
		i.AutoInspection = nil
		if !validTarget(i.Target) || i.OperationID == "" || i.Binding == "" && i.State != "existing" {
			continue
		}
		index, loaded := indexes[i.Target]
		if !loaded {
			// A zero index identifies an unreadable target file. A missing
			// file returns an empty populated index for older installations.
			index, _ = s.inspectionIndex(i.Target)
			indexes[i.Target] = index
		}
		if index.Items == nil {
			i.AutoInspection = &inventory.AutoInspection{State: "unavailable", Reason: "inspection_read_failed"}
		} else if entry := index.lookup(*i); !entry.ObservedAt.IsZero() {
			i.AutoInspection = &entry.AutoInspection
		}
	}
	return nil
}

// The adapters validate pagination and remote IDs. Also reject ambiguous
// marker copies, including a copy outside the policy's selected group.
type remoteRecordIndex struct {
	byBinding map[string]*remote.Record
	byID      map[string]*remote.Record
}

func indexRemoteRecords(records []remote.Record) remoteRecordIndex {
	idx := remoteRecordIndex{make(map[string]*remote.Record, len(records)), make(map[string]*remote.Record, len(records))}
	put := func(index map[string]*remote.Record, key string, r *remote.Record) {
		if key == "" {
			return
		}
		if _, exists := index[key]; exists {
			index[key] = nil
		} else {
			index[key] = r
		}
	}
	for n := range records {
		r := &records[n]
		put(idx.byBinding, r.Binding, r)
		put(idx.byID, r.RemoteID, r)
	}
	return idx
}

// CPA exposes the grant identity. A redacted Sub2API listing confirms only
// the original operation marker and remote ID. Both require a unique row.
func (idx remoteRecordIndex) matchUpload(i inventory.Item, redacted bool) *remote.Record {
	row := idx.byBinding[i.Binding]
	if row == nil || idx.byID[row.RemoteID] != row || i.RemoteID != "" && row.RemoteID != i.RemoteID {
		return nil
	}
	if !redacted && !identity(i, *row) {
		return nil
	}
	return row
}

func (e *inspectionEntry) observe(r *remote.Record, inspectedAt, now time.Time) {
	e.ObservedAt, e.State, e.Reason = inspectedAt, r.State, r.Reason
	if !freshHealth(r.ObservedAt, now) {
		e.State, e.Reason = remote.Stale, "health_observation_stale"
		return
	}
	var problem bool
	switch r.State {
	case remote.Invalid, remote.Rejected, remote.Disabled, remote.Limited:
		problem = true
	case remote.Normal:
	case remote.Failed, remote.Unknown, remote.Stale, remote.Conflict:
		return // Inconclusive evidence cannot begin or end a problem.
	default:
		e.State, e.Reason = remote.Unknown, ""
		return
	}
	// A cached health sample can arrive after a newer rejection or recovery.
	// Only strictly newer evidence may reverse the last confirmed condition.
	if r.ObservedAt.Before(e.EvidenceAt) || r.ObservedAt.Equal(e.EvidenceAt) && problem != e.ProblemOpen {
		e.State, e.Reason = remote.Stale, "health_observation_stale"
		return
	}
	if problem && !e.ProblemOpen {
		e.LastProblemAt = inspectedAt
	}
	e.ProblemOpen, e.EvidenceAt = problem, r.ObservedAt
}

func (s *Service) recordInspections(ctx context.Context, target string, c Connection, items []inventory.Item, o Summary, scheduled bool) error {
	now := time.Now()
	if !o.Complete || !freshHealth(o.At, now) || len(items) == 0 {
		return nil
	}
	// Neither a first listing nor a health result can be recorded when
	// there are no remote rows to match, even for detached bindings.
	if len(o.Records) == 0 {
		return ctx.Err()
	}
	records := indexRemoteRecords(o.Records)
	var index inspectionIndex
	var updated map[string]inspectionEntry
	// New bindings can carry strings that have not been through JSON.
	existingOnly := true
	record := func(i inventory.Item, scheduled bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i.Target != target || i.Instance != c.BaseURL || i.OperationID == "" || i.State == "deleted" {
			return nil
		}
		presence := records.matchUpload(i, o.IdentitiesRedacted)
		var health *remote.Record
		if scheduled {
			switch {
			case presence != nil && presence.InScope && o.IdentitiesRedacted:
				value := *presence
				value.State, value.Reason = remote.Unknown, "scoped_grant_redacted"
				health = &value
			case presence != nil && presence.InScope:
				health = presence
			case i.Binding == "" && i.State == "existing" && !o.IdentitiesRedacted:
				// A discovered account's ID and grant identity can support
				// a health inspection without claiming an upload.
				if row := records.byID[i.RemoteID]; row != nil && row.InScope && identity(i, *row) {
					health = row
				}
			}
		}
		if health == nil && presence == nil {
			return nil
		}
		if index.Items == nil {
			var err error
			index, err = s.inspectionIndex(target)
			if err != nil {
				return err
			}
		}
		row := presence
		if row == nil {
			row = health
		}
		entry := index.lookup(i)
		if entry.RemoteID != row.RemoteID {
			existingOnly = false
			entry = inspectionEntry{Instance: i.Instance, OperationID: i.OperationID, Binding: i.Binding, RemoteID: row.RemoteID, Generation: i.Generation}
		}
		firstSeen := presence != nil && entry.FirstSeenAt.IsZero()
		inspected := health != nil && o.At.After(entry.ObservedAt)
		if !firstSeen && !inspected {
			return nil
		}
		if firstSeen {
			entry.FirstSeenAt = o.At
		}
		if inspected {
			entry.observe(health, o.At, now)
		}
		if updated == nil {
			updated = maps.Clone(index.Items)
		}
		updated[i.ID+"/"+i.OperationID] = entry
		return nil
	}
	for _, i := range items {
		if i.RemovalRequestedAt.IsZero() && i.State != "save_pending" && i.State != "quarantined" {
			if err := record(i, scheduled); err != nil {
				return err
			}
		}
		if len(i.History) == 0 {
			continue
		}
		for old := range detachedUploads(i, target, c.BaseURL) {
			if !requiresListingEvidence(old) {
				continue
			}
			if err := record(old, false); err != nil {
				return err
			}
		}
	}
	if updated == nil {
		return nil
	}
	sameSize := len(index.Items) == len(updated)
	index.Items = updated
	path := s.path(target, "auto-inspections")
	encoded, err := encodeAndCommit(ctx, path, index)
	if err == nil && existingOnly && sameSize {
		s.rememberInspectionUpdate(target, index, encoded)
	}
	return err
}

// Replace only a versioned snapshot of the same size. Keep neither a
// second generation nor a copy of the wire bytes. The next read must
// still verify the private file and its full contents.
func (s *Service) rememberInspectionUpdate(target string, index inspectionIndex, encoded []byte) {
	old, ok := s.inspections.Load(target)
	if !ok {
		return
	}
	prior := old.(cachedInspections)
	if prior.version.Inode == 0 || len(prior.data.Items) != len(index.Items) {
		return
	}
	// Even an untouched legacy time such as +00:00 can normalize to Z.
	// Only state and reason may have changed among the decoded strings.
	for _, e := range index.Items {
		if e.ObservedAt != e.ObservedAt.UTC() || e.LastProblemAt != e.LastProblemAt.UTC() ||
			e.FirstSeenAt != e.FirstSeenAt.UTC() || e.EvidenceAt != e.EvidenceAt.UTC() ||
			e.OutsideScopeAt != e.OutsideScopeAt.UTC() || !utf8.ValidString(e.State) || !utf8.ValidString(e.Reason) {
			return
		}
	}
	s.inspections.Store(target, cachedInspections{data: index, digest: sha256.Sum256(encoded)})
}
