package replenish

import (
	"context"

	"tosub2-go-port/internal/inventory"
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
	if err := s.reserveLocalUploads(ctx, r.Target, c.BaseURL, view.stock.Activity, o.local); err != nil {
		return nil, err
	}
	view.owners = o
	return o, nil
}

// Local history is independent of current remote membership. Neither a
// missing row nor a confirmed deletion makes an uploaded account new again.
// The index contains no grants and is discarded on the next observation.
func (s *Service) reserveLocalUploads(ctx context.Context, target, instance string, items []inventory.Item, o *remote.CandidateIndex) error {
	if err := s.visitAccountDeliveries(ctx, target, func(d AccountDelivery) error {
		if d.Instance == instance {
			switch accountDeliveryOutcome(d) {
			case "unknown", "saved":
				o.Reserve(d.Email, d.UserID, d.WorkspaceID)
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if s.repo != nil {
		err := s.repo.VisitProjectUploads(ctx, target, instance, func(entry inventory.ProjectUpload) {
			// A legacy marker can be issued before the first send.
			if entry.Delivery == "saved" || entry.Delivery == "pending" {
				o.Reserve(entry.Email, entry.UserID, entry.AccountID)
			}
		})
		if err != nil {
			return ErrProjectUploads
		}
	}
	for i := range items {
		item := &items[i]
		for event := range item.TargetUses(target, instance, true) {
			outcome := deliveryOutcome(event.State, event.Code)
			if outcome == "saved" || outcome == "unknown" {
				o.Reserve(item.Email, item.UserID, item.Workspace)
				break
			}
		}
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
