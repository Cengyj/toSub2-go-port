package replenish

import (
	"context"
	"hash/crc32"
)

// Sparse groups can use up to six 8-bit masks per position.
// At higher densities use fewer, folding positions only beyond 512 rows.
// A collision only adds reads. No ID, body or per-query answer is retained.
// Absent hints mean that the entire verified group had no owned IDs.
const ownerGroupBytes = 512

type runOwnerHints [runGroups][]byte

type ownerMask [6]byte

func ownerBits(id string) ownerMask {
	hash := crc32.ChecksumIEEE([]byte(id))
	var bits ownerMask
	for i := range bits {
		bits[i] = 1 << (hash & 7)
		hash >>= 3
	}
	return bits
}

func ownerWidth(count int) int {
	return min(len(ownerMask{}), max(1, ownerGroupBytes/count))
}

// Use the same width and folded position on writes and reads. Every owned
// ID sets one bit in each lane, so a single absent bit proves a miss.
func ownerSlot(data []byte, width, pos int) []byte {
	i := (pos % (len(data) / width)) * width
	return data[i : i+width]
}

func (m ownerMask) matches(slot []byte) bool {
	for i, bits := range slot {
		if bits&m[i] == 0 {
			return false
		}
	}
	return true
}

func (w *runWalk) recordOwners(group, pos int, r *Run) bool {
	matched := false
	for id := range r.uploadOperationIDs {
		if id == "" {
			continue
		}
		if w.owners == nil {
			w.owners = new(runOwnerHints)
		}
		count := w.stamps[group].count
		width := ownerWidth(count)
		if w.owners[group] == nil {
			w.owners[group] = make([]byte, min(ownerGroupBytes, count*width))
		}
		mask := ownerBits(id)
		slot := ownerSlot(w.owners[group], width, pos)
		for i := range slot {
			slot[i] |= mask[i]
		}
		matched = matched || id == w.query
	}
	return matched
}

// Only called on groups whose full version digest and membership still
// match. The original Claims/Results remain authoritative for every hit.
func (s *Service) reuseRunOwners(ctx context.Context, w *runWalk, old *runIndex, group int) error {
	if old.owners == nil || len(old.owners[group]) == 0 {
		return nil
	}
	if w.owners == nil {
		w.owners = new(runOwnerHints)
	}
	bits := old.owners[group]
	w.owners[group] = bits
	if w.query == "" {
		return nil
	}
	mask := ownerBits(w.query)
	width := ownerWidth(w.stamps[group].count)
	for j, name := range w.groups[group].entries {
		if !mask.matches(ownerSlot(bits, width, j)) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		var r Run
		_, info, err := s.readJournal(name.target(), name.id(), &r)
		if err != nil {
			return ErrStorage
		}
		if r.Code == "started" {
			// Started groups are never reused. A writer raced this walk.
			return errRunRetry
		}
		if r.ownsUploadOperation(w.query) {
			key := runSortKey{name: name, at: r.At}
			w.retainSmallRun(&key, &r, info.Size())
			w.matches = append(w.matches, key)
		}
	}
	return nil
}
