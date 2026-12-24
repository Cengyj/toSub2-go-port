package replenish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"slices"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

// Only the previous validation evidence for each target is retained. Never
// keep a response body, observation, connection or caller-supplied object.
type statusProof struct {
	view, base, journal [sha256.Size]byte
	file                privatefile.Version
	from, until         time.Time
}

// StatusJSON serializes a conditional console read. A nil body means the
// authenticated caller's previously received bytes are still current.
// A fresh base includes policy, public connection, active and recent runs.
// Advance calculations also require independent local evidence, so always
// recompute them. Ordinary StatusContext reads never use this shortcut.
func (s *Service) StatusJSON(ctx context.Context, t string, prior [sha256.Size]byte) ([]byte, [sha256.Size]byte, error) {
	var empty [sha256.Size]byte
	slot := slices.Index(historyTargets[:], t)
	if slot < 0 {
		return nil, empty, ErrPolicy
	}
	var proof statusProof
	state, err := s.statusBase(ctx, t, &proof)
	if err != nil {
		return nil, empty, err
	}
	if proof.file.Inode != 0 {
		// Bind the exact authoritative bytes only for an unmodified,
		// fully decoded journal. The response still uses the public DTO.
		meta := state
		if proof.journal != empty {
			meta.LastRun = nil
		}
		raw, err := json.Marshal(meta)
		if err != nil {
			return nil, empty, ErrStorage
		}
		proof.base = sha256.Sum256(raw)
		s.mu.Lock()
		known := s.statusProofs[slot]
		s.mu.Unlock()
		if prior != empty && prior == known.view && known.base == proof.base &&
			known.journal == proof.journal && known.matches(s.path(t, "observation"), proof.file) {
			return nil, prior, ctx.Err()
		}
	}
	info, now, err := s.loadStatusObservation(ctx, t, &state)
	if err != nil {
		return nil, empty, err
	}
	body, err := json.Marshal(state)
	if err != nil {
		return nil, empty, ErrStorage
	}
	digest := sha256.Sum256(body)
	if v := state.Observation; v != nil && info != nil && proof.file.Matches(privatefile.VersionOf(info)) {
		proof.view, proof.from = digest, now.UTC()
		// Partial evidence is displayed verbatim. Once a complete observation
		// expires, displaySummary also stops aging individual rows. A future
		// observation can become fresh, so never infer stability from it.
		if v.Complete {
			proof.until = statusDeadline(v, now)
		}
		if proof.until.After(now) || !v.Complete && !v.At.After(now) {
			s.mu.Lock()
			s.statusProofs[slot] = proof
			s.mu.Unlock()
		}
	}
	return body, digest, ctx.Err()
}

func (p statusProof) matches(path string, before privatefile.Version) bool {
	// Verify the actual object and permissions, even on unchanged polls.
	if !p.file.Matches(before) {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !p.file.Matches(privatefile.VersionOf(opened)) || privatefile.Verify(f) != nil {
		return false
	}
	// Both ends must use wall time. A monotonic reading would hide a
	// clock rollback that makes a previously valid window future-dated.
	return p.validAt(time.Now().UTC())
}

func (p statusProof) validAt(now time.Time) bool {
	return !now.Before(p.from) && (p.until.IsZero() || now.Before(p.until))
}

// The earliest change possible in displaySummary. Include off-scope rows,
// whose own health and window state are also part of the public response.
// Future evidence and a backward wall-clock step force full evaluation.
func statusDeadline(summary *Summary, now time.Time) time.Time {
	end := summary.At.Add(remote.ObservationTTL)
	if summary.At.After(now) {
		return time.Time{}
	}
	for i := range summary.Records {
		end = rowDeadline(&summary.Records[i], summary.IdentitiesRedacted, now, end)
		if end.IsZero() {
			break
		}
	}
	return end
}

// A conditional read and the final delivery guard must both stop relying
// on the old projection when any contributing evidence can change.
func rowDeadline(row *remote.Record, redacted bool, now, end time.Time) time.Time {
	if row.ObservedAt.After(now) {
		return time.Time{}
	}
	if independentHealth(row, redacted) {
		if deadline := row.ObservedAt.Add(remote.ObservationTTL); deadline.Before(end) {
			end = deadline
		}
	}
	if redacted && (row.State == remote.Rejected || row.State == remote.Limited) {
		if until := row.SchedulingBlockUntil; until != nil && until.Before(end) {
			end = *until
		}
	}
	for _, w := range []*remote.Window{&row.Short, &row.Week} {
		if w.Status != "known" {
			continue
		}
		if w.UpdatedAt.After(now) {
			return time.Time{}
		}
		if w.ValidUntil.Before(end) {
			end = w.ValidUntil
		}
	}
	return end
}
