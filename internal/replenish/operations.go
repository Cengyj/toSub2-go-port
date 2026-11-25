package replenish

import (
	"context"
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/protocol"
)

// transition finishes local evidence after remote I/O, even when the request
// that started the operation has since disconnected.
func (s *Service) transition(i inventory.Item, u inventory.Update) (inventory.Item, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.repo.Transition(ctx, i.ID, i.OperationID, u)
}

func identity(i inventory.Item, r remote.Record) bool {
	return i.UserID != "" && i.UserID == r.UserID && i.Workspace != "" && i.Workspace == r.AccountID && strings.EqualFold(i.Email, r.Email)
}

func bound(i inventory.Item, r remote.Record) bool {
	return i.Binding != "" && i.Binding == r.Binding && (i.RemoteID == "" || i.RemoteID == r.RemoteID) && identity(i, r)
}

func (s *Service) reconcile(ctx context.Context, t string, c Connection, items []inventory.Item, o Summary, preview bool) (int, error) {
	pending := 0
	var records remoteRecordIndex
	for _, i := range items {
		if !i.RemovalRequestedAt.IsZero() || i.Target != t || i.Instance != c.BaseURL {
			continue
		}
		if !preview && (i.State == "dispatching" || i.State == "upload_unknown" || i.State == "deleting" || i.State == "delete_unknown") {
			restored, e := s.repo.RecoverReceipt(ctx, i.ID, i.OperationID)
			if e == nil {
				i = restored
			} else if !errors.Is(e, inventory.ErrNotFound) {
				return pending, e
			}
		}
		switch i.State {
		case "claimed":
			// The per-target OS lease excludes a live owner. No write intent exists.
			if !preview {
				if _, e := s.transition(i, inventory.Update{State: "available", Code: "claim_recovered"}); e != nil {
					return pending, e
				}
			}
			continue
		case "refreshing", "refresh_unknown", "refresh_save_pending":
			if !preview {
				// The only permitted recovery reads an already protected new generation.
				restored, e := s.repo.RecoverRotation(ctx, i.ID, i.OperationID)
				if e == nil && restored.State == "claimed" {
					if _, e = s.transition(restored, inventory.Update{State: "available", Code: "rotation_recovered"}); e != nil {
						return pending, e
					}
				}
			}
			continue
		case "dispatching", "upload_unknown", "accepted", "quota_pending", "deleting", "delete_unknown":
		default:
			continue
		}
		if records.byID == nil {
			records = indexRemoteRecords(o.Records)
		}
		match := records.matchBinding(i)
		_, seenID := records.byID[i.RemoteID]
		deleting := i.State == "deleting" || i.State == "delete_unknown"
		if match == nil {
			cleanupVersion := i.CleanupConfigVersion
			if cleanupVersion == 0 { // v1 intents predating a separate cleanup generation
				cleanupVersion = i.ConfigVersion
			}
			if deleting && !seenID && i.RemoteID != "" && o.Complete && cleanupVersion == c.Version {
				// Eligible-only listings can omit a replaced record whose provider changed.
				// Require single-resource absence proof from the adapter when available.
				if checker, ok := c.Adapter.(interface {
					Absent(context.Context, string) (bool, error)
				}); ok && !preview {
					absent, e := checker.Absent(ctx, i.RemoteID)
					if e != nil {
						return pending + 1, e
					}
					if e == nil && absent {
						if _, e = s.transition(i, inventory.Update{State: "deleted", Code: "absence_confirmed"}); e != nil {
							return pending, e
						}
						continue
					}
				}
			}
			pending++
			continue
		}
		if deleting {
			pending++
			continue
		}
		healthy := match.InScope && match.State == remote.Normal && freshHealth(match.ObservedAt, time.Now())
		if preview {
			if !healthy || match.QuotaID == "" {
				pending++
			} else if _, ok := effective(*match, time.Now()); !ok {
				pending++
			}
		} else {
			if i.State == "dispatching" || i.State == "upload_unknown" {
				var e error
				i, e = s.transition(i, inventory.Update{State: "accepted", Code: "remote_binding_confirmed", RemoteID: match.RemoteID})
				if e != nil {
					return pending, e
				}
			}
			if !healthy {
				pending++
				continue
			}
			state, reason := "verified", "remote_verified"
			if _, ok := effective(*match, time.Now()); !ok || match.QuotaID == "" {
				state, reason = "quota_pending", "remote_quota_pending"
				pending++
			}
			if i.State != state {
				if _, e := s.transition(i, inventory.Update{State: state, Code: reason, RemoteID: match.RemoteID}); e != nil {
					return pending, e
				}
			}
		}
	}
	return pending, nil
}
func (s *Service) dispatch(ctx context.Context, t string, p Policy, c Connection, o Summary, r *Run, i inventory.Item, writer manualCreator) string {
	mark := func(state, reason string) string {
		_, e := s.transition(i, inventory.Update{State: state, Code: reason})
		if e != nil {
			return "local_commit_pending"
		}
		return reason
	}
	materialFailure := func(err error) string {
		if ctx.Err() != nil {
			return mark("available", "paused")
		}
		if errors.Is(err, inventory.ErrUnavailable) {
			return mark("available", "inventory_unavailable")
		}
		return mark("quarantined", code(err))
	}
	r.Claims = append(r.Claims, ClaimRef{i.ID, i.OperationID, i.Generation})
	if e := commit(ctx, s.runPath(t, r.OperationID), r); e != nil {
		return mark("available", "run_write_failed")
	}
	unlock, e := accountlock.Acquire(s.deps.Origin, i.Email)
	if e != nil {
		return mark("available", "account_busy")
	}
	defer unlock()
	validate := func() error {
		if e := s.current(ctx, t, p, c); e != nil {
			return e
		}
		now, e := s.repo.Get(ctx, i.ID)
		if e != nil || now.Generation != i.Generation || now.OperationID != i.OperationID || now.State != i.State {
			return ErrRevision
		}
		return s.deps.Guard(ctx, now)
	}
	if e := validate(); e != nil {
		if errors.Is(e, ErrRevision) || errors.Is(e, ErrPaused) || ctx.Err() != nil {
			return mark("available", code(e))
		}
		return mark("paused", "account_guard_blocked")
	}
	for _, rr := range o.Records {
		if identity(i, rr) {
			_, e = s.transition(i, inventory.Update{State: "existing", Code: "remote_exists", RemoteID: rr.RemoteID})
			if e != nil {
				return "local_commit_pending"
			}
			return "remote_exists"
		}
		if strings.EqualFold(i.Email, rr.Email) || i.UserID != "" && i.UserID == rr.UserID && i.Workspace == rr.AccountID {
			return mark("quarantined", "identity_conflict")
		}
	}
	material, e := s.repo.Material(ctx, i.ID, i.Generation)
	if e != nil {
		return materialFailure(e)
	}
	account, e := material.Account()
	if e != nil {
		return mark("quarantined", "material_invalid")
	}
	if !i.ExpiresAt.IsZero() && !time.Now().Before(i.ExpiresAt) {
		if !p.RefreshEnabled || r.Action == "manual-upload" {
			return mark("needs_update", "authorization_expired")
		}
		if e = validate(); e != nil {
			return mark("available", "revision_changed")
		}
		i, e = s.transition(i, inventory.Update{State: "refreshing", Code: "refresh_intent"})
		if e != nil {
			return "local_commit_pending"
		}
		// A policy change or maintenance drain can coincide with the intent write.
		if e = validate(); e != nil {
			return mark("needs_update", "refresh_unsent")
		}
		tokens, e := s.deps.Refresh(ctx, i, account)
		if e != nil {
			if errors.Is(e, inventory.ErrRefreshUnsent) {
				return mark("needs_update", "refresh_unsent")
			}
			var rejected *protocol.TokenEndpointError
			if errors.As(e, &rejected) && rejected.Status == 400 && rejected.Code == "invalid_grant" {
				return mark("needs_update", "refresh_rejected")
			}
			return mark("refresh_unknown", "refresh_result_unknown")
		}
		finish, end := context.WithTimeout(context.Background(), 15*time.Second)
		i, e = s.repo.Rotate(finish, i.ID, i.OperationID, tokens)
		end()
		if i.State == "quarantined" {
			return "refresh_identity_conflict"
		}
		if e != nil || i.State != "claimed" {
			return "refresh_save_pending"
		}
		if e = s.current(ctx, t, p, c); e != nil {
			return mark("available", code(e))
		}
		material, e = s.repo.Material(ctx, i.ID, i.Generation)
		if e != nil {
			return materialFailure(e)
		}
		account, e = material.Account()
		if e != nil {
			return mark("quarantined", "material_invalid")
		}
	}
	groupID := p.GroupID
	create := c.Adapter.Create
	if writer != nil {
		groupID = 0 // Use saved service upload groups, regardless of automatic policy scope.
		create = writer.CreateManual
	}
	d, e := c.Adapter.Prepare(account, i.OperationID, groupID)
	if e != nil {
		return mark("quarantined", "incompatible_material")
	}
	if !strings.EqualFold(d.Email, i.Email) || d.UserID != i.UserID || d.AccountID != i.Workspace {
		return mark("quarantined", "dispatch_identity_mismatch")
	}
	qualityGuard, e := s.deps.Quality(ctx, i, account, validate, func(reason string) error {
		_, err := s.transition(i, inventory.Update{State: i.State, Code: reason})
		return err
	})
	if e != nil {
		return mark("paused", "quality_gate_blocked")
	}
	if e = validate(); e != nil {
		return mark("available", "revision_changed")
	}
	if p.SourceScope == SourceProject {
		ctx = remote.WithProjectSources(ctx)
	}
	checkCtx := remote.WithObservationCheck(ctx, func(live remote.Observation) error {
		if !live.Complete || !freshHealth(live.ObservedAt, time.Now()) {
			return remote.ErrIncomplete
		}
		if p.SourceScope == SourceProject {
			currentItems, err := s.repo.Snapshot(ctx)
			if err != nil {
				return ErrProjectUploads
			}
			live, err = s.scopeObservation(ctx, t, p, c, live, currentItems)
			if err != nil {
				return err
			}
		}
		v := Evaluate(p, live, time.Now())
		if len(live.Records) >= p.TotalLimit {
			return errTotalLimit
		}
		if r.Action != "manual-upload" && !(v.CountLow || v.QuotaLow) {
			return ErrGapClosed
		}
		return nil
	})
	id, e := create(remote.WithBeforeSend(checkCtx, func() error {
		if err := validate(); err != nil {
			return err
		}
		if !i.ExpiresAt.IsZero() && !time.Now().Before(i.ExpiresAt) {
			return inventory.ErrConflict
		}
		if err := qualityGuard(); err != nil {
			return err
		}
		if err := commit(ctx, s.path(t, "dispatch-time"), time.Now().UTC()); err != nil {
			return err
		}
		next, err := s.transition(i, inventory.Update{State: "dispatching", Code: "upload_intent", Digest: d.Digest, RemoteID: d.RemoteID, Binding: d.Binding})
		if err != nil {
			return err
		}
		i = next
		// Policy may be disabled while the durable intent is being committed.
		return s.current(ctx, t, p, c)
	}), d)
	if i.State == "claimed" && errors.Is(e, ErrGapClosed) && errors.Is(e, remote.ErrUnsent) {
		return mark("available", "gap_rechecked")
	}
	if i.State == "claimed" && errors.Is(e, remote.ErrUnsent) && !errors.Is(e, ErrStorage) {
		return mark("available", code(e))
	}
	if errors.Is(e, remote.ErrUnsent) || errors.Is(e, remote.ErrConflict) {
		return mark("quarantined", code(e))
	}
	r.Dispatched++
	if e != nil {
		if targetBlocked(code(e)) {
			return mark("quarantined", code(e))
		}
		if errors.Is(e, remote.ErrRejected) {
			return mark("quarantined", "upload_rejected")
		}
		r.Pending++
		return mark("upload_unknown", "upload_result_unknown")
	}
	r.Accepted++
	r.Pending++
	if _, e = s.transition(i, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: id}); e != nil {
		return "local_commit_pending"
	}
	return ""
}

