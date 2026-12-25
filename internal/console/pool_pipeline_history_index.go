package console

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/replenish"
)

var errPoolHistoryChanged = errors.New("pool history changed during read")

// Only ordering, owner IDs, action hints and exact archive digests survive
// between reads. Full cycle policies and child results are hydrated for a page.
// Reuse requires the existing private-file inode/ctime/permission version;
// filesystems without that evidence always re-read the original journal.
type poolHistoryCache struct {
	mu         sync.Mutex
	cycles     map[string]poolHistoryCycleHead
	cycleLoads uint64
	// Inventory history pages need no lock on the coordinator's cycle index.
	archive atomic.Pointer[poolHistoryArchiveSnapshot]
}

const maxPoolHistoryCachedCycles = 16384
const maxPoolHistoryCachedRefs = 65536

type poolHistoryCycleHead struct {
	ID, Target, MaintenanceID            string
	At                                   time.Time
	ChildIDs                             []string
	Version                              poolHistoryFileVersion
	receiptVersion                       [sha256.Size]byte
	settled, closedWaiting, needsReceipt bool
	activity                             replenish.RunActivity
}

// Keep both sides of a verified binding within the original head budget.
// privatefile.Version timestamps are UTC. Preserve seconds and nanoseconds
// separately, including times outside the UnixNano range.
type poolHistoryFileVersion [52]byte

func historyFileVersion(v privatefile.Version) (key poolHistoryFileVersion) {
	if v.Inode == 0 {
		return
	}
	buf := binary.LittleEndian.AppendUint64(key[:0], v.Device)
	buf = binary.LittleEndian.AppendUint64(buf, v.Inode)
	buf = binary.LittleEndian.AppendUint64(buf, uint64(v.Size))
	for _, date := range [...]time.Time{v.Modified, v.Changed} {
		buf = binary.LittleEndian.AppendUint64(buf, uint64(date.Unix()))
		buf = binary.LittleEndian.AppendUint32(buf, uint32(date.Nanosecond()))
	}
	binary.LittleEndian.PutUint32(key[len(buf):], v.Mode)
	return
}

type poolHistoryCycleRow struct {
	poolHistoryCycleHead
	live *poolPipelineCycle
}

type poolHistorySnapshot struct {
	rows           []poolHistoryCycleRow
	archives       []poolHistoryCycleHead
	names          []string
	hasCurrent     bool
	journalPresent bool
	journalVersion privatefile.Version
	journalDigest  [sha256.Size]byte
}

func poolHistoryHead(cycle poolPipelineCycle, version privatefile.Version) poolHistoryCycleHead {
	ids := make([]string, len(cycle.Children))
	var activity replenish.RunActivity
	for n, child := range cycle.Children {
		ids[n] = child.Ref.ChildID
		if child.Admission == "admitted" && child.State.Admitted {
			activity |= replenish.LoginActivity(child.State.Status, child.State.AuthorizationSaved)
		}
	}
	return poolHistoryCycleHead{ID: cycle.ID, Target: cycle.Configuration.Target, MaintenanceID: cycle.Maintenance.OperationID,
		At: cycle.StartedAt, ChildIDs: ids, Version: historyFileVersion(version), activity: activity, settled: cycle.Phase == "settled",
		closedWaiting: cycle.closedWaiting(),
		needsReceipt:  cycle.Maintenance.OperationID != "" && cycle.Maintenance.Code != "not_started"}
}

// Ending a wait and completing every planned phase are distinct outcomes.
// A previous clear of one must never hide the other under a reused ID.
func (head *poolHistoryCycleHead) archiveKind() string {
	if head.settled {
		return "cycle"
	}
	if head.closedWaiting {
		return "resolved-cycle"
	}
	return ""
}

func (head *poolHistoryCycleHead) archived(archive poolHistoryArchive) bool {
	kind := head.archiveKind()
	return kind != "" && archive.includes(kind, head.Target, head.ID, head.At)
}

func samePoolHistoryHead(a, b poolHistoryCycleHead) bool {
	return a.ID == b.ID && a.Target == b.Target && a.MaintenanceID == b.MaintenanceID && a.At.Equal(b.At) && slices.Equal(a.ChildIDs, b.ChildIDs)
}

func (p *poolPipeline) historyNames() ([]string, error) {
	directory := filepath.Join(p.root, "cycles")
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() {
		return nil, errPoolPipelineStorage
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil, errPoolPipelineStorage
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if ok && replenish.ValidID(id) {
			names = append(names, id)
		}
	}
	return names, nil
}

