package inventory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

type alias struct {
	Schema int    `json:"schema"`
	ID     string `json:"id"`
}

func (r *Repository) readBatch(ctx context.Context, id string) (batchRecord, error) {
	if !operationPattern.MatchString(id) {
		return batchRecord{}, ErrInvalid
	}
	var saved batchRecord
	_, err := r.readRecord(ctx, r.batchPath(id), &saved)
	if err != nil {
		return batchRecord{}, err
	}
	if (saved.Schema != 1 && saved.Schema != 2) || saved.Batch.ID != id || !validID(saved.Hash) || len(saved.Batch.Results) == 0 || len(saved.Batch.Results) > MaxItems {
		return batchRecord{}, ErrUnavailable
	}
	var previous ImportResult
	for n := range saved.Batch.Results {
		result := &saved.Batch.Results[n]
		// Older versions used the same receipt code for lease contention
		// and conflicting aliases. Only the former may be retried.
		if result.Status == "conflict" && result.Code == "CONCURRENT_OPERATION" {
			result.Status = "save_pending"
		}
		if !result.validAfter(previous) {
			return batchRecord{}, ErrUnavailable
		}
		previous = *result
	}
	return saved, nil
}

// Every file contributes either one file-level rejection at ordinal zero
// or a nonempty sequence starting at one. Never project missing/duplicated
// positions or an unconfirmed result code as a successful receipt.
func (x ImportResult) validAfter(prev ImportResult) bool {
	if x.FileIndex > MaxFiles || x.Code == "" || x.ID != "" && !validID(x.ID) {
		return false
	}
	switch x.FileIndex {
	case prev.FileIndex + 1:
		if x.ItemIndex == 0 {
			return x.Status == "rejected"
		}
		if x.ItemIndex != 1 {
			return false
		}
	case prev.FileIndex:
		if prev.ItemIndex == 0 || x.ItemIndex != prev.ItemIndex+1 {
			return false
		}
	default:
		return false
	}
	switch x.Status {
	case "saved":
		return x.ID != "" && importSaved(x.Code)
	case "duplicate":
		return x.ID != "" && (x.Code == "DUPLICATE_GRANT" || x.Code == "REMOVED_GRANT_RETAINED")
	case "save_pending":
		return x.ID != ""
	case "conflict", "rejected":
		return true
	}
	return false
}

func importSaved(code string) bool {
	switch code {
	case "SAVED_AVAILABLE", "SAVED_PENDING_ACTIVATION", "LOCAL_MATERIAL_RESTORED", "LOCAL_GRANT_REPLACED", "refresh_rejected", "LEGACY_UPLOAD_INTENT", "LEGACY_UPLOAD_SAVED":
		return true
	}
	return false
}

func (r *Repository) Batch(ctx context.Context, id string) (Batch, error) {
	saved, err := r.readBatch(ctx, id)
	if err != nil {
		return Batch{}, err
	}
	if err := r.confirmBatch(id); err != nil {
		return Batch{}, err
	}
	// A crash between the per-item commit and publishing the final batch
	// receipt is recoverable by the item's batch and ordinal. No decryption.
	for k, x := range saved.Batch.Results {
		if x.Status != "save_pending" || !validID(x.ID) {
			continue
		}
		rec, err := r.load(ctx, x.ID)
		if err == nil {
			if recovered, ok := r.settledImport(rec.Item, saved, x); ok {
				saved.Batch.Results[k] = recovered
			}
		}
	}
	saved.Batch.Status = batchStatus(saved.Batch.Results)
	return saved.Batch, nil
}

// A reply may be lost between rename and directory synchronization. A
// visible receipt alone is insufficient for both readback and exact replay.
func (r *Repository) confirmBatch(id string) error {
	if err := r.syncDirectory(filepath.Dir(r.batchPath(id))); err != nil {
		return ErrUncertain
	}
	return nil
}

