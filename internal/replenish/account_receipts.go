package replenish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/privatefile"
)

type storedAccountDelivery struct {
	Schema   int             `json:"schema"`
	Delivery AccountDelivery `json:"delivery"`
}

func (s *Service) accountDeliveryDir(target string) string {
	return filepath.Join(s.root, target, "account-deliveries")
}

func (s *Service) accountDeliveryPath(target, id string) string {
	return filepath.Join(s.accountDeliveryDir(target), id+".json")
}

func validAccountDelivery(d AccountDelivery) bool {
	if !validTarget(d.Target) || !ValidID(d.OperationID) || !ValidID(d.ParentOperationID) || d.PolicyRevision < 0 || d.ConfigRevision == "" || d.SourceID == "" || d.AccountID == "" || d.JobID == "" ||
		d.Instance == "" || d.Email == "" || d.UserID == "" || d.WorkspaceID == "" || !inventory.ValidProjectMarker(d.Marker) {
		return false
	}
	if !validJournalDigest(d.Digest) {
		return false
	}
	switch d.Outcome {
	case "saved":
		if d.RemoteID == "" || d.UploadedAt.IsZero() {
			return false
		}
	case "dispatching", "unknown", "rejected", "not_sent":
		if !d.UploadedAt.IsZero() {
			return false
		}
	default:
		return false
	}
	if d.ConfirmedAt.IsZero() != (d.ConfirmedRemoteID == "") {
		return false
	}
	if !d.ConfirmedAt.IsZero() && (d.Outcome != "unknown" && d.Outcome != "dispatching" || d.RemoteID != "" && d.RemoteID != d.ConfirmedRemoteID) {
		return false
	}
	return d.Code != ""
}

func normalizedAccountDelivery(d AccountDelivery) AccountDelivery {
	d.UploadedAt = d.UploadedAt.Round(0).UTC()
	d.ConfirmedAt = d.ConfirmedAt.Round(0).UTC()
	return d
}

func sameAccountDeliveryOwner(a, b AccountDelivery) bool {
	return a.SourceID == b.SourceID && a.AccountID == b.AccountID && a.JobID == b.JobID && a.OperationID == b.OperationID &&
		a.ParentOperationID == b.ParentOperationID && a.PolicyRevision == b.PolicyRevision && a.ConfigRevision == b.ConfigRevision &&
		a.Target == b.Target && a.Instance == b.Instance && a.Marker == b.Marker
}

func sameAccountDeliveryIdentity(a, b AccountDelivery) bool {
	return sameAccountDeliveryOwner(a, b) && a.Digest == b.Digest &&
		a.Email == b.Email && a.UserID == b.UserID && a.WorkspaceID == b.WorkspaceID && (a.RemoteID == "" || a.RemoteID == b.RemoteID)
}

