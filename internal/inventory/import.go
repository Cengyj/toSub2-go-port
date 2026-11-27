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
	if saved.Schema != 1 || saved.Batch.ID != id || !validID(saved.Hash) || len(saved.Batch.Results) > MaxItems {
		return batchRecord{}, ErrUnavailable
	}
	// Older versions used the same receipt code for lease contention and
	// conflicting aliases. Recheck those rows when the original bytes return.
	for n := range saved.Batch.Results {
		result := &saved.Batch.Results[n]
		if result.Status == "conflict" && result.Code == "CONCURRENT_OPERATION" {
			result.Status = "save_pending"
		}
	}
	return saved, nil
}
func (r *Repository) Batch(ctx context.Context, id string) (Batch, error) {
	saved, err := r.readBatch(ctx, id)
	if err != nil {
		return Batch{}, err
	}
	// A response can be lost after rename but before the batch directory has
	// been flushed. Only a confirmed directory entry is a durable receipt.
	if err := r.syncDirectory(filepath.Dir(r.batchPath(id))); err != nil {
		return Batch{}, ErrUncertain
	}
	// A crash between the per-item commit and publishing the final batch
	// receipt is recoverable by the item's batch and ordinal. No decryption.
	for k, x := range saved.Batch.Results {
		if x.Status != "save_pending" || !validID(x.ID) {
			continue
		}
		rec, err := r.load(ctx, x.ID)
		if err == nil {
			if recovered, ok := r.settledImport(rec.Item, id, x); ok {
				saved.Batch.Results[k] = recovered
			}
		}
	}
	saved.Batch.Status = batchStatus(saved.Batch.Results)
	return saved.Batch, nil
}

