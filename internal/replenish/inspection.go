package replenish

import (
	"context"
	"errors"
	"maps"
	"os"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// Inspection evidence is separate from eligibility, item revisions and the
// per-grant journal. One target run holds the OS lease across the update.
type inspectionEntry struct {
	inventory.AutoInspection
	Instance    string    `json:"instance"`
	OperationID string    `json:"operationId"`
	Binding     string    `json:"binding,omitempty"`
	RemoteID    string    `json:"remoteId"`
	Generation  int64     `json:"generation"`
	ProblemOpen bool      `json:"problemOpen,omitempty"`
	EvidenceAt  time.Time `json:"evidenceAt,omitzero"`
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

type cachedInspections struct {
	info os.FileInfo
	data inspectionIndex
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
	if value, ok := s.inspections.Load(target); ok {
		cached := value.(cachedInspections)
		if os.SameFile(info, cached.info) && info.Mode() == cached.info.Mode() && info.Size() == cached.info.Size() && info.ModTime().Equal(cached.info.ModTime()) {
			return cached.data, nil
		}
	}
	var index inspectionIndex
	opened, err := readWithInfo(path, &index)
	if err != nil || index.Schema != 1 || index.Target != target || index.Items == nil {
		return inspectionIndex{}, ErrStorage
	}
	s.inspections.Store(target, cachedInspections{opened, index})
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
		} else if entry, found := index.Items[i.ID]; found && entry.matches(*i) {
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

func (idx remoteRecordIndex) matchBinding(i inventory.Item) *remote.Record {
	row := idx.byBinding[i.Binding]
	if row == nil || !bound(i, *row) || idx.byID[row.RemoteID] != row {
		return nil
	}
	return row
}

func (idx remoteRecordIndex) matchInspection(i inventory.Item) *remote.Record {
	var row *remote.Record
	if i.Binding != "" {
		row = idx.matchBinding(i)
	} else if i.State == "existing" {
		// A pre-existing identity has no upload marker. Its known remote ID
		// and full identity can support a read-only inspection.
		row = idx.byID[i.RemoteID]
		if row == nil || !identity(i, *row) {
			return nil
		}
	}
	if row == nil || !row.InScope {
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

func (s *Service) recordAutoInspections(ctx context.Context, target string, c Connection, items []inventory.Item, o Summary) error {
	now := time.Now()
	if !o.Complete || !freshHealth(o.At, now) || len(items) == 0 {
		return nil
	}
	records := indexRemoteRecords(o.Records)
	var index inspectionIndex
	var updated map[string]inspectionEntry
	for _, i := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		if i.Target != target || i.Instance != c.BaseURL || i.OperationID == "" || i.State == "deleted" {
			continue
		}
		r := records.matchInspection(i)
		if r == nil && o.IdentitiesRedacted && i.Binding != "" && i.RemoteID != "" {
			// The receipt ID and unique operation note can identify the record
			// we inspected, but cannot identify the OAuth grant currently in it.
			row := records.byBinding[i.Binding]
			if row != nil && row.RemoteID == i.RemoteID && records.byID[i.RemoteID] == row && row.InScope {
				value := *row
				value.State, value.Reason = remote.Unknown, "scoped_grant_redacted"
				r = &value
			}
		}
		if r == nil {
			continue
		}
		if index.Items == nil {
			var err error
			index, err = s.inspectionIndex(target)
			if err != nil {
				return err
			}
		}
		entry := index.Items[i.ID]
		if !entry.matches(i) || entry.RemoteID != r.RemoteID {
			entry = inspectionEntry{Instance: i.Instance, OperationID: i.OperationID, Binding: i.Binding, RemoteID: r.RemoteID, Generation: i.Generation}
		}
		if !o.At.After(entry.ObservedAt) {
			continue
		}
		entry.observe(r, o.At, now)
		if updated == nil {
			updated = maps.Clone(index.Items)
		}
		updated[i.ID] = entry
	}
	if updated == nil {
		return nil
	}
	index.Items = updated
	return commit(ctx, s.path(target, "auto-inspections"), index)
}