// The caller owns the target run lease. A known original response is immutable;
// readback adds separate proof and never relabels the original unknown result.
func (s *Service) saveAccountDelivery(ctx context.Context, d AccountDelivery) error {
	d = normalizedAccountDelivery(d)
	if !validAccountDelivery(d) {
		return ErrStorage
	}
	previous, err := s.readAccountDelivery(ctx, d.Target, d.OperationID)
	if err == nil {
		if previous == d {
			if err := privatefile.SyncDirectory(s.accountDeliveryDir(d.Target)); err != nil {
				return journalFailure(ErrStorage, err)
			}
			return nil
		}
		if !sameAccountDeliveryIdentity(previous, d) {
			return ErrStorage
		}
		switch previous.Outcome {
		case "dispatching":
			// A confirmed readback cannot be erased by a late local response.
			if !previous.ConfirmedAt.IsZero() && (d.Outcome != previous.Outcome || d.ConfirmedAt != previous.ConfirmedAt || d.ConfirmedRemoteID != previous.ConfirmedRemoteID) {
				return ErrStorage
			}
		case "not_sent":
			if previous.Code != "not_attempted" || !previous.ConfirmedAt.IsZero() || d.Outcome != "dispatching" && d.Outcome != "not_sent" {
				return ErrStorage
			}
		case "unknown":
			beforeProof, afterProof := previous, d
			beforeProof.ConfirmedAt, afterProof.ConfirmedAt = time.Time{}, time.Time{}
			beforeProof.ConfirmedRemoteID, afterProof.ConfirmedRemoteID = "", ""
			if beforeProof != afterProof || !previous.ConfirmedAt.IsZero() && (d.ConfirmedAt != previous.ConfirmedAt || d.ConfirmedRemoteID != previous.ConfirmedRemoteID) {
				return ErrStorage
			}
		default:
			return ErrStorage
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return commit(ctx, s.accountDeliveryPath(d.Target, d.OperationID), storedAccountDelivery{1, d})
}

func (s *Service) readAccountDelivery(ctx context.Context, target, id string) (AccountDelivery, error) {
	if err := ctx.Err(); err != nil {
		return AccountDelivery{}, err
	}
	if !validTarget(target) || !ValidID(id) {
		return AccountDelivery{}, ErrStorage
	}
	var record storedAccountDelivery
	if err := read(s.accountDeliveryPath(target, id), &record); err != nil {
		return AccountDelivery{}, err
	}
	d := normalizedAccountDelivery(record.Delivery)
	if record.Schema != 1 || d.Target != target || d.OperationID != id || !validAccountDelivery(d) {
		return AccountDelivery{}, ErrStorage
	}
	return d, nil
}

func (s *Service) listAccountDeliveries(ctx context.Context, target, instance string) ([]AccountDelivery, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if instance == "" {
		return nil, ErrStorage
	}
	var records []AccountDelivery
	err := s.visitAccountDeliveries(ctx, target, func(d AccountDelivery) error {
		if d.Instance == instance {
			records = append(records, d)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return records, nil
}

func (s *Service) visitAccountDeliveries(ctx context.Context, target string, visit func(AccountDelivery) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validTarget(target) {
		return ErrStorage
	}
	entries, err := os.ReadDir(s.accountDeliveryDir(target))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return ErrStorage
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue // Atomic-write temporary files are not committed receipts.
		}
		d, err := s.readAccountDelivery(ctx, target, id)
		if err != nil {
			return err
		}
		if err := visit(d); err != nil {
			return err
		}
	}
	return nil
}

func accountDeliveryOutcome(d AccountDelivery) string {
	if d.Outcome == "saved" || !d.ConfirmedAt.IsZero() && d.ConfirmedRemoteID != "" {
		return "saved"
	}
	if d.Outcome == "dispatching" || d.Outcome == "unknown" {
		return "unknown"
	}
	return d.Outcome
}

func accountDeliveryClock(d AccountDelivery) (string, time.Time) {
	if d.Outcome == "saved" {
		return d.RemoteID, d.UploadedAt
	}
	if !d.ConfirmedAt.IsZero() {
		return d.ConfirmedRemoteID, d.ConfirmedAt
	}
	return "", time.Time{}
}

func accountDeliveryIdentity(d AccountDelivery, row *remote.Record) bool {
	return strings.EqualFold(d.Email, row.Email) && d.UserID == row.UserID && d.WorkspaceID == row.AccountID
}

func (d *AccountDelivery) effectiveRemoteID() string {
	if d.ConfirmedRemoteID != "" {
		return d.ConfirmedRemoteID
	}
	return d.RemoteID
}

// UnblockedSub2Cleanup only rules out conflicting account upload evidence.
// The caller still needs a fresh remote identity and independent proofs of
// local account and inventory absence. No historical upload grants deletion.
func (s *Service) UnblockedSub2Cleanup(ctx context.Context, instance string, candidates []inventory.Sub2CleanupIdentity) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if instance == "" {
		return nil, ErrPolicy
	}
	allowed := make(map[string]bool, len(candidates))
	if len(candidates) == 0 {
		return allowed, nil
	}
	// A transfer reserves the account's mailbox. The remote import can
	// also match a workspace member whose mailbox changed before the reply.
	type member struct{ user, workspace string }
	byID := make(map[string]inventory.Sub2CleanupIdentity, len(candidates))
	members := make(map[member]bool, len(candidates))
	mailboxes := make(map[string]bool, len(candidates))
	markers := make(map[string]string)
	for _, raw := range candidates {
		c, valid := raw.Normalized()
		id := c.RemoteID
		if _, duplicate := byID[id]; duplicate || !valid {
			byID[id] = inventory.Sub2CleanupIdentity{}
			delete(allowed, id)
			continue
		}
		allowed[id] = true
		byID[id] = c
		members[member{c.UserID, c.Workspace}] = true
		mailboxes[c.Email] = true
		if c.ProjectMarker != "" {
			if prior, exists := markers[c.ProjectMarker]; exists {
				delete(allowed, id)
				delete(allowed, prior)
			}
			markers[c.ProjectMarker] = id
		}
	}
	// Both journals can veto a candidate. An unrelated upload at the same
	// target cannot stop a different mailbox and member from proceeding.
	mailbox := func(d *AccountDelivery) string { return strings.ToLower(strings.TrimSpace(d.Email)) }
	relevant := func(d *AccountDelivery) bool {
		return markers[d.Marker] != "" || d.Instance == instance && (allowed[d.effectiveRemoteID()] ||
			members[member{d.UserID, d.WorkspaceID}] || mailboxes[mailbox(d)])
	}
	delivery := make(map[string]AccountDelivery)
	err := s.visitAccountDeliveries(ctx, "sub2api", func(d AccountDelivery) error {
		if d.Instance != instance {
			delete(allowed, markers[d.Marker])
		} else if relevant(&d) {
			delivery[d.OperationID] = d
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(delivery) > 0 {
		if err := confirmReceiptDirectory(s.accountDeliveryDir("sub2api")); err != nil {
			return nil, err
		}
	}
	parents, err := s.sub2CleanupParents(ctx, "sub2api", relevant)
	if err != nil {
		return nil, err
	}
	if len(markers) != 0 {
		if err := s.excludeForeignProjectMarkers(ctx, instance, markers, allowed); err != nil {
			return nil, err
		}
	}
	// A visible project marker may have at most one issuer. A manual
	// proof can predate the assignment of the remote ID.
	type issuer struct{ source, owner, operation string }
	issuers := make(map[string]issuer)
	check := func(id, marker, email, user, workspace string, issued issuer) {
		if live := markers[marker]; live != "" {
			if _, duplicate := issuers[marker]; duplicate {
				delete(allowed, live)
			}
			issuers[marker] = issued
			if id != "" && id != live {
				// A moved marker contradicts both the original ID and
				// the row currently advertising it.
				delete(allowed, id)
				delete(allowed, live)
				return
			}
			id = live
		}
		if c, ok := byID[id]; ok && (!c.Observed.Compatible(marker, id) || c.Binding != "" || c.ProjectMarker != "" && c.ProjectMarker != marker ||
			!strings.EqualFold(c.Email, email) || c.UserID != user || c.Workspace != workspace) {
			delete(allowed, id)
		}
	}
	manual, err := s.repo.ProjectUploads(ctx, "sub2api", instance)
	if err != nil {
		return nil, err
	}
	for _, proof := range manual {
		check(proof.RemoteID, proof.Marker, proof.Email, proof.UserID, proof.AccountID,
			issuer{"manual", proof.TargetKey + "/" + proof.RemoteID, proof.Marker})
	}
	veto := func(d *AccountDelivery) {
		delete(allowed, d.effectiveRemoteID())
		delete(allowed, markers[d.Marker])
		delete(members, member{d.UserID, d.WorkspaceID})
		delete(mailboxes, mailbox(d))
	}
	for i := range parents {
		p := &parents[i]
		d := &p.delivery
		if d.Instance != instance {
			delete(allowed, markers[d.Marker])
			continue
		}
		original, ok := delivery[d.OperationID]
		delete(delivery, d.OperationID)
		switch {
		case !ok && p.settled && d.Outcome == "not_sent":
			// A preparation can legitimately stop before publishing an
			// independent intent. It still cannot own a visible marker.
			delete(allowed, markers[d.Marker])
		case !ok || !p.settled || original != *d:
			veto(d)
			if ok {
				veto(&original)
			}
		case accountDeliveryOutcome(*d) == "saved":
			check(d.effectiveRemoteID(), d.Marker, d.Email, d.UserID, d.WorkspaceID,
				issuer{"account", d.ParentOperationID, d.OperationID})
		default:
			delete(allowed, markers[d.Marker])
		}
	}
	for _, missingParent := range delivery {
		veto(&missingParent)
	}
	for _, c := range byID {
		if !mailboxes[c.Email] || !members[member{c.UserID, c.Workspace}] {
			delete(allowed, c.RemoteID)
		}
		if c.ProjectMarker != "" && allowed[c.RemoteID] {
			ref := issuers[c.ProjectMarker]
			if !c.CheckIssuer(ref.source, ref.owner, ref.operation) {
				delete(allowed, c.RemoteID)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return allowed, nil
}

func accountDeliveryResult(d AccountDelivery) UploadResult {
	r := UploadResult{ID: d.SourceID, OperationID: d.OperationID, RemoteID: d.RemoteID, Outcome: d.Outcome, Code: d.Code, HTTPStatus: d.HTTPStatus}
	switch accountDeliveryOutcome(d) {
	case "saved":
		r.State, r.RemoteID = "accepted", d.effectiveRemoteID()
	case "unknown":
		r.State, r.Outcome = "upload_unknown", "unknown"
		if d.Outcome == "dispatching" {
			r.Code = "interrupted_check_receipts"
		}
	case "rejected":
		r.State = "upload_failed"
	default:
		r.State = "not_attempted"
	}
	return r
}

// A reservation is another view of its original account delivery. Live
// settlement uses the reply already in hand, including before the separate
// account journal has been updated. Recovery uses the same projection.
func (row *AdvanceUpload) matchesAccountDelivery(r *Run, d AccountDelivery) bool {
	if row.Source != "account" || row.OperationID != d.OperationID || row.ID != d.SourceID ||
		row.AccountID != d.AccountID || row.JobID != d.JobID || row.Email != d.Email ||
		r.OperationID != d.ParentOperationID || r.Target != d.Target ||
		r.PolicyRevision != d.PolicyRevision || r.ConfigRevision != d.ConfigRevision {
		return false
	}
	// A positive readback belongs to this delivery and destination. The
	// advance may still be awaiting that projection when the independent
	// delivery journal was committed first.
	if row.VerificationCode == "remote_binding_confirmed" &&
		(d.ConfirmedAt.IsZero() || d.ConfirmedRemoteID == "" || row.RemoteID != d.ConfirmedRemoteID) {
		return false
	}
	if row.Outcome == "saved" || row.Outcome == "rejected" {
		return row.Outcome == d.Outcome && row.RemoteID == d.RemoteID && row.HTTPStatus == d.HTTPStatus &&
			(row.Code == d.Code || row.Code == "local_commit_pending")
	}
	return true
}

func (row *AdvanceUpload) projectAccountDelivery(r *Run, d AccountDelivery) bool {
	if !row.matchesAccountDelivery(r, d) {
		return false
	}
	row.UploadResult = accountDeliveryResult(d)
	if !d.ConfirmedAt.IsZero() {
		row.VerificationCode = "remote_binding_confirmed"
	}
	return true
}

func (r *Run) syncAccountAdvance(d AccountDelivery) error {
	for n := range r.AdvanceUploads {
		row := &r.AdvanceUploads[n]
		if row.Source == "account" && row.OperationID == d.OperationID && !row.projectAccountDelivery(r, d) {
			return ErrStorage
		}
	}
	return nil
}

func (v advanceListing) markerKey(marker string) string {
	if v.markers != nil {
		return projectMarkerDigest(marker)
	}
	return marker
}

func (v advanceListing) accountMarkers() (map[string]*remote.Record, error) {
	byMarker := make(map[string]*remote.Record)
	for n := range v.summary.Records {
		row := &v.summary.Records[n]
		key := v.markerKey(row.ProjectMarker)
		if digest, exists := v.markers[row.RemoteID]; exists {
			if key != "" && key != digest {
				return nil, errAdvanceState
			}
			key = digest
		}
		if key == "" {
			continue
		}
		if _, exists := byMarker[key]; exists {
			byMarker[key] = nil
		} else {
			byMarker[key] = row
		}
	}
	return byMarker, nil
}

// Merge only confirmed account upload clocks. The receipt is not a substitute
// for a current unique remote row or current grant identity evidence.
func (p projectReceipts) accountAdvanceClocks(target string, v advanceListing, add func(advanceClock)) error {
	rows := p.accounts
	if len(rows) == 0 || len(v.summary.Records) == 0 {
		return nil
	}
	byMarker, err := v.accountMarkers()
	if err != nil {
		return err
	}
	operations := make(map[string]string, len(rows))
	for _, receipt := range rows {
		if prior, found := operations[receipt.Marker]; found && prior != receipt.OperationID {
			operations[receipt.Marker] = ""
		} else {
			operations[receipt.Marker] = receipt.OperationID
		}
	}
	// A current project marker must not also name an independent legacy
	// upload, even when all-project filtering is disabled.
	for _, proof := range p.manual {
		if _, found := operations[proof.Marker]; found {
			operations[proof.Marker] = ""
		}
	}
	for _, receipt := range rows {
		id, uploaded := accountDeliveryClock(receipt)
		if uploaded.IsZero() || uploaded.After(v.now) || operations[receipt.Marker] != receipt.OperationID {
			continue
		}
		row, visible := byMarker[v.markerKey(receipt.Marker)]
		if target == "sub2api" && v.summary.IdentitiesRedacted && !visible && id != "" {
			// A restricted response may omit the note. A different or
			// invalid note in the live or cached listing forbids fallback.
			row = v.index.byID[id]
			if _, marked := v.markers[id]; marked || row != nil && row.ProjectMarker != "" {
				continue
			}
		}
		if row == nil || v.index.byID[row.RemoteID] != row || row.Binding != "" || row.UnrecognizedNote ||
			!v.summary.IdentitiesRedacted && !accountDeliveryIdentity(receipt, row) {
			continue
		}
		if row.RemoteID != id {
			// A list-only CPA clock needs the exact file reference,
			// marker and current WHAM identity. Never promote it to a
			// project binding or a cleanup/confirmation proof.
			if target != "cpa" || v.summary.IdentitiesRedacted || id != authmaterial.EmailFilename(receipt.Email) ||
				row.RemoteID != remote.CPAFileReference(id) || row.ProjectMarker != "" {
				continue
			}
			if _, duplicate := v.index.byID[id]; duplicate {
				continue
			}
		}
		add(advanceClock{row, id, receipt.Email, uploaded})
	}
	return nil
}

func (s *Service) reserveAccountAdvance(ctx context.Context, target string, c Connection, p Policy, plan *advancePlan, delivery AccountDelivery, run *Run) error {
	if plan == nil || plan.source.Key == "" || plan.state.Batch == nil || delivery.Target != target || delivery.Instance != c.BaseURL ||
		run == nil || delivery.ParentOperationID != run.OperationID || delivery.PolicyRevision != run.PolicyRevision || delivery.ConfigRevision != c.Revision || run.ConfigRevision != c.Revision ||
		delivery.Outcome != "not_sent" || delivery.Code != "not_attempted" {
		return errAdvanceState
	}
	// The local preparation receipt precedes its reservation. A crash before
	// the later dispatching intent therefore proves that no send was admitted.
	if err := s.saveAccountDelivery(ctx, delivery); err != nil {
		return errAdvanceState
	}
	batch := plan.state.Batch
	if batch.ID == "" {
		batch.ID = newID()
	}
	reserved := false
	for _, attempt := range batch.Attempts {
		if attempt.AccountOperationID == delivery.OperationID {
			if attempt.SourceKey != plan.source.Key {
				return errAdvanceState
			}
			reserved = true
		}
	}
	if !reserved {
		batch.Attempts = append(batch.Attempts, advanceClaim{SourceKey: plan.source.Key, AccountOperationID: delivery.OperationID})
	}
	plan.state.Schema = 2
	batch.Limit = p.advanceLimit()
	if err := commit(ctx, s.advancePath(target, c), plan.state); err != nil {
		return errAdvanceState
	}
	snapshot := batch.AdvanceBatch
	run.AdvanceBatch = &snapshot
	for _, upload := range run.AdvanceUploads {
		if upload.Source == "account" && upload.OperationID == delivery.OperationID {
			return commit(ctx, s.runPath(target, run.OperationID), run)
		}
	}
	run.AdvanceUploads = append(run.AdvanceUploads, AdvanceUpload{UploadResult: accountDeliveryResult(delivery), Source: "account",
		AccountID: delivery.AccountID, JobID: delivery.JobID, Email: delivery.Email, SourceRemoteID: plan.source.RemoteID})
	return commit(ctx, s.runPath(target, run.OperationID), run)
}
