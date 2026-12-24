package replenish

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"strings"
	"time"

	"tosub2-go-port/internal/privatefile"
)

// Hashing assigns a stable group, so an insertion does not invalidate all
// subsequent entries. Only the full SHA-256 of a group's ordered file names
// and versions permits reuse. Group collisions merely cause more validation.
const runGroups = 128

func runGroupNumber(name []byte) uint32 {
	return crc32.ChecksumIEEE(name) % runGroups
}

type runGroupStamp struct {
	digest, order [sha256.Size]byte
	positions     *runPositionMasks
	bytes, count  int
	// One-based position of the latest finished journal. Its completion
	// order is independent of the At ranks used by history pagination.
	last           int
	seconds        uint64
	nanos          uint32
	volatile       bool // started journal or unavailable file version, independent of rank storage
	checkInventory bool // a deletion or rotation needs independent inventory evidence
}

// Groups of settled, read-only runs require no hints. An unchanged
// version shares immutable masks; a changed group rebuilds all evidence.
type runPositionMasks struct {
	open, accounts runPositionMask
	activities     [runActivityKinds]runPositionMask
}

// Match the original traversal positions, before time ordering. Fold
// oversized groups: a set bit can require an extra read, never skip one.
type runPositionMask [16]byte

func (m *runPositionMask) mark(pos int) {
	m[pos/8%len(m)] |= 1 << (pos % 8)
}

func (m *runPositionMask) contains(pos int) bool {
	return m[pos/8%len(m)]&(1<<(pos%8)) != 0
}

func (stamp *runGroupStamp) mayHaveAccounts(pos int) bool {
	return stamp.positions != nil && stamp.positions.accounts.contains(pos)
}

// A runName is an in-memory frame in one request, never external input.
// The prefix holds a target, a validated name length and a Darwin generation.
// ValidID bounds the name (including ".json") to 101 bytes. The length
// therefore fits in one byte. No frame or handle survives this request.
type runName string

const runNamePrefix = 6

func (n runName) target() string { return historyTargets[n[0]] }
func (n runName) file() string   { return string(n[runNamePrefix:]) }
func (n runName) id() string     { return strings.TrimSuffix(n.file(), ".json") }

type runGroup struct {
	names  strings.Builder
	hash   hash.Hash
	loaded []runSortKey // populated only for a changed or volatile group
}

func (g *runGroup) digest(scratch []byte) (sum [sha256.Size]byte) {
	if g.hash != nil {
		copy(sum[:], g.hash.Sum(scratch[:0]))
	}
	return sum
}

func (g *runGroup) entries(yield func(int, runName) bool) {
	names := g.names.String()
	for i := 0; len(names) > 0; i++ {
		n := runNamePrefix + int(names[1])
		if !yield(i, runName(names[:n])) {
			return
		}
		names = names[n:]
	}
}

type runWalk struct {
	service         *Service // only for this read, never part of the shared index
	coldJournal     func(runName, *Run) (privatefile.Version, error)
	groups          [runGroups]runGroup
	stamps          [runGroups]runGroupStamp
	total           int
	scratch         []byte
	row             Run // transient decode target, cleared before each read and after the group
	owners          *runOwnerHints
	query           string
	matches         []runSortKey
	keep            int
	completionsOnly bool
	preferCompact   bool
}

// Avoid a second open for small histories. A run body belongs to this read
// only, never to the shared index. The same budget applies to owner queries.
func (w *runWalk) retainSmallRun(key *runSortKey, r *Run, size int64) {
	if w.keep > 0 && size <= 8<<10 {
		// Only these retained rows need their own struct. readGroup
		// clears the destination before each independent decode.
		saved := *r
		key.first = &saved
		w.keep--
	}
}

func appendRunInstant(buf []byte, t time.Time) []byte {
	buf = binary.LittleEndian.AppendUint64(buf, uint64(t.Unix()))
	return binary.LittleEndian.AppendUint32(buf, uint32(t.Nanosecond()))
}

func (w *runWalk) sign(g *runGroup, name runName, v privatefile.Version) {
	buf := append(w.scratch[:0], name...)
	buf = binary.LittleEndian.AppendUint64(buf, v.Device)
	buf = binary.LittleEndian.AppendUint64(buf, v.Inode)
	buf = binary.LittleEndian.AppendUint64(buf, uint64(v.Size))
	buf = appendRunInstant(buf, v.Modified)
	buf = appendRunInstant(buf, v.Changed)
	buf = binary.LittleEndian.AppendUint32(buf, v.Mode)
	g.hash.Write(buf)
	w.scratch = buf
}