func (p *poolPipeline) loadHistoryCycle(ctx context.Context, id string) (poolPipelineCycle, privatefile.Version, error) {
	var cycle poolPipelineCycle
	path := filepath.Join(p.root, "cycles", id+".json")
	data, before, err := p.readPrivate(ctx, path)
	if errors.Is(err, os.ErrNotExist) {
		return cycle, privatefile.Version{}, errPoolHistoryChanged
	}
	if err != nil || decodePoolJournal(data, &cycle) != nil || cycle.ID != id || !cycle.valid() || cycle.FinishedAt.IsZero() {
		return cycle, privatefile.Version{}, errPoolPipelineStorage
	}
	after, err := os.Lstat(path)
	if err != nil || !samePoolJournalFile(before, after) {
		return cycle, privatefile.Version{}, errPoolHistoryChanged
	}
	p.history.cycleLoads++ // guarded by history.mu, including page hydration
	return cycle, privatefile.VersionOf(before), nil
}

// A single active cycle owns at most one maintenance operation. Keep its
// binding across ticks, including a positive conflict found in an archive.
// Unlike the page cache this costs a fixed number of identifiers and does
// not depend on inode availability. A cache miss never permits adoption.
type poolMaintenanceOwner struct {
	Target, Operation, Cycle string
}

func (c *poolPipelineCycle) owner() poolMaintenanceOwner {
	return poolMaintenanceOwner{Target: c.Configuration.Target, Operation: c.Maintenance.OperationID, Cycle: c.ID}
}

func (owner poolMaintenanceOwner) sameOperation(other poolMaintenanceOwner) bool {
	return owner.Target == other.Target && owner.Operation == other.Operation
}

// An empty Cycle requests a new adoption. On restart a cycle may already
// have its own archive if the final state.json publication was interrupted.
func (p *poolPipeline) checkScheduleOwnership(ctx context.Context, last *poolPipelineCycle, owner poolMaintenanceOwner) error {
	if last != nil && owner.sameOperation(last.owner()) {
		return errPoolPipelineStorage
	}
	p.mu.Lock()
	known := p.knownOwner
	p.mu.Unlock()
	if owner.sameOperation(known) {
		if owner.Cycle == known.Cycle && owner.Cycle != "" {
			return nil
		}
		return errPoolPipelineStorage
	}
	snapshot, err := p.historyCycles(ctx, owner.Target)
	if err != nil {
		return err
	}
	if snapshot.hasCurrent != (owner.Cycle != "") {
		return errPoolPipelineBusy
	}
	// The original owner cannot be displaced when its separate inventory
	// proof becomes temporarily unavailable, even after Last has moved on.
	for _, head := range snapshot.archives {
		if head.Target == owner.Target && head.MaintenanceID == owner.Operation && head.ID != owner.Cycle {
			p.mu.Lock()
			p.knownOwner = poolMaintenanceOwner{Target: head.Target, Operation: head.MaintenanceID, Cycle: head.ID}
			p.mu.Unlock()
			return errPoolPipelineStorage
		}
	}
	if err := p.verifyHistorySnapshot(ctx, snapshot); err != nil {
		return err
	}
	if owner.Cycle != "" {
		p.mu.Lock()
		p.knownOwner = owner
		p.mu.Unlock()
	}
	return nil
}

func (p *poolPipeline) historyCycles(ctx context.Context, target string) (poolHistorySnapshot, error) {
	var snapshot poolHistorySnapshot
	document, err := p.readDocumentSnapshot(ctx, &snapshot)
	if err != nil {
		return snapshot, err
	}
	snapshot.hasCurrent = document.Current != nil
	snapshot.names, err = p.historyNames()
	if err != nil {
		return snapshot, err
	}
	p.history.mu.Lock()
	defer p.history.mu.Unlock()
	next := make(map[string]poolHistoryCycleHead, min(len(snapshot.names), maxPoolHistoryCachedCycles))
	cachedRefs := 0
	rows := make(map[string]poolHistoryCycleRow, len(snapshot.names)+2)
	for _, id := range snapshot.names {
		if err := ctx.Err(); err != nil {
			return snapshot, err
		}
		info, err := os.Lstat(filepath.Join(p.root, "cycles", id+".json"))
		if err != nil {
			return snapshot, errPoolHistoryChanged
		}
		if !info.Mode().IsRegular() {
			return snapshot, errPoolPipelineStorage
		}
		version := privatefile.VersionOf(info)
		head, cached := p.history.cycles[id]
		if !cached || head.Version != historyFileVersion(version) {
			cycle, checked, err := p.loadHistoryCycle(ctx, id)
			if err != nil {
				return snapshot, err
			}
			head = poolHistoryHead(cycle, checked)
		}
		if head.Version != (poolHistoryFileVersion{}) && len(next) < maxPoolHistoryCachedCycles && cachedRefs+len(head.ChildIDs) <= maxPoolHistoryCachedRefs {
			next[id] = head
			cachedRefs += len(head.ChildIDs)
		}
		snapshot.archives = append(snapshot.archives, head)
		rows[id] = poolHistoryCycleRow{poolHistoryCycleHead: head}
	}
	// The original archive can be published before the final state write.
	// A still-current parent is never declared settled by that earlier file.
	for _, cycle := range []*poolPipelineCycle{document.Last, document.Current} {
		if cycle != nil {
			head := poolHistoryHead(*cycle, privatefile.Version{})
			if archive, ok := rows[cycle.ID]; ok && !samePoolHistoryHead(archive.poolHistoryCycleHead, head) {
				// A partial commit can change phase and results, never the
				// target, start time, or operation IDs owned by this cycle.
				return snapshot, errPoolPipelineStorage
			}
			rows[cycle.ID] = poolHistoryCycleRow{poolHistoryCycleHead: head, live: cycle}
		}
	}
	for _, row := range rows {
		if target == "" || row.Target == target {
			snapshot.rows = append(snapshot.rows, row)
		}
	}
	p.history.cycles = next
	return snapshot, nil
}

