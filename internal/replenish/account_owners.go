package replenish

import (
	"context"
	"strings"

	remote "tosub2-go-port/internal/inventoryremote"
)

// Local deliveries and live collision checks answer different questions.
// A local veto never implies the target still has the account.
type uploadOwners struct {
	local *remote.CandidateIndex
	live  *remote.CandidateIndex
}

func (o *uploadOwners) HasEmail(email string) bool {
	return o != nil && (o.local.HasEmail(email) || o.live.HasEmail(email))
}

func (o *uploadOwners) Conflict(email, user, workspace string) string {
	if o.local != nil && o.local.Conflict(email, user, workspace) != "" {
		return "identity_conflict"
	}
	return o.live.Conflict(email, user, workspace)
}

// Apply this after choosing the directory representative, but before
// checking login material or truncating the candidate list to Limit.
func (q AccountSourceRequest) SkipAccount(jobID, email string) bool {
	return q.tried[jobID] || q.owners.HasEmail(email)
}

// A new listing invalidates this view, as does releasing the target lease
// while waiting for a login. A resumed parent must build its own view.
func (s *Service) accountOwners(ctx context.Context, r *Run, c Connection, view *roundObservation) (*uploadOwners, error) {
	if view.owners != nil {
		return view.owners, nil
	}
	if c.BaseURL == "" {
		return nil, ErrStorage
	}
	// Evidence here can only veto a create. It is never a slot, proof of
	// remote availability or authority to clean up an account.
	o := &uploadOwners{
		local: remote.NewCandidateIndex(r.Target, nil, len(r.RoundSaves)),
		live:  remote.NewCandidateIndex(r.Target, view.summary.Records, 0),
	}
	r.reserveRoundMembers(o.local, view.stock.Activity)
	if err := s.visitLocalUploads(ctx, false, o.local.Reserve); err != nil {
		return nil, err
	}
	view.stock.VisitUploadIdentities(o.local.Reserve)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	view.owners = o
	return o, nil
}

// Only the veto is global. The original destination still owns the
// receipt, its readback, capacity, cooldown and any cleanup decision.
// Planning shares the observation's stock. Refresh it after directory
// discovery and under the subject's lease just before a new intent.
func (s *Service) visitLocalUploads(ctx context.Context, refreshStock bool, visit func(email, user, workspace string)) error {
	for _, target := range historyTargets {
		err := s.visitAccountDeliveries(ctx, target, func(d AccountDelivery) error {
			switch accountDeliveryOutcome(d) {
			case "unknown", "saved":
				visit(d.Email, d.UserID, d.WorkspaceID)
			}
			return nil
		})
		if err != nil {
			// No new request was sent. An unreadable historical ledger
			// cannot make this transfer's own settlement uncertain.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return ErrProjectUploads
		}
	}
	if s.repo != nil {
		if err := s.repo.VisitProjectUploadIdentities(ctx, visit); err != nil {
			return ErrProjectUploads
		}
		if refreshStock {
			return s.repo.VisitUploadIdentities(ctx, visit)
		}
	}
	return ctx.Err()
}

// Compare one prepared identity without retaining a second index. A live
// remote collision is still checked separately against the selected service.
func (s *Service) recheckLocalUpload(ctx context.Context, d remote.Dispatch, refreshStock bool) error {
	conflict := false
	err := s.visitLocalUploads(ctx, refreshStock, func(email, user, workspace string) {
		if email != "" && strings.EqualFold(email, d.Email) ||
			user != "" && workspace != "" && user == d.UserID && workspace == d.AccountID {
			conflict = true
		}
	})
	if err != nil {
		return err
	}
	if conflict {
		return remote.ErrConflict
	}
	return nil
}

// Check the actual grant, including alternate local accounts that identify
// the same remote user and workspace only after preparation.
func (s *Service) checkAccountOwner(ctx context.Context, r *Run, c Connection, view *roundObservation, d remote.Dispatch) error {
	owners, err := s.accountOwners(ctx, r, c, view)
	if err != nil {
		return err
	}
	if owners.Conflict(d.Email, d.UserID, d.AccountID) != "" {
		return remote.ErrConflict
	}
	return nil
}