func (w *runWalk) add(old *runIndex, target int, name []byte, v runVersion) {
	bucket := runGroupNumber(name)
	g, stamp := &w.groups[bucket], &w.stamps[bucket]
	if g.hash == nil {
		g.hash = sha256.New()
		if old != nil {
			g.names.Grow(old.groups[bucket].bytes)
		}
	}
	var prefix [runNamePrefix]byte
	prefix[0], prefix[1] = byte(target), byte(len(name))
	binary.LittleEndian.PutUint32(prefix[2:], v.generation)
	start := g.names.Len()
	g.names.Write(prefix[:])
	g.names.Write(name)
	w.sign(g, runName(g.names.String()[start:]), v.Version)
	stamp.bytes = g.names.Len()
	stamp.count++
	stamp.volatile = stamp.volatile || v.Inode == 0
	w.total++
}

// Both a changed group and a later full-order replay must check the
// opened objects against this walk. No callback may publish partial data.
func (w *runWalk) readGroup(ctx context.Context, i int, visit func(int, runName, *Run, int64) error) error {
	g := &w.groups[i]
	if g.hash != nil {
		g.hash.Reset()
	}
	r := &w.row
	for j, name := range g.entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		*r = Run{}
		var version privatefile.Version
		var size int64
		if w.coldJournal != nil {
			v, err := w.coldJournal(name, r)
			if err != nil {
				return err
			}
			version, size = v, v.Size
		} else {
			_, info, err := w.service.readJournal(name.target(), name.id(), r)
			if err != nil {
				return ErrStorage
			}
			version, size = privatefile.VersionOf(info), info.Size()
		}
		w.sign(g, name, version)
		if err := visit(j, name, r, size); err != nil {
			return err
		}
	}
	*r = Run{}
	if g.digest(w.scratch) != w.stamps[i].digest {
		return errRunRetry
	}
	return nil
}

func appendRunOrder(order []byte, name runName, at time.Time) []byte {
	order = append(order, name[:2]...)
	order = append(order, name.file()...)
	return appendRunInstant(order, at)
}

// Reopen an entire changed group, including off-page entries. A missing
// interior time stream does not invalidate verified completion or owner
// metadata. Started journals always require a fresh observation.
func (s *Service) refreshRunGroups(ctx context.Context, w *runWalk, old *runIndex) (changed, reorder bool, err error) {
	w.service = s
	var order []byte
	changed, reorder = old == nil, old == nil
	for i := range w.groups {
		g, stamp := &w.groups[i], &w.stamps[i]
		stamp.digest = g.digest(w.scratch)
		if old != nil {
			prior := &old.groups[i]
			if !stamp.volatile && !prior.volatile && stamp.digest == prior.digest && stamp.bytes == prior.bytes && stamp.count == prior.count {
				*stamp = *prior
				if err := s.reuseRunOwners(ctx, w, old, i); err != nil {
					return false, false, err
				}
				continue
			}
		}
		changed = true
		order = order[:0]
		g.loaded = make([]runSortKey, stamp.count)
		err := w.readGroup(ctx, i, func(j int, name runName, r *Run, size int64) error {
			// Check the original journal, before any display projections.
			evidence := r.archiveEvidence()
			activity := r.HistoryActivity()
			if stamp.positions == nil && (len(r.AccountAttempts) > 0 || evidence != archiveSettled || activity != 0) {
				stamp.positions = new(runPositionMasks)
			}
			for bit := 0; activity != 0; bit, activity = bit+1, activity>>1 {
				if activity&1 != 0 {
					stamp.positions.activities[bit].mark(j)
				}
			}
			if len(r.AccountAttempts) > 0 {
				stamp.positions.accounts.mark(j)
			}
			switch evidence {
			case archiveVerify:
				stamp.checkInventory = true
				fallthrough
			case archiveBlocked:
				stamp.positions.open.mark(j)
			}
			if !r.FinishedAt.IsZero() && (stamp.last == 0 || r.FinishedAt.After(stamp.completion()) ||
				r.FinishedAt.Equal(stamp.completion()) && name.file() < g.loaded[stamp.last-1].name.file()) {
				stamp.last = j + 1
				stamp.seconds = uint64(r.FinishedAt.Unix())
				stamp.nanos = uint32(r.FinishedAt.Nanosecond())
			}
			match := w.recordOwners(i, j, r)
			if r.Code == "started" {
				stamp.volatile = true
				// A child search checks every raw journal, but resolves live
				// state only for matching owners, just like scanRuns.
				if !w.completionsOnly && (w.query == "" || match) {
					resolved, err := s.resolvePageStart(ctx, *r, w.query)
					if err != nil {
						return err
					}
					*r = resolved
				}
			}
			key := &g.loaded[j]
			key.name, key.at = name, r.At
			if w.query == "" || match {
				w.retainSmallRun(key, r, size)
			}
			if match {
				w.matches = append(w.matches, *key)
			}
			order = appendRunOrder(order, name, r.At)
			return nil
		})
		if err != nil {
			return false, false, err
		}
		// Compare just the ordering inputs: a new receipt at the same time
		// changes the group but does not require a full time sort.
		stamp.order = sha256.Sum256(order)
		if old == nil || old.groups[i].order != stamp.order {
			reorder = true
		}
	}
	return changed, reorder, nil
}
