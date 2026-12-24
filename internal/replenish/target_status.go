package replenish

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"time"

	"tosub2-go-port/internal/privatefile"
)

type Status struct {
	Policy                      Policy     `json:"policy"`
	Connection                  Connection `json:"connection"`
	Observation                 *Summary   `json:"observation"`
	LastRun                     *Run       `json:"lastRun"`
	Running                     bool       `json:"running"`
	ActiveInspection            *Run       `json:"activeInspection,omitempty"`
	NextInspectionAt            time.Time  `json:"nextInspectionAt,omitzero"`
	ScheduleRecoveryOperationID string     `json:"scheduleRecoveryOperationId,omitempty"`
}

func (s *Service) Status(t string) (Status, error) {
	return s.StatusContext(context.Background(), t)
}

// ManualTarget is the destination review shown before a manual upload.
// A submission always checks the selected revisions again under its run lease.
type ManualTarget struct {
	Policy struct {
		Revision int64 `json:"revision"`
	} `json:"policy"`
	Connection Connection `json:"connection"`
	Running    bool       `json:"running"`
}

func (s *Service) ManualTargetContext(ctx context.Context, target string) (ManualTarget, error) {
	var state Status
	if _, err := s.targetState(ctx, target, &state); err != nil {
		return ManualTarget{}, err
	}
	result := ManualTarget{Connection: state.Connection, Running: state.Running}
	result.Policy.Revision = state.Policy.Revision
	return result, nil
}

// Both views check the same policy, connection and active or scheduled
// journal. Only the full status needs older completions and the observation.
func (s *Service) targetState(ctx context.Context, t string, state *Status) (Run, error) {
	if err := ctx.Err(); err != nil {
		return Run{}, err
	}
	p, err := s.policy(t)
	if err != nil {
		return Run{}, err
	}
	s.mu.Lock()
	active := s.active[t]
	s.mu.Unlock()
	*state = Status{Policy: p, Connection: s.deps.Connection(t), Running: active != ""}
	scheduled, err := s.inspectionStatus(ctx, t, state)
	if err != nil {
		return Run{}, err
	}
	if active != "" {
		state.NextInspectionAt = time.Time{}
		if state.ActiveInspection == nil {
			current, err := s.readRunContext(ctx, t, active)
			if err == nil && current.FinishedAt.IsZero() {
				state.ActiveInspection = &current
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return Run{}, err
			}
		}
	}
	return scheduled, ctx.Err()
}

// StatusContext only cancels the caller's reads. The scheduler and accepted
// operations own separate contexts and finish their own durable records.
func (s *Service) StatusContext(ctx context.Context, t string) (Status, error) {
	state, err := s.statusBase(ctx, t, nil)
	if err != nil {
		return state, err
	}
	_, _, err = s.loadStatusObservation(ctx, t, &state)
	return state, err
}

func (s *Service) statusBase(ctx context.Context, t string, proof *statusProof) (Status, error) {
	var state Status
	scheduled, err := s.targetState(ctx, t, &state)
	if err != nil {
		return state, err
	}
	// Snapshot before the potentially long journal read. Only a trusted
	// observation can support early validation, never an advance policy.
	var journal [sha256.Size]byte
	var digest *[sha256.Size]byte
	if proof != nil && !state.Policy.AdvanceEnabled {
		if info, err := os.Lstat(s.path(t, "observation")); err == nil {
			proof.file = privatefile.VersionOf(info)
			if proof.file.Inode != 0 {
				digest = &journal
			}
		}
	}
	last, e := s.recentRun(ctx, t, state.Running, digest)
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return state, e
	}
	if !scheduled.FinishedAt.IsZero() && (e != nil || scheduled.FinishedAt.After(last.FinishedAt)) {
		last, e = scheduled, nil
		digest = nil
	}
	if e == nil {
		// A previous mixed-type comparison is available in run history. Its
		// scope warning does not describe the current OAuth-only policy.
		if t != "sub2api" || !obsoleteSub2Scope(last.Code) && (last.Observation == nil ||
			last.Observation.ScopeMismatch == nil && last.PolicySnapshot != nil && last.PolicySnapshot.GroupIDs != nil) {
			state.LastRun = &last
			if digest != nil {
				proof.journal = *digest
			}
		}
	}
	return state, ctx.Err()
}

func (s *Service) loadStatusObservation(ctx context.Context, t string, state *Status) (os.FileInfo, time.Time, error) {
	var obs storedObservation
	var now time.Time
	p := state.Policy
	info, e := readWithInfo(s.path(t, "observation"), &obs)
	if e == nil {
		// CPA also accepts its original unversioned cache. Sub2API schema
		// 2 is the first to bind groups to the connection revision.
		compatible := t == "cpa" && (obs.Schema == 0 || obs.Schema == 1) || t == "sub2api" && obs.Schema == 2
		if compatible && obs.Revision != "" && obs.Revision == state.Connection.Revision && sourceScope(obs.Summary.SourceScope) == p.SourceScope {
			now = time.Now()
			state.Observation = displaySummary(p, obs.Summary, now)
			if p.AdvanceEnabled {
				s.displayAdvance(ctx, t, state, &obs, now)
			}
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, time.Time{}, e
	}
	return info, now, ctx.Err()
}

func (s *Service) displayAdvance(ctx context.Context, t string, state *Status, obs *storedObservation, now time.Time) {
	p, v := state.Policy, state.Observation
	if !v.Complete || !freshHealth(v.At, now) {
		// Incomplete observations never need a local snapshot. This also
		// preserves the original transport, management or freshness error.
		_, _ = s.evaluateAdvance(ctx, t, p, state.Connection, v, sourceEvidence{}, now)
		return
	}
	evidence := sourceEvidence{markers: obs.ProjectMarkerDigests}
	if t == "sub2api" && v.IdentitiesRedacted {
		// The public DTO intentionally omits notes. A hidden or conflicting
		// note must not turn into a verified ID-only match after a restart.
		complete := obs.SelectionDigests != nil && obs.ProjectMarkerDigests != nil
		for n := range v.Records {
			r := &v.Records[n]
			marker, marked := obs.ProjectMarkerDigests[r.RemoteID]
			stamp, stamped := obs.SelectionDigests[r.RemoteID]
			badMarker := marked && !validSelectionHash(marker)
			r.UnrecognizedNote = badMarker || stamped && (stamp == "" || selectionHasUnknownNote(stamp)) ||
				r.Binding == "" && !complete
			// A stock binding occupies the same note field. Only a
			// project note can be absent from an older group projection.
			if badMarker || !obs.OutsideScopeMarkersChecked && !r.InScope && r.Binding == "" && !marked {
				evidence.partialAccountMarkers = true
			}
		}
	}
	items, _, err := s.repo.TargetActivity(ctx, t, state.Connection.BaseURL)
	if err != nil {
		v.AdvanceLow = false
		v.Advance = &AdvanceSummary{Limit: p.advanceLimit(), Reason: "advance_state_unavailable"}
		if !v.CountLow && !v.QuotaLow {
			v.Reason = v.Advance.Reason
		}
		return
	}
	evidence.items = items
	_, _ = s.evaluateAdvance(ctx, t, p, state.Connection, v, evidence, time.Now())
}
