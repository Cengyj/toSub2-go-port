package replenish

import (
	"context"
	"errors"
	"strings"
	"sync"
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

func requiresListingEvidence(i inventory.Item) bool {
	// Sub2API saved receipts settle delivery. Only the complete current
	// list counts toward policy. Uncertain sends retain their fence.
	return i.Target != "sub2api" || i.State == "dispatching" || i.State == "upload_unknown"
}

// Keep listing visibility separate from delivery proof. Confirmed saves and
// deletion checks still use their original rules, even if groups have changed.
func (records remoteRecordIndex) receiptMatch(item inventory.Item, o Summary) *remote.Record {
	row := records.matchUpload(item, o.IdentitiesRedacted)
	if item.Target == "sub2api" && (item.State == "dispatching" || item.State == "upload_unknown") &&
		(!o.Complete || !freshHealth(o.At, time.Now()) || !confirmsSub2Marker(row, false)) {
		return nil
	}
	return row
}

func (s *Service) reconcile(ctx context.Context, t string, c Connection, items []inventory.Item, o Summary, preview bool, run *Run) (int, error) {
	current, err := s.reviewCurrentReceipts(ctx, t, c, items, o, preview, run)
	if err != nil {
		return current.pending, err
	}
	for n := range items {
		if len(items[n].History) == 0 {
			continue
		}
		for old := range detachedUploads(items[n], t, c.BaseURL) {
			if !requiresListingEvidence(old) {
				continue
			}
			if current.records.byID == nil {
				current.records = indexRemoteRecords(o.Records)
			}
			if current.records.receiptMatch(old, o) == nil {
				current.unlisted = append(current.unlisted, old)
			}
		}
	}
	for _, i := range current.unlisted {
		if !requiresListingEvidence(i) {
			continue
		}
		current.hold(i, nil, o.At, nil)
		if t == "sub2api" && run != nil {
			run.ReceiptChecks = append(run.ReceiptChecks, ReceiptCheck{ID: i.ID, OperationID: i.OperationID, RemoteID: i.RemoteID, Email: i.Email,
				State: "pending", Code: "upload_result_unknown", ObservedAt: o.At})
		}
	}
	return current.pending, nil
}

// Establish visibility independently of health and scope. The current policy
// decides how a visible account contributes; only unlisted saves reserve slots.
func (records remoteRecordIndex) listsUpload(item inventory.Item, identitiesRedacted bool) bool {
	if item.RemoteID == "" || item.Binding == "" {
		return false
	}
	row := records.byID[item.RemoteID]
	if row == nil {
		return false
	}
	if !identitiesRedacted {
		return records.matchUpload(item, false) == row
	}
	boundRow, markerVisible := records.byBinding[item.Binding]
	if row.UnrecognizedNote || row.ProjectMarker != "" || row.Binding != "" && row.Binding != item.Binding || markerVisible && boundRow != row {
		return false
	}
	return true
}

type currentReceipts struct {
	records   remoteRecordIndex
	unlisted  []inventory.Item
	pending   int
	cpaChecks *[]ReceiptCheck
}

// Count the hold at its original decision point. CPA dispatch runs retain
// the evidence that accounted for that count even after the pool changes.
func (c *currentReceipts) hold(i inventory.Item, match *remote.Record, at time.Time, readErr error) {
	c.pending++
	if c.cpaChecks == nil {
		return
	}
	check := ReceiptCheck{ID: i.ID, OperationID: i.OperationID, RemoteID: i.RemoteID, Email: i.Email,
		State: "pending", DeliveryOutcome: "unknown", ObservedAt: at, HTTPStatus: httpStatus(readErr)}
	if match != nil {
		// Record exposes only sanitized adapter codes and public metadata.
		// A file-name collision must not inherit another grant's HTTP status.
		check.RemoteID, check.UpstreamStatus = match.RemoteID, match.UpstreamStatus
		check.ObservationState, check.ObservationReason = match.State, match.Reason
		if !match.ObservedAt.IsZero() {
			check.ObservedAt = match.ObservedAt
		}
		if !freshHealth(match.ObservedAt, time.Now()) {
			check.ObservationState, check.ObservationReason = remote.Stale, "health_observation_stale"
		}
	}
	if i.State == "deleting" || i.State == "delete_unknown" {
		check.Code, check.OperationID = "cpa_delete_verification_pending", i.CleanupOperationID
	} else {
		if match != nil || deliveryOutcome(i.State, i.Code) == "saved" {
			check.DeliveryOutcome = "saved"
		}
		_, seenID := c.records.byID[i.RemoteID]
		_, seenMarker := c.records.byBinding[i.Binding]
		switch {
		case readErr != nil:
			check.Code = "cpa_receipt_evidence_unavailable"
		case match != nil && !match.InScope:
			check.Code = "cpa_saved_outside_current_scope"
		case match != nil && check.ObservationState == remote.Normal && match.QuotaID == "":
			check.Code = "cpa_saved_quota_identity_pending"
		case match != nil:
			check.Code = "cpa_saved_health_pending"
		case check.DeliveryOutcome == "unknown":
			check.Code = "upload_result_unknown"
		case seenID || seenMarker:
			check.Code = "cpa_saved_binding_unconfirmed"
		default:
			check.Code = "cpa_saved_waiting_listing"
		}
	}
	*c.cpaChecks = append(*c.cpaChecks, check)
}

// Apply evidence to current operations. A list refresh can settle an exact
// match or recover a local receipt. Only dispatch admission needs to resolve
// unmatched uploads that might still appear in a subsequent list.
func (s *Service) reviewCurrentReceipts(ctx context.Context, t string, c Connection, items []inventory.Item, o Summary, preview bool, run *Run) (currentReceipts, error) {
	// Policy replenishment projects existing receipts only. Recovery belongs
	// to an explicit inspection or the original operation, never B's admission.
	repairAll := !preview && (run == nil || run.Action == "observe" || run.Action == "cleanup" || run.Action == "auto-cleanup")
	type currentClaim struct {
		ref     *ClaimRef
		advance *AdvanceUpload
	}
	currentOperations := make(map[string]currentClaim)
	if run != nil && !preview {
		for i := range run.Claims {
			claim := &run.Claims[i]
			currentOperations[claim.ID] = currentClaim{ref: claim}
		}
		for i := range run.AdvanceUploads {
			a := &run.AdvanceUploads[i]
			claim := currentOperations[a.ID]
			if a.Source != "account" && claim.ref != nil && claim.ref.OperationID == a.OperationID {
				claim.advance = a
				currentOperations[a.ID] = claim
			}
		}
	}
	var current currentReceipts
	var pendingHealth map[string]string
	if run != nil && (run.Action == "preview" || run.Action == "execute" || run.Action == "automatic" || run.Action == "auto-maintain") {
		// Each fresh observation replaces the previous pending projection.
		run.ReceiptChecks = nil
	}
	if run != nil && t == "cpa" {
		switch run.Action {
		case "cleanup", "auto-cleanup":
			pendingHealth = make(map[string]string)
			run.pendingUploadHealth = pendingHealth
		case "preview", "execute", "automatic", "auto-maintain":
			current.cpaChecks = &run.ReceiptChecks
		}
	}
	for n := range items {
		item := &items[n]
		if !item.RemovalRequestedAt.IsZero() || item.Target != t || item.Instance != c.BaseURL {
			continue
		}
		i := *item
		claim := currentOperations[i.ID]
		owned := claim.ref != nil && i.OperationID != "" && claim.ref.OperationID == i.OperationID
		repair := repairAll || owned
		if repair && (i.State == "dispatching" || i.State == "upload_unknown" || i.State == "deleting" || i.State == "delete_unknown") {
			restored, e := s.repo.RecoverReceipt(ctx, i.ID, i.OperationID)
			if e == nil {
				i = restored
				items[n] = i
			} else if !errors.Is(e, inventory.ErrNotFound) {
				return current, e
			}
		}
		switch i.State {
		case "claimed":
			// The per-target OS lease excludes a live owner. No write intent exists.
			if repair {
				if _, e := s.transition(i, inventory.Update{State: "available", Code: "claim_recovered"}); e != nil {
					return current, e
				}
			}
			continue
		case "refreshing", "refresh_unknown", "refresh_save_pending":
			if repair {
				// The only permitted recovery reads an already protected new generation.
				restored, e := s.repo.RecoverRotation(ctx, i.ID, i.OperationID)
				if e == nil && restored.State == "claimed" {
					if _, e = s.transition(restored, inventory.Update{State: "available", Code: "rotation_recovered"}); e != nil {
						return current, e
					}
				}
			}
			continue
		case "dispatching", "upload_unknown", "accepted", "quota_pending", "deleting", "delete_unknown":
		default:
			continue
		}
		if current.records.byID == nil {
			current.records = indexRemoteRecords(o.Records)
		}
		match := current.records.receiptMatch(i, o)
		_, seenID := current.records.byID[i.RemoteID]
		deleting := i.State == "deleting" || i.State == "delete_unknown"
		if match == nil {
			if !deleting {
				current.unlisted = append(current.unlisted, i)
				continue
			}
			cleanupVersion := i.CleanupConfigVersion
			if cleanupVersion == 0 { // v1 intents predating a separate cleanup generation
				cleanupVersion = i.ConfigVersion
			}
			if !seenID && i.RemoteID != "" && o.Complete && cleanupVersion == c.Version {
				// Eligible-only listings can omit a replaced record whose provider changed.
				// Require single-resource absence proof from the adapter when available.
				if checker, ok := c.Adapter.(interface {
					Absent(context.Context, string) (bool, error)
				}); ok && repair {
					readCtx := inspectionContext(ctx)
					absent, e := checker.Absent(readCtx, i.RemoteID)
					if errors.Is(context.Cause(readCtx), errAutomaticTargetChanged) {
						return current, errAutomaticTargetChanged
					}
					if e != nil {
						current.hold(i, nil, o.At, e)
						return current, e
					}
					if e == nil && absent {
						if _, e = s.transition(i, inventory.Update{State: "deleted", Code: "absence_confirmed"}); e != nil {
							return current, e
						}
						continue
					}
				}
			}
			current.hold(i, nil, o.At, nil)
			continue
		}
		if deleting {
			current.hold(i, match, o.At, nil)
			continue
		}
		if o.IdentitiesRedacted {
			if repair && (i.State == "dispatching" || i.State == "upload_unknown") {
				if _, err := s.transition(i, inventory.Update{State: "accepted", Code: "remote_binding_confirmed", RemoteID: match.RemoteID}); err != nil {
					return current, err
				}
			}
			// Only an unobserved creation can change the counted gap.
			continue
		}
		healthy := match.InScope && match.State == remote.Normal && freshHealth(match.ObservedAt, time.Now())
		if !repair {
			if !healthy || match.QuotaID == "" {
				current.hold(i, match, o.At, nil)
			}
		} else {
			if i.State == "dispatching" || i.State == "upload_unknown" {
				var e error
				i, e = s.transition(i, inventory.Update{State: "accepted", Code: "remote_binding_confirmed", RemoteID: match.RemoteID})
				if e != nil {
					return current, e
				}
				items[n] = i
			}
			if !healthy {
				current.hold(i, match, o.At, nil)
				if pendingHealth != nil {
					pendingHealth[i.ID] = i.OperationID
				}
				continue
			}
			state, reason := "verified", "remote_verified"
			if _, ok := effective(match, time.Now()); !ok || match.QuotaID == "" {
				state, reason = "quota_pending", "remote_quota_pending"
			}
			if i.State != state {
				confirmed, e := s.transition(i, inventory.Update{State: state, Code: reason, RemoteID: match.RemoteID})
				if e != nil {
					return current, e
				}
				// This round's successful health transition is the only
				// reason to update a previously accepted reservation. A
				// later dispatch or an unrelated run must not rewrite it.
				if a := claim.advance; owned && a != nil && a.Outcome == "saved" && a.Code != "local_commit_pending" &&
					a.RemoteID == confirmed.RemoteID && run.matchesAttempt(*claim.ref, confirmed.UploadAttempt(i.OperationID).Result) {
					a.State, a.Code = confirmed.State, confirmed.Code
				}
			}
		}
	}
	return current, nil
}
func (s *Service) dispatch(ctx context.Context, t string, p Policy, c Connection, o Summary, r *Run, i inventory.Item, result *UploadResult) string {
	reservations := len(r.AdvanceUploads)
	defer func() {
		if len(r.AdvanceUploads) > reservations {
			finish, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s.advanceResult(finish, r, &r.AdvanceUploads[reservations])
		}
	}()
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
		if !errors.Is(e, accountlock.ErrBusy) {
			return mark("available", "local_commit_pending")
		}
		return mark("available", "account_busy")
	}
	defer unlock()
	validate := func() error {
		if e := s.current(ctx, r, c); e != nil {
			return e
		}
		now, e := s.repo.Get(ctx, i.ID)
		if e != nil {
			return e
		}
		if now.Generation != i.Generation || now.OperationID != i.OperationID || now.State != i.State {
			return inventory.ErrConflict
		}
		if err := s.deps.Guard(ctx, now); err != nil {
			return errors.Join(errAccountGuardBlocked, err)
		}
		return nil
	}
	blocked := func(err error) string {
		return mark("available", code(err))
	}
	if e := validate(); e != nil {
		return blocked(e)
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
			return mark("available", "identity_conflict")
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
			return blocked(e)
		}
		// Recheck admission after the refresh intent is durable. The repository
		// holds the item's lease through the response and its local settlement.
		var admission error
		i, e = s.repo.Refresh(ctx, i.ID, i.OperationID, func(refreshing inventory.Item) (protocol.TokenSet, error) {
			if err := s.deps.Guard(ctx, refreshing); err != nil {
				return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, err)
			}
			if admission = s.current(ctx, r, c); admission != nil {
				return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, admission)
			}
			return s.deps.Refresh(ctx, refreshing, account)
		})
		if i.State == "quarantined" {
			return "refresh_identity_conflict"
		}
		if e != nil {
			if i.State == "refresh_save_pending" {
				return "refresh_save_pending"
			}
			return "local_commit_pending"
		}
		if i.State != "claimed" {
			if admission != nil {
				return code(admission)
			}
			return i.Code
		}
		if e = s.current(ctx, r, c); e != nil {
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
	create := c.Adapter.Create
	if r.Action == "manual-upload" {
		if writer, ok := c.Adapter.(manualCreator); ok {
			create = writer.CreateManual
		}
	}
	d, e := c.Adapter.Prepare(account, i.OperationID)
	if e != nil {
		return mark("available", "incompatible_material")
	}
	if !strings.EqualFold(d.Email, i.Email) || d.UserID != i.UserID || d.AccountID != i.Workspace {
		return mark("quarantined", "dispatch_identity_mismatch")
	}
	checkCtx := inspectionContext(ctx)
	probeAdmission := validate
	if t == "cpa" && r.Action == "manual-upload" {
		d.PreviousUploads = make(map[string]string)
		for ref := range i.TargetUses(t, c.BaseURL, false) {
			if ref.RemoteID == d.RemoteID && ref.Digest != "" && ref.Binding != "" && ref.OperationID != i.OperationID {
				d.PreviousUploads[ref.Binding] = ref.Digest
			}
		}
		if checker, ok := c.Adapter.(interface {
			CheckManualUpload(context.Context, remote.Dispatch) error
		}); ok {
			// The quality gate calls admission before queuing a probe and again
			// while it runs. Read this filename once for the probe. CreateManual
			// independently rechecks it before writing, including with probes off.
			checkFilename := sync.OnceValue(func() error { return checker.CheckManualUpload(checkCtx, d) })
			probeAdmission = func() error {
				if err := validate(); err != nil {
					return err
				}
				return checkFilename()
			}
		}
	}
	var qualityRecordError error
	qualityGuard, e := s.deps.Quality(checkCtx, i, account, probeAdmission, func(reason string) error {
		_, err := s.transition(i, inventory.Update{State: i.State, Code: reason})
		qualityRecordError = err
		return err
	})
	if e != nil {
		// A probe can finish after cancellation or a maintenance drain. That
		// admission failure is not evidence that the credential failed quality.
		if admission := s.current(ctx, r, c); admission != nil {
			return mark("available", code(admission))
		}
		if qualityRecordError != nil {
			return mark("available", "local_commit_pending")
		}
		if errors.Is(e, remote.ErrUnsent) {
			r.HTTPStatus = httpStatus(e)
			if result != nil {
				result.HTTPStatus = r.HTTPStatus
			}
			return mark("available", code(e))
		}
		switch reason := code(e); reason {
		case qualityProbePaymentRequired:
			return mark("paused", reason)
		case "quality_settings_unavailable", "revision_changed":
			return mark("available", reason)
		}
		return mark("available", "quality_gate_blocked")
	}
	if qualityGuard == nil {
		return mark("available", "quality_settings_unavailable")
	}
	if e = validate(); e != nil {
		return blocked(e)
	}
	condition := s.newDeliveryCondition(ctx, t, p, c, r, o)
	if r.Action != "manual-upload" {
		checkCtx = r.observationContext(checkCtx, p)
		checkCtx = remote.WithObservationCheck(checkCtx, condition.check)
	}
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
		if r.Action != "manual-upload" {
			if p.AdvanceEnabled && !condition.checked {
				return remote.ErrIncomplete
			}
			// The candidate snapshot predates the claim and quality checks.
			if err := s.recheckLocalUpload(ctx, d, true); err != nil {
				return err
			}
		}
		if condition.advance != nil {
			if err := s.reserveAdvance(ctx, t, c, p, condition.advance, i, r); err != nil {
				return err
			}
			result = &r.AdvanceUploads[len(r.AdvanceUploads)-1].UploadResult
		}

		next, err := s.transition(i, inventory.Update{State: "dispatching", Code: "upload_intent", Digest: d.Digest, RemoteID: d.RemoteID, Binding: d.Binding})
		if err != nil {
			return err
		}
		i = next
		// Policy may be disabled while the durable intent is being committed.
		if err := s.current(ctx, r, c); err != nil {
			return err
		}
		if err := qualityGuard(); err != nil {
			if reason := code(err); reason == "quality_settings_unavailable" {
				return conditionUnavailable(reason)
			}
			return err
		}
		return condition.beforeSend(p, r, i.ExpiresAt)
	}), d)
	e = preflightError(checkCtx, e)
	r.HTTPStatus = httpStatus(e)
	if result != nil {
		result.HTTPStatus = r.HTTPStatus
	}
	if errors.Is(e, remote.ErrUnsent) || errors.Is(e, remote.ErrConflict) {
		if result != nil {
			result.Code = code(e)
		}
		if errors.Is(e, ErrGapClosed) {
			return mark("available", "gap_rechecked")
		}
		var expired conditionUnavailable
		if i.State == "dispatching" && errors.Is(e, remote.ErrUnsent) && errors.As(e, &expired) {
			// Only the transport's definite no-send releases a durable
			// intent. The parent retains the reason for the lost evidence.
			if reason := mark("available", "upload_unsent"); reason != "upload_unsent" {
				return reason
			}
			return string(expired)
		}
		return mark("available", code(e))
	}
	r.Dispatched++
	preserveResponse := func(settlement, outcome, reason, remoteID string) string {
		if settlement == "local_commit_pending" && r.Action != "manual-upload" {
			s.recordUnsettledDelivery(r, i, UploadResult{ID: i.ID, OperationID: i.OperationID,
				State: "unconfirmed", Outcome: outcome, Code: reason, RemoteID: remoteID, HTTPStatus: r.HTTPStatus})
		}
		return settlement
	}
	if e != nil {
		reason := code(e)
		if managementRefused(reason) || errors.Is(e, remote.ErrRejected) {
			if result != nil {
				result.Outcome, result.Code = "rejected", reason
			}
			return preserveResponse(mark("available", reason), "rejected", reason, "")
		}
		if result != nil {
			result.Outcome, result.Code = "unknown", "upload_result_unknown"
		}
		if r.Action != "manual-upload" {
			// Refresh can change the material generation after the original
			// claim. Bind the readback to the generation actually sent.
			claim := &r.Claims[len(r.Claims)-1]
			claim.Generation = i.Generation
			r.UploadReadback = &UploadReadback{ClaimRef: *claim, Code: "interrupted_check_receipts"}
		}
		r.Pending++
		return preserveResponse(mark("upload_unknown", "upload_result_unknown"), "unknown", "upload_result_unknown", "")
	}
	r.Accepted++
	r.Pending++
	if result != nil {
		result.Outcome, result.Code, result.RemoteID = "saved", "remote_accepted", id
	}
	saved, e := s.transition(i, inventory.Update{State: "accepted", Code: "remote_accepted", RemoteID: id})
	if e != nil {
		return preserveResponse("local_commit_pending", "saved", "remote_accepted", id)
	}
	if r.Action != "manual-upload" {
		r.savedThisRound = append(r.savedThisRound, saved)
		r.recordQuotaBaseline(condition.quota)
		// A refused request cannot start cooldown on a repaired connection.
		if err := s.ensureDispatchTime(context.WithoutCancel(ctx), t, saved.UploadedAt, nil); err != nil {
			// A known receipt with an unconfirmed cooldown remains recoverable
			// under its original ID. Do not publish it as a finished failure.
			return preserveResponse("local_commit_pending", "saved", "remote_accepted", id)
		}
	}
	return ""
}

var ErrGapClosed = errors.New("远端最新观察已不具备已确认的缺口")
var errAccountGuardBlocked = errors.New("本账号保护检查未通过")
var errTotalLimit = errors.New("已达到目标总量上限")
var errSameQuotaReading = errors.New("已保存，等待新额度读数")

// Loss of evidence is different from a measured recovery of the gap.
type conditionUnavailable string

func (e conditionUnavailable) Error() string { return string(e) }