var ErrGapClosed = errors.New("远端最新观察已不具备已确认的缺口")
var errTotalLimit = errors.New("已达到目标总量上限")

func (s *Service) cleanup(ctx context.Context, t string, p Policy, c Connection, items []inventory.Item, o Summary, r *Run, preview bool) string {
	var records remoteRecordIndex
	for _, i := range items {
		if !i.RemovalRequestedAt.IsZero() || i.Target != t || i.Instance != c.BaseURL || i.RemoteID == "" || i.Binding == "" {
			continue
		}
		switch i.State {
		case "verified", "accepted", "quota_pending":
		default:
			continue
		}
		if records.byID == nil {
			records = indexRemoteRecords(o.Records)
		}
		rr := records.matchBinding(i)
		if rr == nil || !rr.InScope || rr.State != remote.Invalid || rr.CleanupProof == "" || !freshHealth(rr.ProofAt, time.Now()) {
			continue
		}
		if r.Planned >= p.CleanupLimit {
			return "cleanup_limit"
		}
		r.Planned++
		if preview {
			continue
		}
		if e := s.current(ctx, t, p, c); e != nil {
			return code(e)
		}
		if outcome := s.deleteOne(ctx, t, p, c, i, *rr, r); outcome != "" {
			return outcome
		}
		r.Cleaned++
	}
	if preview {
		return "cleanup_plan_ready"
	}
	return "cleanup_complete"
}
func (s *Service) deleteOne(ctx context.Context, t string, p Policy, c Connection, i inventory.Item, rr remote.Record, run *Run) string {
	unlock, e := accountlock.Acquire(s.deps.Origin, i.Email)
	if e != nil {
		return "account_busy"
	}
	defer unlock()
	if e = s.deps.Guard(ctx, i); e != nil {
		return "account_guard_blocked"
	}
	guard := func() error {
		if e := s.current(ctx, t, p, c); e != nil {
			return e
		}
		if e := s.deps.Guard(ctx, i); e != nil {
			return e
		}
		// Only the final, successful read-only preflight may create a send intent.
		// An earlier management denial leaves the prior owned item intact.
		next, e := s.transition(i, inventory.Update{State: "deleting", Code: "delete_intent", CleanupOperationID: run.OperationID,
			CleanupConfigVersion: c.Version, CleanupPolicyVersion: p.Revision})
		if e != nil {
			return e
		}
		i = next
		return s.current(ctx, t, p, c)
	}
	e = c.Adapter.Delete(remote.WithBeforeSend(ctx, guard), rr)
	if i.State != "deleting" {
		// A prepared intent may have become durable despite its failed readback.
		// Recovery resolves it before another deletion can be sent.
		if errors.Is(e, inventory.ErrUncertain) || e == nil {
			return "local_commit_pending"
		}
		if targetBlocked(code(e)) || errors.Is(e, ErrRevision) || errors.Is(e, ErrPaused) {
			return code(e)
		}
		return "cleanup_blocked"
	}
	sent := !errors.Is(e, remote.ErrUnsent) && !errors.Is(e, remote.ErrNotOwned)
	if sent {
		run.CleanupDispatched++
	}
	state, reason := "deleted", "cleanup_accepted"
	if e != nil {
		state, reason = "delete_unknown", "delete_result_unknown"
		if errors.Is(e, remote.ErrUnsent) || errors.Is(e, remote.ErrNotOwned) || errors.Is(e, remote.ErrRejected) {
			state, reason = "quarantined", "cleanup_blocked"
		}
		if targetBlocked(code(e)) {
			state, reason = "quarantined", code(e)
		}
	}
	_, saveErr := s.transition(i, inventory.Update{State: state, Code: reason})
	if saveErr != nil {
		if sent {
			run.Pending++
		}
		return "local_commit_pending"
	}
	if e != nil {
		if state == "delete_unknown" {
			run.Pending++
		}
		return reason
	}
	return ""
}