// After a lost batch commit, recover the outcome of this reservation. A
// subsequent activation, upload or removal may already have changed the item.
func (r *Repository) settledImport(i Item, batch string, x ImportResult) (ImportResult, bool) {
	if i.BatchID != batch || i.FileIndex != x.FileIndex || i.ItemIndex != x.ItemIndex {
		return x, false
	}
	for n := len(i.History) - 1; n >= 0; n-- {
		e := i.History[n]
		if e.State != "save_pending" {
			continue
		}
		switch e.Code {
		case "IMPORT_RESERVED", "LOCAL_RESTORE_PENDING", "LEGACY_UPLOAD_INTENT", "LEGACY_UPLOAD_SAVED":
		default:
			continue
		}
		for _, entry := range i.History[n+1:] {
			switch entry.Code {
			case "SAVED_AVAILABLE", "SAVED_PENDING_ACTIVATION", "LOCAL_MATERIAL_RESTORED", "refresh_rejected", "LEGACY_UPLOAD_INTENT", "LEGACY_UPLOAD_SAVED":
				x.Status, x.Code = "saved", entry.Code
			case "LOCAL_REMOVAL_PENDING", "LOCAL_REMOVED":
				x.Status, x.Code = "rejected", entry.Code
			default:
				continue
			}
			if x.Code == "LOCAL_REMOVAL_PENDING" && !i.RemovedAt.IsZero() {
				x.Code = "LOCAL_REMOVED"
			}
			if err := r.syncDirectory(filepath.Dir(r.itemPath(i.ID))); err != nil {
				x.Status, x.Code = "save_pending", "COMMIT_UNCERTAIN"
			}
			return x, true
		}
		return x, false
	}
	return x, false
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
	plan, err := parseFiles(files)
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
	switch {
	case errors.Is(err, ErrNotFound):
		stored = batchRecord{Schema: 1, Hash: hash, Batch: Batch{ID: batchID, Status: "pending", CreatedAt: r.clock(), Results: make([]ImportResult, len(plan))}}
		for i, p := range plan {
			stored.Batch.Results[i] = p.ImportResult
		}
		if err = r.writeRecord(ctx, r.batchPath(batchID), stored); err != nil {
			return Batch{}, err
		}
	case err != nil:
		return Batch{}, err
	case stored.Hash != hash || len(stored.Batch.Results) != len(plan):
		return Batch{}, ErrConflict
	}
	for i, p := range plan {
		if ctx.Err() != nil {
			return Batch{}, ctx.Err()
		}
		if p.candidate == nil || stored.Batch.Results[i].Status != "save_pending" {
			continue
		}
		stored.Batch.Results[i] = r.importOne(ctx, batchID, p)
	}
	stored.Batch.Status = batchStatus(stored.Batch.Results)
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
func (r *Repository) importOne(ctx context.Context, batchID string, p planned) ImportResult {
	c, result := p.candidate, p.ImportResult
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
		if recovered, settled := r.settledImport(rec.Item, batchID, result); settled {
			return recovered
		}
		samePerson := rec.Item.Workspace == c.item.Workspace &&
			(rec.Item.UserID == c.item.UserID && c.item.UserID != "" || rec.Item.Email == c.item.Email && (rec.Item.UserID == "" || c.item.UserID == ""))
		if rec.Fingerprint != c.fingerprint || !samePerson {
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
			i.RemovalRequestedAt, i.RemovedAt = c.item.RemovalRequestedAt, c.item.RemovedAt
			i.BatchID, i.FileIndex, i.ItemIndex = batchID, result.FileIndex, result.ItemIndex
			i.Source, i.ScopedReferences = c.item.Source, c.item.ScopedReferences
			i.Compatible, i.ExpiresAt, i.Plan = c.item.Compatible, c.item.ExpiresAt, c.item.Plan
			i.UseTargetSettings = i.ScopedReferences && i.UseTargetSettings
			saved, err := r.save(ctx, rec, "save_pending", "LOCAL_RESTORE_PENDING")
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

// ConfirmImport rechecks only a previously reserved, protected local material.
// Missing material can be supplied only by replaying the original batch.
func (r *Repository) ConfirmImport(ctx context.Context, id string) (Item, error) {
	if !validID(id) {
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
	if rec.Item.State != "save_pending" || !rec.Item.RemovalRequestedAt.IsZero() {
		return Item{}, ErrConflict
	}
	m, err := r.readMaterial(ctx, id, rec.Item.Generation, rec.MaterialOp)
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
	if len(selections) == 0 || len(selections) > MaxItems {
		return nil, ErrInvalid
	}
	seen := map[string]bool{}
	for _, s := range selections {
		if !validID(s.ID) || s.Revision < 1 || seen[s.ID] {
			return nil, ErrInvalid
		}
		seen[s.ID] = true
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
	if !i.RemovalRequestedAt.IsZero() {
		return *i, "STATE_CONFLICT"
	}
	if !i.ActionsForLocalMaterial().Activate {
		return *i, "STATE_CONFLICT"
	}
	next, code := "paused", "PAUSED_BY_USER"
	if enabled {
		if i.ScopedReferences && !i.UseTargetSettings && !s.UseTargetSettings {
			return *i, "SOURCE_MAPPING_REQUIRED"
		}
		// Check readability before activation. Dispatch independently checks
		// the selected generation again immediately before using it.
		material, err := r.readMaterial(ctx, i.ID, i.Generation, rec.MaterialOp)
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

// Marshal explicit source material for private export, preserving JSON number
// spelling, extension values and target-scoped references.
func (r *Repository) Export(ctx context.Context, id string, generation int64) (json.RawMessage, error) {
	m, err := r.Material(ctx, id, generation)
	if err != nil {
		return nil, err
	}
	return m.Export()
}

// Download reads one local generation under the item lease so a concurrent
// removal or rotation cannot invalidate the exported bytes. Current is the
// normalized dispatch account. Source retains the exact imported grant.
func (r *Repository) Download(ctx context.Context, id string, current bool) (json.RawMessage, error) {
	if !validID(id) {
		return nil, ErrInvalid
	}
	release, err := r.lock("item/" + id)
	if err != nil {
		return nil, err
	}
	defer release()
	rec, err := r.load(ctx, id)
	if err != nil {
		return nil, err
	}
	if !rec.Item.RemovalRequestedAt.IsZero() {
		return nil, ErrNotFound
	}
	m, err := r.readMaterial(ctx, id, rec.Item.Generation, rec.MaterialOp)
	if err != nil {
		return nil, err
	}
	if current {
		return m.Current, nil
	}
	return m.Export()
}

func (r *Repository) finishImport(ctx context.Context, rec record) (Item, error) {
	switch rec.Item.Code {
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
