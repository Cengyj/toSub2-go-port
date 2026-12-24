package replenish

import (
	"context"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// After releasing the claim's account lock, checkpoint the unanswered request
// and give its target one bounded read. A readback always ends this round.
func (s *Service) checkUnknownUpload(ctx context.Context, c Connection, r *Run) string {
	check := r.UploadReadback
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	r.Results = s.claimResults(finish, r, len(r.Claims)-1)
	r.Results = append(r.Results, UploadResult{ID: check.ID, OperationID: check.OperationID, State: "upload_unknown",
		Outcome: "unknown", Code: "upload_result_unknown", HTTPStatus: r.HTTPStatus})
	err := retryLocalRecord(finish, func() error {
		return commit(finish, s.runPath(r.Target, r.OperationID), *r)
	})
	cancel()
	if err != nil {
		return "local_commit_pending"
	}

	return s.verifyUnansweredCreate(ctx, c, r)
}

func (s *Service) verifyUnansweredCreate(ctx context.Context, c Connection, r *Run) string {
	check := r.UploadReadback
	// The raw response is already durable. An unresolved earlier receipt
	// would prevent even a negative check from being published at finish.
	// Resolve it locally before opening the one bounded target read.
	if r.Pending < 1 || s.repairEarlierResults(ctx, r) != nil {
		return "local_commit_pending"
	}
	readCtx, stop := context.WithTimeout(inspectionContext(ctx), 5*time.Second)
	defer stop()
	remoteID, err := s.readUnknownUpload(readCtx, c, r)
	check.CheckedAt = time.Now().UTC()
	check.Code = "upload_result_unknown"
	if err != nil {
		check.Code, check.HTTPStatus = code(err), httpStatus(err)
		r.InspectionCode = check.Code
		if check.HTTPStatus != 0 {
			r.HTTPStatus = check.HTTPStatus
		}
		return "upload_result_unknown"
	}
	if remoteID == "" {
		return "upload_result_unknown"
	}
	return s.checkpointConfirmation(ctx, r, remoteID, nil)
}

func (s *Service) checkpointConfirmation(ctx context.Context, r *Run, remoteID string, receipt *inventory.Event) string {
	check := r.UploadReadback
	check.Code, check.RemoteID = "remote_binding_confirmed", remoteID
	r.Accepted++
	r.Pending--
	r.includeConfirmedDispatch()
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	// Save the readback before updating the cooldown. A crash between these
	// local writes still leaves the original response and proof together.
	if err := retryLocalRecord(finish, func() error {
		return commit(finish, s.runPath(r.Target, r.OperationID), *r)
	}); err != nil {
		return "local_commit_pending"
	}
	if err := retryLocalRecord(finish, func() error {
		return s.ensureDispatchTime(finish, r.Target, check.CheckedAt, receipt)
	}); err != nil {
		return "local_commit_pending"
	}
	return check.Code
}

// An interrupted intent was deliberately omitted from Dispatched. A later
// confirmation proves the send. Older checkpoints can already include it,
// so count the known rows instead of incrementing on every restart.
func (r *Run) includeConfirmedDispatch() {
	check := r.UploadReadback
	if r.Code != "interrupted_check_receipts" {
		return
	}
	deliveries := r.accountDeliveryTotals().dispatched
	confirmedIntent := false
	for i := range r.Results {
		row := &r.Results[i]
		switch row.Outcome {
		case "saved", "rejected":
			deliveries++
		case "unknown":
			if row.Code == "interrupted_check_receipts" || row.Code == "local_commit_pending" {
				if row.ID != check.ID || row.OperationID != check.OperationID {
					continue
				}
				confirmedIntent = true
			}
			deliveries++
		}
	}
	if confirmedIntent && r.Dispatched+1 == deliveries {
		r.Dispatched = deliveries
	}
}

// Restore the second half of a confirmed readback. Both target and original
// operation leases are held. Recheck the raw owner before changing any local
// state. The checkpoint already includes Accepted and Pending exactly once.
func (s *Service) restoreConfirmedReadback(ctx context.Context, r *Run) error {
	check := r.UploadReadback
	if s.repo == nil || check.CheckedAt.IsZero() || r.Accepted < 1 || r.Pending < 0 {
		return ErrStorage
	}
	attempt, err := s.repo.ReadUploadAttempt(ctx, check.ID, check.OperationID)
	if err != nil || !attempt.Intent || attempt.Result.Generation != check.Generation {
		return ErrStorage
	}
	if err := s.checkReadbackOwner(ctx, r, check.ClaimRef, attempt.Result); err != nil {
		return err
	}
	r.includeConfirmedDispatch()
	if r.Accepted > r.Dispatched {
		return ErrStorage
	}
	if err := s.ensureDispatchTime(ctx, r.Target, check.CheckedAt, &attempt.Result); err != nil {
		return err
	}
	r.recordRecoveryResult(check.Code)
	return nil
}

func (s *Service) readUnknownUpload(ctx context.Context, c Connection, r *Run) (string, error) {
	check := r.UploadReadback
	attempt, err := s.repo.ReadUploadAttempt(ctx, check.ID, check.OperationID)
	if cause := context.Cause(ctx); cause != nil {
		return "", cause
	}
	if err != nil {
		return "", ErrStorage
	}
	e := attempt.Result
	if !attempt.Intent || e.OperationID != check.OperationID || e.Generation != check.Generation ||
		e.Target != r.Target || e.Instance != c.BaseURL || e.ConfigVersion != c.Version || e.PolicyVersion != r.PolicyRevision {
		return "", ErrStorage
	}
	return s.readDeliveryConfirmation(ctx, c, r, remote.Dispatch{RemoteID: e.RemoteID, Binding: e.Binding, Digest: e.Digest})
}

// Both sources supply only the public reference from the original intent.
// The result is evidence for that operation only, never permission to retry.
func (s *Service) readDeliveryConfirmation(ctx context.Context, c Connection, r *Run, d remote.Dispatch) (string, error) {
	if !c.Configured || c.Adapter == nil || c.Revision != r.ConfigRevision {
		return "", ErrRevision
	}
	if err := s.current(ctx, r, c); err != nil {
		return "", err
	}
	if d.Binding == "" || d.Digest == "" {
		return "", ErrStorage
	}
	var remoteID string
	var err error
	if r.Target == "cpa" {
		reader, ok := c.Adapter.(interface {
			ConfirmUpload(context.Context, string, string, string) (bool, error)
		})
		if !ok {
			return "", remote.ErrIncomplete
		}
		var found bool
		found, err = reader.ConfirmUpload(ctx, d.RemoteID, d.Binding, d.Digest)
		if found {
			remoteID = d.RemoteID
		}
	} else {
		remoteID, err = s.readSub2Confirmation(ctx, c, r, d)
	}
	if cause := context.Cause(ctx); cause != nil {
		return "", cause
	}
	if current := s.current(ctx, r, c); current != nil {
		return "", current
	}
	return remoteID, err
}

// The same row may be visible outside the selected groups. Only a single,
// in-scope note of the right kind can settle an unanswered delivery.
func confirmsSub2Marker(row *remote.Record, account bool) bool {
	if row == nil || row.RemoteID == "" || !row.InScope || row.UnrecognizedNote {
		return false
	}
	if account {
		return row.ProjectMarker != "" && row.Binding == ""
	}
	return row.Binding != "" && row.ProjectMarker == ""
}

func (s *Service) readSub2Confirmation(ctx context.Context, c Connection, r *Run, d remote.Dispatch) (string, error) {
	project := r.PolicySnapshot != nil && r.PolicySnapshot.SourceScope == SourceProject
	if project {
		ctx = remote.WithProjectSources(ctx)
	}
	o, err := c.Adapter.Observe(ctx)
	if err != nil {
		return "", err
	}
	if !o.Complete || !o.IdentitiesRedacted || !freshHealth(o.ObservedAt, time.Now()) {
		return "", remote.ErrIncomplete
	}
	if project {
		items, _, err := s.repo.TargetActivity(ctx, r.Target, c.BaseURL)
		if err != nil {
			return "", ErrProjectUploads
		}
		o, err = s.scopeObservation(ctx, r.Target, Policy{SourceScope: SourceProject}, c, o, items)
		if err != nil {
			return "", err
		}
	}
	// Scan once for this single marker, including copies outside the group.
	// Check the ID separately so a second row cannot borrow the same ID.
	var match *remote.Record
	for i := range o.Records {
		row := &o.Records[i]
		marker := row.Binding
		if d.Source == remote.DispatchSourceAccount {
			marker = row.ProjectMarker
		}
		if marker != d.Binding {
			continue
		}
		if match != nil {
			if d.Source == remote.DispatchSourceAccount {
				return "", remote.ErrConflict
			}
			return "", nil
		}
		match = row
	}
	if !confirmsSub2Marker(match, d.Source == remote.DispatchSourceAccount) || d.RemoteID != "" && match.RemoteID != d.RemoteID ||
		selectedRemoteAccount(o.Records, match.RemoteID) != match {
		return "", nil
	}
	return match.RemoteID, nil
}