func (e Event) importReservation() bool {
	return e.State == "save_pending" && (e.Code == "IMPORT_RESERVED" || e.Code == "LOCAL_RESTORE_PENDING" || e.Code == "LOCAL_REPLACEMENT_PENDING" ||
		e.Code == "LEGACY_UPLOAD_INTENT" || e.Code == "LEGACY_UPLOAD_SAVED")
}

// Match the ordinal as well as the batch: two copies in one file have
// distinct results. A subsequent removal fences every unfinished ordinal.
func (r *Repository) settledImport(i Item, saved batchRecord, x ImportResult) (ImportResult, bool) {
	batch := saved.Batch.ID
	current := i.BatchID == batch && i.FileIndex == x.FileIndex && i.ItemIndex == x.ItemIndex
	end := len(i.History)
	for n, e := range slices.Backward(i.History) {
		if !e.importReservation() {
			continue
		}
		tagMatches := e.BatchID == batch && e.FileIndex == x.FileIndex && e.ItemIndex == x.ItemIndex
		if !tagMatches && !(end == len(i.History) && e.BatchID == "" && current) {
			end = n
			continue
		}
		for _, e := range i.History[n+1 : end] {
			switch {
			case importSaved(e.Code):
				x.Status, x.Code = "saved", e.Code
			case e.Code == "LOCAL_REMOVAL_PENDING" || e.Code == "LOCAL_REMOVED":
				x.Status, x.Code = "rejected", e.Code
				if e.Code == "LOCAL_REMOVAL_PENDING" {
					continue // The completion may also be present in this reservation.
				}
			default:
				continue
			}
			break
		}
		break
	}
	if x.Status == "save_pending" && !i.RemovedAt.IsZero() && saved.RestoreRevision[i.ID] != i.Revision {
		// Schema 1 had no restore snapshot. Its unknown rows cannot authorize
		// resurrection. A published reservation above can still be settled.
		x.Status, x.Code = "rejected", "LOCAL_REMOVED"
	}
	if x.Status != "save_pending" {
		if r.syncDirectory(filepath.Dir(r.itemPath(i.ID))) != nil {
			x.Status, x.Code = "save_pending", "COMMIT_UNCERTAIN"
		}
		return x, true
	}
	return x, false
}

func (b Batch) pending() bool {
	return slices.ContainsFunc(b.Results, func(x ImportResult) bool { return x.Status == "save_pending" })
}

func batchStatus(xs []ImportResult) string {
	var good, bad, pending int
	for _, x := range xs {
		switch x.Status {
		case "saved", "duplicate":
			good++
		case "save_pending":
			pending++
		default:
			bad++
		}
	}
	switch {
	case good == len(xs):
		return "complete"
	case bad == len(xs):
		return "rejected"
	case pending == len(xs):
		return "pending"
	default:
		return "partial"
	}
}

