package replenish

import (
	"context"
	"errors"
	"os"
	"slices"

	"tosub2-go-port/internal/privatefile"
)

// RunReceipt confirms the exact operation's final publication before the
// caller may advance a cycle or release a wait.
func (s *Service) RunReceipt(ctx context.Context, target, id string) (Run, error) {
	return s.lookupRunReceipt(ctx, target, id, s.loadControlRun, s.checkCompletionEvidence)
}

// InspectRunReceipt is for display only. It never certifies a completion
// for a control decision or searches for a missing ID as a child.
func (s *Service) InspectRunReceipt(ctx context.Context, target, id string) (Run, error) {
	// Only the CPA verification is visible in the history response. Looking
	// up a rotation here would sync an item directory to decide nothing.
	return s.lookupRunReceipt(ctx, target, id, s.loadRun, s.checkCPACleanupEvidence)
}

func (s *Service) lookupRunReceipt(ctx context.Context, target, id string,
	load func(string, string) (Run, error), project func(context.Context, *Run)) (Run, error) {
	if !validTarget(target) || !ValidID(id) {
		return Run{}, ErrPolicy
	}
	if err := ctx.Err(); err != nil {
		return Run{}, err
	}
	r, err := load(target, id)
	if errors.Is(err, os.ErrNotExist) {
		return Run{}, nil
	}
	if err == nil && r.Code == "started" {
		r, err = s.resolveStarted(ctx, r)
		if err == nil && !r.FinishedAt.IsZero() {
			// A writer finished between the first read and the shared
			// operation lease. Apply the same completion check to its file.
			r, err = load(target, id)
		}
	}
	if err != nil {
		return Run{}, err
	}
	if !r.FinishedAt.IsZero() {
		project(ctx, &r)
	}
	return r, ctx.Err()
}

// Project later local evidence without rewriting a completed operation.
// A deferred refresh ends the credential loop before an upload is sent.
func (s *Service) checkCompletionEvidence(ctx context.Context, r *Run) {
	s.checkCPACleanupEvidence(ctx, r)
	r.recoveredRotation = nil
	last := len(r.Claims) - 1
	if last < 0 || len(r.Claims) != len(r.Results) || r.Results[last].State != "refresh_save_pending" || s.repo == nil {
		return
	}
	claim := r.Claims[last]
	result, err := s.repo.ReadRecoveredRotation(ctx, claim.ID, claim.OperationID)
	if err == nil && r.matchesAttempt(claim, result) && result.Generation == claim.Generation+1 {
		r.recoveredRotation = &claim
	}
}

// An atomic replacement can be visible even when the writer reported a
// failed directory flush. Keep that uncertainty separate from a missing ID.
func confirmReceiptDirectory(path string) error {
	if err := privatefile.SyncDirectory(path); err != nil {
		return errors.Join(ErrStorage, privatefile.ErrDurabilityUncertain)
	}
	return nil
}

// Always decode and verify the actual journal. Only reuse the directory
// flush for an unchanged, verified file version, retaining at most one per
// target. Filesystems without a reliable version always require a flush.
func (s *Service) loadControlRun(target, id string) (Run, error) {
	var r Run
	_, info, err := s.readJournal(target, id, &r)
	if err != nil || r.FinishedAt.IsZero() {
		return r, err
	}
	if err := s.confirmRunJournal(target, id, info); err != nil {
		return Run{}, err
	}
	return r, nil
}

func (s *Service) confirmRunJournal(target, id string, info os.FileInfo) error {
	slot := slices.Index(historyTargets[:], target)
	if slot < 0 {
		return ErrPolicy
	}
	version := privatefile.VersionOf(info)
	s.mu.Lock()
	known := s.confirmedRuns[slot]
	s.mu.Unlock()
	if known.Matches(version) {
		return nil
	}
	if err := confirmReceiptDirectory(s.runDir(target)); err != nil {
		return err
	}
	current, err := os.Lstat(s.runPath(target, id))
	if err != nil || !os.SameFile(info, current) || info.Size() != current.Size() ||
		info.Mode() != current.Mode() || !info.ModTime().Equal(current.ModTime()) ||
		version.Inode != 0 && !version.Matches(privatefile.VersionOf(current)) {
		return ErrStorage
	}
	if version.Inode != 0 {
		s.mu.Lock()
		s.confirmedRuns[slot] = version
		s.mu.Unlock()
	}
	return nil
}

// ResumeRun requires a previously observed parent. Under the target lease
// it may reconcile that exact journal, or continue an already checkpointed
// account wait. Absence or a different owner never authorizes fresh work.
func (s *Service) ResumeRun(ctx context.Context, prior Run) (Run, error) {
	switch prior.Action {
	case "execute", "automatic", "auto-maintain":
	default:
		return Run{}, ErrStorage
	}
	return s.processRun(ctx, prior, nil, resumeExisting)
}

// WaitingChildID returns only the single, still-unsent preparation in a
// consistent parent. It does not by itself prove admission or worker exit.
func (r *Run) WaitingChildID() string {
	attempt, err := r.waitingAttempt()
	if err != nil {
		return ""
	}
	return attempt.ChildID
}

// HasAccountWait is read-only. An independent wait must have both its
// operation journal and the small, original ownership reference.
func (s *Service) HasAccountWait(target, id string) (bool, error) {
	if !validTarget(target) || !ValidID(id) {
		return false, ErrPolicy
	}
	var ref accountWaitReference
	err := read(s.accountWaitPath(target, id), &ref)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || ref.Schema != 1 || ref.OperationID != id {
		return false, ErrStorage
	}
	return true, nil
}