func (p *poolPipeline) hydrateHistoryCycle(ctx context.Context, row poolHistoryCycleRow) (poolPipelineCycle, error) {
	if row.live != nil {
		return *row.live, nil
	}
	p.history.mu.Lock()
	defer p.history.mu.Unlock()
	cycle, version, err := p.loadHistoryCycle(ctx, row.ID)
	if err != nil {
		return cycle, err
	}
	current := poolHistoryHead(cycle, version)
	if !samePoolHistoryHead(row.poolHistoryCycleHead, current) || row.archiveKind() != current.archiveKind() ||
		row.needsReceipt != current.needsReceipt || row.Version != (poolHistoryFileVersion{}) && row.Version != current.Version {
		return cycle, errPoolHistoryChanged
	}
	return cycle, nil
}

// Manifest keys bind identity and start time only. A parent and its receipt
// must still agree on ownership and terminal result, for reads and clears.
// Independent inventory evidence is checked on every read, even for cached pairs.
func (s *Server) confirmedHistoryMaintenance(ctx context.Context, row poolHistoryCycleRow, head replenish.RunHistoryHead, runs *replenish.RunHistorySnapshot) (bool, error) {
	version := runs.GroupVersion(head)
	if version != ([sha256.Size]byte{}) && version == row.receiptVersion {
		return s.replenish.ArchiveSettled(ctx, head), nil
	}
	p := s.poolPipeline
	cycle, err := p.hydrateHistoryCycle(ctx, row)
	if err != nil {
		return false, err
	}
	run, confirmed, err := s.replenish.InspectArchiveReceipt(ctx, head.Target, head.OperationID)
	if err != nil {
		return false, err
	}
	if run.Target != head.Target || run.OperationID != head.OperationID || !run.At.Equal(head.At) {
		return false, errPoolHistoryChanged
	}
	if !confirmed || !ownsMaintenanceRun(cycle.Configuration, cycle.Maintenance, &run) || !matchesHistoryResult(cycle.Maintenance, run) {
		return false, nil
	}
	if version != ([sha256.Size]byte{}) && row.Version != (poolHistoryFileVersion{}) {
		p.history.mu.Lock()
		if cached, ok := p.history.cycles[row.ID]; ok && cached.Version == row.Version {
			cached.receiptVersion = version
			p.history.cycles[row.ID] = cached
		}
		p.history.mu.Unlock()
	}
	return true, nil
}

// A parent can claim a maintenance operation while a history page is
// reading the run index. Check state.json as well as archives before
// exposing that operation as an independent row. Filesystems lacking a
// reusable version compare the original bytes without decoding them again.
func (snapshot *poolHistorySnapshot) captureJournal(info os.FileInfo, data []byte) {
	snapshot.journalPresent = true
	snapshot.journalVersion = privatefile.VersionOf(info)
	if snapshot.journalVersion.Inode == 0 {
		snapshot.journalDigest = sha256.Sum256(data)
	}
}

func (p *poolPipeline) verifyHistorySnapshot(ctx context.Context, snapshot poolHistorySnapshot) error {
	names, err := p.historyNames()
	if err != nil {
		return err
	}
	if !slices.Equal(names, snapshot.names) {
		return errPoolHistoryChanged
	}
	for _, head := range snapshot.archives {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(filepath.Join(p.root, "cycles", head.ID+".json"))
		if err != nil || !info.Mode().IsRegular() {
			return errPoolHistoryChanged
		}
		if head.Version != (poolHistoryFileVersion{}) && head.Version != historyFileVersion(privatefile.VersionOf(info)) {
			return errPoolHistoryChanged
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path := filepath.Join(p.root, "state.json")
	if snapshot.journalPresent && snapshot.journalVersion.Inode == 0 {
		data, _, err := p.readPrivate(ctx, path)
		if err != nil || sha256.Sum256(data) != snapshot.journalDigest {
			return errPoolHistoryChanged
		}
		return nil
	}
	info, err := os.Lstat(path)
	if !snapshot.journalPresent && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !snapshot.journalVersion.Matches(privatefile.VersionOf(info)) {
		return errPoolHistoryChanged
	}
	return nil
}