// Import validates the complete request before the first write. A batch is a
// sequence of independent item commits. Replaying the same batch and bytes
// only resumes its unfinished local commits.
func (r *Repository) Import(ctx context.Context, batchID string, files []File) (Batch, error) {
	if !operationPattern.MatchString(batchID) {
		return Batch{}, ErrInvalid
	}
	if !r.Available() {
		return Batch{}, ErrUnavailable
	}
	for _, f := range files {
		if len(f.Name) > 512 || strings.ContainsAny(f.Name, "\x00\r\n") {
			return Batch{}, ErrInvalid
		}
	}
	parts, err := splitImport(files)
	if err != nil {
		return Batch{}, err
	}
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%d:", len(f.Data))
		_, _ = h.Write(f.Data)
	}
	hash := hex.EncodeToString(h.Sum(nil))
	release, err := r.lock("batch/" + batchID)
	if err != nil {
		return Batch{}, err
	}
	defer release()
	stored, err := r.readBatch(ctx, batchID)
	newBatch := errors.Is(err, ErrNotFound)
	if !newBatch {
		if err != nil {
			return Batch{}, err
		}
		if stored.Hash != hash || !parts.matches(stored.Batch.Results) {
			return Batch{}, ErrConflict
		}
		if err := ctx.Err(); err != nil {
			return Batch{}, err
		}
		// The original admission may have failed after rename. Make its
		// restore revision fence durable before resuming any item commits.
		if err := r.confirmBatch(batchID); err != nil {
			return Batch{}, err
		}
		if stored.Schema == 1 && !stored.Batch.pending() {
			// Only immutable results remain. The digest binds lengths, file
			// boundaries and ordered bytes, independent of local file names.
			stored.Batch.Status = batchStatus(stored.Batch.Results)
			return stored.Batch, nil
		}
	}
	plan := parts.plan(stored.Batch.Results)
	if newBatch {
		stored = batchRecord{Schema: 2, Hash: hash, Batch: Batch{ID: batchID, Status: "pending", CreatedAt: r.clock(), Results: make([]ImportResult, len(plan))}}
		for i, p := range plan {
			stored.Batch.Results[i] = p.ImportResult
			if p.candidate == nil {
				continue
			}
			// An explicit restore applies only to the tombstone that existed at
			// admission. Replaying this batch cannot undo a later local deletion.
			id, _, err := r.resolveAliases(ctx, p.candidate)
			if err != nil {
				continue // importOne reports the individual error under the alias locks.
			}
			stored.Batch.Results[i].ID = id
			if rec, err := r.load(ctx, id); err == nil && !rec.Item.RemovedAt.IsZero() {
				if stored.RestoreRevision == nil {
					stored.RestoreRevision = make(map[string]int64)
				}
				stored.RestoreRevision[id] = rec.Item.Revision
			}
		}
		if err = r.writeRecord(ctx, r.batchPath(batchID), stored); err != nil {
			return Batch{}, err
		}
	}
	for i, p := range plan {
		if ctx.Err() != nil {
			return Batch{}, ctx.Err()
		}
		if p.candidate == nil || stored.Batch.Results[i].Status != "save_pending" {
			continue
		}
		stored.Batch.Results[i] = r.importOne(ctx, stored, p)
	}
	stored.Batch.Status = batchStatus(stored.Batch.Results)
	if !stored.Batch.pending() {
		// Settled rows can never restore anything on replay. Their receipt
		// remains readable by clients predating revision-bound restores.
		stored.Schema, stored.RestoreRevision = 1, nil
	}
	if err = r.writeRecord(ctx, r.batchPath(batchID), stored); err != nil {
		return Batch{}, err
	}
	return stored.Batch, nil
}
func resultError(result ImportResult, err error) ImportResult {
	result.Status, result.Code = "save_pending", "SAVE_UNCONFIRMED"
	switch {
	case errors.Is(err, ErrConflict):
		result.Status, result.Code = "conflict", "IDENTITY_OR_GENERATION_CONFLICT"
	case errors.Is(err, ErrUnavailable):
		result.Code = "STORAGE_UNAVAILABLE"
	case errors.Is(err, ErrMaterialMissing):
		result.Code = "MATERIAL_MISSING"
	case errors.Is(err, ErrDecrypt):
		result.Code = "MATERIAL_UNREADABLE"
	case errors.Is(err, ErrUncertain):
		result.Code = "COMMIT_UNCERTAIN"
	}
	return result
}

