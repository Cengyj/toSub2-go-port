package console

import (
	"context"
	"errors"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
)

// A missing login Job is only a reason not to log in. The absence exception
// requires agreement of the durable directory, inventory and delivery ledger.
// Keep only the initial checks and revision hashes for the active cycle.
func (s *Server) planSub2Absence(ctx context.Context, base string, rows []inventory.Sub2CleanupIdentity, revisions map[string]string, allSources bool) *remote.Sub2AbsenceGuard {
	instance, err := application.InventoryInstance("sub2api", base)
	if err != nil || s.jobs == nil || s.inventory == nil || s.replenish == nil {
		return nil
	}
	// Only the saved policy can admit a marker without a local issuer.
	// Pin that decision before the next observation. It cannot be restored
	// from a persisted receipt or inferred from a missing lookup later.
	proofs := make(map[string]*inventory.Sub2MarkerProof)
	for i, row := range rows {
		if row.Marker() != "" {
			proof := inventory.NewSub2MarkerProof(allSources)
			proofs[row.RemoteID], rows[i].MarkerProof = proof, proof
		}
	}
	initial := s.verifySub2Absence(ctx, instance, rows)
	verify := func(ctx context.Context, rows []inventory.Sub2CleanupIdentity) map[string]remote.Sub2AbsenceState {
		for i := range rows {
			rows[i].MarkerProof = proofs[rows[i].RemoteID]
		}
		return s.verifySub2Absence(ctx, instance, rows)
	}
	return &remote.Sub2AbsenceGuard{
		Revisions: revisions, Initial: initial, Verify: verify,
		Hold: func(ctx context.Context, row inventory.Sub2CleanupIdentity) (func(), error) {
			row.MarkerProof = proofs[row.RemoteID]
			releaseItem, err := s.inventory.HoldAbsentSub2Credential(ctx, instance, row)
			if err != nil {
				if errors.Is(err, inventory.ErrGrantOwned) || errors.Is(err, inventory.ErrConflict) {
					return nil, remote.ErrSub2LocalChanged
				}
				return nil, err
			}
			stock, err := s.replenish.ConflictingSub2StockObservations(ctx, instance, []inventory.Sub2CleanupIdentity{row})
			if err != nil || stock[row.RemoteID] {
				releaseItem()
				if err != nil {
					return nil, remote.ErrSub2LocalUnavailable
				}
				return nil, remote.ErrSub2LocalChanged
			}
			allowed, err := s.replenish.UnblockedSub2Cleanup(ctx, instance, []inventory.Sub2CleanupIdentity{row})
			if err != nil || ctx.Err() != nil {
				releaseItem()
				return nil, remote.ErrSub2LocalUnavailable
			}
			if !allowed[row.RemoteID] {
				releaseItem()
				return nil, remote.ErrSub2LocalChanged
			}
			// Login output can reveal a renamed member only at publication.
			// Inspect its current owners last, with inventory already fenced.
			releaseAccount, err := s.jobs.HoldAbsentAccount(ctx, cleanupAccountSubject(row))
			if err != nil {
				releaseItem()
				if errors.Is(err, jobs.ErrAccountQueryBusy) || errors.Is(err, jobs.ErrTOTPRecoveryPending) {
					return nil, remote.ErrSub2LocalChanged
				}
				return nil, err
			}
			return func() { releaseAccount(); releaseItem() }, nil
		},
	}
}

func cleanupAccountSubject(row inventory.Sub2CleanupIdentity) jobs.AccountSubject {
	return jobs.AccountSubject{Email: row.Email, UserID: row.UserID, Workspace: row.Workspace}
}

// Each authority may veto only. The first veto remains the explanation for
// this observation. Keep the complete batch for duplicate/marker checks,
// even when another row in it has already failed an earlier check.
func (s *Server) verifySub2Absence(ctx context.Context, instance string, rows []inventory.Sub2CleanupIdentity) map[string]remote.Sub2AbsenceState {
	subjects := make([]jobs.AccountSubject, len(rows))
	for i, row := range rows {
		subjects[i] = cleanupAccountSubject(row)
	}
	states := make(map[string]remote.Sub2AbsenceState, len(rows))
	accounts, err := s.jobs.AccountAbsence(ctx, subjects)
	for i, row := range rows {
		switch {
		case errors.Is(err, jobs.ErrAccountMetadataUnreadable):
			states[row.RemoteID] = remote.Sub2AccountIndexUnavailable
		case errors.Is(err, jobs.ErrAccountOutputUnreadable):
			states[row.RemoteID] = remote.Sub2AccountOutputUnavailable
		case err != nil:
			states[row.RemoteID] = remote.Sub2AccountUnavailable
		case accounts[subjects[i]] == jobs.AccountRetained:
			states[row.RemoteID] = remote.Sub2AccountRetained
		case accounts[subjects[i]] == jobs.AccountOutputMatch:
			states[row.RemoteID] = remote.Sub2AccountOutputMatch
		case accounts[subjects[i]] == jobs.AccountOccupied:
			states[row.RemoteID] = remote.Sub2AccountOccupied
		case accounts[subjects[i]] != jobs.AccountAbsent:
			states[row.RemoteID] = remote.Sub2AccountUnavailable
		case !row.Observed.Compatible(row.Binding, row.RemoteID) || !row.Observed.Compatible(row.ProjectMarker, row.RemoteID):
			states[row.RemoteID] = remote.Sub2IdentityConflict
		}
	}
	if len(states) == len(rows) {
		return states
	}
	credentials, err := s.inventory.Sub2CredentialAbsence(ctx, instance, rows)
	for _, row := range rows {
		id := row.RemoteID
		if _, blocked := states[id]; blocked {
			continue
		}
		if err != nil {
			states[id] = remote.Sub2CredentialUnavailable
			continue
		}
		switch credentials[id] {
		case inventory.Sub2CredentialAbsent:
			continue
		case inventory.Sub2CredentialPresent:
			states[id] = remote.Sub2CredentialPresent
		case inventory.Sub2CredentialPending:
			states[id] = remote.Sub2CredentialPending
		case inventory.Sub2CredentialConflict:
			states[id] = remote.Sub2CredentialConflict
		case inventory.Sub2CredentialInvalid:
			states[id] = remote.Sub2IdentityInvalid
		default:
			states[id] = remote.Sub2CredentialUnavailable
		}
	}
	if len(states) == len(rows) {
		return states
	}
	stock, stockErr := s.replenish.ConflictingSub2StockObservations(ctx, instance, rows)
	allowed, err := s.replenish.UnblockedSub2Cleanup(ctx, instance, rows)
	for _, row := range rows {
		id := row.RemoteID
		if _, blocked := states[id]; blocked {
			continue
		}
		switch {
		case row.Marker() != "" && stockErr != nil:
			states[id] = remote.Sub2CredentialUnavailable
		case stock[id]:
			states[id] = remote.Sub2CredentialConflict
		case err != nil || ctx.Err() != nil:
			states[id] = remote.Sub2DeliveryUnavailable
		case !allowed[id]:
			states[id] = remote.Sub2DeliveryConflict
		default:
			states[id] = remote.Sub2LocalAbsent
		}
	}
	return states
}