func importLockError(result ImportResult, err error) ImportResult {
	if errors.Is(err, ErrConflict) {
		result.Status, result.Code = "save_pending", "CONCURRENT_OPERATION"
		return result
	}
	return resultError(result, err)
}
func (r *Repository) aliasLocks(hashes []string) (func(), error) {
	keys := slices.Clone(hashes)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	var held []func() error
	release := func() {
		for i := len(held) - 1; i >= 0; i-- {
			_ = held[i]()
		}
	}
	for _, key := range keys {
		unlock, err := r.lock("alias/" + key)
		if err != nil {
			release()
			return nil, err
		}
		held = append(held, unlock)
	}
	return release, nil
}
func (r *Repository) resolveAliases(ctx context.Context, c *candidate) (string, []string, error) {
	id := ""
	var fresh []string
	for _, k := range c.aliases {
		var a alias
		_, err := r.readRecord(ctx, r.aliasPath(k), &a)
		if errors.Is(err, ErrNotFound) {
			fresh = append(fresh, k)
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if a.Schema != 1 || !validID(a.ID) {
			return "", nil, ErrUnavailable
		}
		if id != "" && id != a.ID {
			return "", nil, ErrConflict
		}
		id = a.ID
	}
	if id == "" {
		id = c.item.ID
	}
	return id, fresh, nil
}
func (r *Repository) recordAliases(ctx context.Context, id string, keys []string) error {
	for _, k := range keys {
		if err := r.writeRecord(ctx, r.aliasPath(k), alias{Schema: 1, ID: id}); err != nil {
			return err
		}
	}
	// writeRecord flushes the common alias directory after each new file.
	// A replay with only existing aliases still has to confirm that directory.
	if len(keys) > 0 {
		return nil
	}
	return r.syncDirectory(filepath.Dir(r.aliasPath("x")))
}
func (r *Repository) importOne(ctx context.Context, batch batchRecord, p planned) ImportResult {
	batchID := batch.Batch.ID
	c, result := p.candidate, p.ImportResult
	// Independent imports for one mailbox can still proceed concurrently.
	// An absence check holds this mailbox exclusively across its final use.
	leave, err := r.lockMode(cleanupMailbox(c.item.Email), true)
	if err != nil {
		return importLockError(result, err)
	}
	defer leave()
	unlock, err := r.aliasLocks(c.aliases)
	if err != nil {
		return importLockError(result, err)
	}
	defer unlock()
	id, fresh, err := r.resolveAliases(ctx, c)
	if err != nil {
		return resultError(result, err)
	}
	lock, err := r.lock("item/" + id)
	if err != nil {
		return importLockError(result, err)
	}
	defer lock()
	rec, err := r.load(ctx, id)
	switch {
	case errors.Is(err, ErrNotFound):
		if id != c.item.ID || len(fresh) != len(c.aliases) {
			return resultError(result, ErrConflict)
		}
		prior, err := r.priorMaterialUse(ctx, c.item, c.material)
		if err != nil {
			return resultError(result, err)
		}
		if prior == "LEGACY_REFRESH_INTENT" {
			// The exact refresh token has already been exchanged. A subsequent
			// import of the new token may still establish this identity.
			result.ID, result.Status, result.Code = "", "conflict", prior
			return result
		}
		reservation := "IMPORT_RESERVED"
		if prior != "" {
			reservation = prior
		}
		i := c.item
		i.BatchID, i.ImportedAt, i.Generation = batchID, r.clock(), 1
		rec = record{Schema: 1, Item: i, Fingerprint: c.fingerprint, MaterialOp: batchID}
		// The dormant reservation precedes aliases and protected material.
		saved, e := r.save(ctx, rec, "save_pending", reservation)
		if e != nil {
			return resultError(result, e)
		}
		rec.Item = saved
	case err != nil:
		return resultError(result, err)
	default:
		result.ID = id
		if recovered, settled := r.settledImport(rec.Item, batch, result); settled {
			return recovered
		}
		replacing := rec.Fingerprint != c.fingerprint
		if !sameImportOwner(rec.Item, c.item) || replacing && rec.Item.RemovalRequestedAt.IsZero() {
			return resultError(result, ErrConflict)
		}
		if !rec.Item.RemovalRequestedAt.IsZero() {
			if rec.Item.RemovedAt.IsZero() {
				result.Status, result.Code = "conflict", "LOCAL_REMOVAL_PENDING"
				return result
			}
			// Reserve the visible row before sealing the replacement, so an
			// interrupted restore can be completed or removed after a restart.
			rec.Schema, rec.MaterialOp = 1, batchID
			i := &rec.Item
			// Before replacing a legacy projection, retain its last
			// untagged reservation under the same atomic item commit.
			for index, event := range slices.Backward(i.History) {
				if event.importReservation() {
					if event.BatchID == "" {
						i.History[index].BatchID, i.History[index].FileIndex, i.History[index].ItemIndex = i.BatchID, i.FileIndex, i.ItemIndex
					}
					break
				}
			}
			reservation := "LOCAL_RESTORE_PENDING"
			if replacing {
				if err := r.prepareReplacement(ctx, &rec, c, fresh); err != nil {
					return resultError(result, err)
				}
				reservation = "LOCAL_REPLACEMENT_PENDING"
			} else {
				i.RemovalRequestedAt, i.RemovedAt = c.item.RemovalRequestedAt, c.item.RemovedAt
				i.Source, i.ScopedReferences = c.item.Source, c.item.ScopedReferences
				i.Compatible, i.ExpiresAt = c.item.Compatible, c.item.ExpiresAt
				if rec.SubscriptionGeneration != i.Generation || rec.SubscriptionFingerprint != rec.Fingerprint {
					invalidateSubscription(&rec, c.item)
				}
				i.UseTargetSettings = i.ScopedReferences && i.UseTargetSettings
			}
			i.BatchID, i.FileIndex, i.ItemIndex = batchID, result.FileIndex, result.ItemIndex
			saved, err := r.save(ctx, rec, "save_pending", reservation)
			if err != nil {
				return resultError(result, err)
			}
			rec.Item = saved
		}
		if rec.Item.State != "save_pending" {
			if err := r.syncDirectory(filepath.Dir(r.itemPath(id))); err != nil {
				return resultError(result, ErrUncertain)
			}
			result.Status, result.Code = "duplicate", "DUPLICATE_GRANT"
			return result
		}
		if rec.Item.BatchID != batchID || rec.Item.ItemIndex != result.ItemIndex || rec.Item.FileIndex != result.FileIndex {
			result.Status, result.Code = "save_pending", "EARLIER_IMPORT_UNCONFIRMED"
			return result
		}
	}
	if err = r.recordAliases(ctx, id, fresh); err != nil {
		return resultError(result, err)
	}
	m := c.material
	m.ID, m.Generation, m.OperationID = id, rec.Item.Generation, batchID
	if err = r.seal(ctx, m); err != nil {
		return resultError(result, err)
	}
	item, err := r.finishImport(ctx, rec)
	if err != nil {
		return resultError(result, err)
	}
	result.Status, result.Code = "saved", item.Code
	return result
}

// An identical token pair cannot override conflicting identity evidence.
// Legacy copies can omit a member, but email and workspace must agree.
// prepareReplacement separately requires two known, identical members.
func sameImportOwner(old, next Item) bool {
	return old.ClientID == next.ClientID && old.Workspace == next.Workspace && old.Email == next.Email &&
		(old.UserID == "" || next.UserID == "" || old.UserID == next.UserID)
}

// The batch's removal revision was checked under the item lease by settledImport.
// Only the identity alias may already exist. Neither half of a previous grant
// may be combined with new material, even after multiple delete/import cycles.
func (r *Repository) prepareReplacement(ctx context.Context, rec *record, c *candidate, fresh []string) error {
	old := rec.Item
	next := c.item
	if old.RemovedAt.IsZero() || old.Code != "LOCAL_REMOVED" || old.ID != next.ID || old.ClientID != next.ClientID ||
		old.UserID == "" || old.UserID != next.UserID || old.Workspace != next.Workspace || old.Email != next.Email ||
		len(fresh) != 2 || slices.Contains(fresh, hashParts("email", next.ClientID, next.Workspace, next.Email)) {
		return ErrConflict
	}
	prior, err := r.priorMaterialUse(ctx, next, c.material)
	if err != nil {
		return err
	}
	if prior == "LEGACY_REFRESH_INTENT" {
		return ErrConflict
	}
	// The identity may be known to another sender even when its final
	// projection was interrupted. Keep its use out of the automatic queue.
	if prior != "" && queueState(old.State) {
		return ErrConflict
	}
	// A new local grant has no current remote binding. Keep evidence of
	// earlier deliveries in History, including any unresolved operations.
	next.Generation, next.Revision = old.Generation+1, old.Revision
	next.ImportedAt, next.History = r.clock(), old.History
	next.ManualExpiresAt = old.ManualExpiresAt
	next.SubscriptionPlanStale = !old.SubscriptionPlanCheckedAt.IsZero() || old.SubscriptionPlanStale
	rec.Item, rec.Fingerprint = next, c.fingerprint
	rec.SubscriptionGeneration, rec.SubscriptionFingerprint = 0, ""
	return nil
}

// Replacing a local file never resumes automatic use. A previously delivered
// identity remains outside the queue, even if a later import is interrupted.
func replacementState(previous string) string {
	switch previous {
	case "paused":
		return "paused"
	case "pending", "available", "needs_update":
		return "pending"
	default:
		return "local_only"
	}
}

// ConfirmImport rechecks only a previously reserved, protected local material.
// Missing material can be supplied only by replaying the original batch.
func (r *Repository) ConfirmImport(ctx context.Context, id string, revision int64) (Item, error) {
	if !validID(id) || revision < 1 {
		return Item{}, ErrInvalid
	}
	unlock, err := r.lock("item/" + id)
	if err != nil {
		return Item{}, err
	}
	defer unlock()
	rec, err := r.load(ctx, id)
	if err != nil {
		return Item{}, err
	}
	if rec.Item.Revision != revision || rec.Item.State != "save_pending" || !rec.Item.RemovalRequestedAt.IsZero() {
		return Item{}, ErrConflict
	}
	m, err := r.currentMaterial(ctx, rec)
	if err != nil {
		return Item{}, err
	}
	if m.OperationID != rec.Item.BatchID {
		return Item{}, ErrConflict
	}
	if err = r.syncDirectory(filepath.Dir(r.materialPath(id, m.Generation))); err != nil {
		return Item{}, ErrUncertain
	}
	return r.finishImport(ctx, rec)
}

func (r *Repository) Activate(ctx context.Context, selections []Selection, enabled bool) ([]Change, error) {
	if !r.Available() {
		return nil, ErrUnavailable
	}
	if !ValidSelections(selections) {
		return nil, ErrInvalid
	}
	out := make([]Change, 0, len(selections))
	for _, s := range selections {
		item, code := r.activateOne(ctx, s, enabled)
		out = append(out, Change{ID: s.ID, State: item.State, Revision: item.Revision, Code: code})
	}
	return out, nil
}
func (r *Repository) activateOne(ctx context.Context, s Selection, enabled bool) (Item, string) {
	unlock, err := r.lock("item/" + s.ID)
	if err != nil {
		return Item{}, err.Error()
	}
	defer unlock()
	rec, err := r.load(ctx, s.ID)
	if err != nil {
		return Item{}, err.Error()
	}
	i := &rec.Item
	if i.Revision != s.Revision {
		return *i, "REVISION_CONFLICT"
	}
	if !s.matchesState(i.State) || !i.ActionsForLocalMaterial().Activate {
		return *i, "STATE_CONFLICT"
	}
	next, code := "paused", "PAUSED_BY_USER"
	if enabled {
		if i.ScopedReferences && !i.UseTargetSettings && !s.UseTargetSettings {
			return *i, "SOURCE_MAPPING_REQUIRED"
		}
		// Check readability before activation. Dispatch independently checks
		// the selected generation again immediately before using it.
		material, err := r.currentMaterial(ctx, rec)
		if err != nil {
			return *i, err.Error()
		}
		priorUse, err := r.priorMaterialUse(ctx, *i, material)
		if err != nil {
			return *i, err.Error()
		}
		if priorUse != "" {
			next, code = "quarantined", priorUse
			if priorUse == "LEGACY_UPLOAD_INTENT" {
				next = "upload_unknown"
			} else if priorUse == "LEGACY_UPLOAD_SAVED" {
				next = "accepted"
			}
		} else {
			next, code = "available", "ENABLED_BY_USER"
			i.UseTargetSettings = i.UseTargetSettings || s.UseTargetSettings
			i.EnabledAt = r.clock()
		}
	}
	if i.State == next {
		return *i, "ALREADY_IN_STATE"
	}
	updated, err := r.save(ctx, rec, next, code)
	if err != nil {
		return *i, err.Error()
	}
	return updated, code
}

// Download returns the native source or normalized current account.
func (r *Repository) Download(ctx context.Context, id string, current bool) (json.RawMessage, error) {
	m, _, err := r.DownloadMaterial(ctx, id)
	if err != nil {
		return nil, err
	}
	if current {
		return m.Current, nil
	}
	return m.Export()
}

// DownloadMaterial snapshots one local generation and its email under the
// item lease, including for downloads concurrent with removal or rotation.
func (r *Repository) DownloadMaterial(ctx context.Context, id string) (Material, string, error) {
	if !validID(id) {
		return Material{}, "", ErrInvalid
	}
	release, err := r.lock("item/" + id)
	if err != nil {
		return Material{}, "", err
	}
	defer release()
	rec, err := r.load(ctx, id)
	if err != nil {
		return Material{}, "", err
	}
	if !rec.Item.RemovalRequestedAt.IsZero() {
		return Material{}, "", ErrNotFound
	}
	m, err := r.currentMaterial(ctx, rec)
	if err != nil {
		return Material{}, "", err
	}
	return m, rec.Item.Email, nil
}

func (r *Repository) finishImport(ctx context.Context, rec record) (Item, error) {
	switch rec.Item.Code {
	case "LOCAL_REPLACEMENT_PENDING":
		events := rec.Item.History
		if len(events) < 2 || events[len(events)-2].Code != "LOCAL_REMOVED" ||
			events[len(events)-2].Generation+1 != rec.Item.Generation {
			return Item{}, ErrConflict
		}
		return r.save(ctx, rec, replacementState(events[len(events)-2].State), "LOCAL_GRANT_REPLACED")
	case "LOCAL_RESTORE_PENDING":
		events := rec.Item.History
		if len(events) < 2 {
			return Item{}, ErrConflict
		}
		prior := events[len(events)-2]
		if prior.Code != "LOCAL_REMOVED" {
			return Item{}, ErrConflict
		}
		if prior.State == "needs_update" {
			// Reimport restores the exact same grant, including a known rejection
			// of its refresh token. The planner reads this reason without history.
			for _, event := range events {
				if event.Generation == rec.Item.Generation && event.Code == "refresh_rejected" {
					return r.save(ctx, rec, prior.State, event.Code)
				}
			}
		}
		if prior.State != "available" && prior.State != "save_pending" {
			return r.save(ctx, rec, prior.State, "LOCAL_MATERIAL_RESTORED")
		}
	case "LEGACY_UPLOAD_INTENT":
		return r.save(ctx, rec, "upload_unknown", rec.Item.Code)
	case "LEGACY_UPLOAD_SAVED":
		return r.save(ctx, rec, "accepted", rec.Item.Code)
	case "IMPORT_RESERVED":
	default:
		return Item{}, ErrConflict
	}
	rec.Item.EnabledAt = r.clock()
	rec.Item.UseTargetSettings = rec.Item.ScopedReferences
	return r.save(ctx, rec, "available", "SAVED_AVAILABLE")
}
