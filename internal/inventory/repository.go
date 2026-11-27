package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/privatestate"
)

const materialPurpose = "inventory-oauth-material-v1"

type Repository struct {
	root              string
	lockNamespace     string
	registry          *privatestate.Registry
	available         bool
	cache             sync.Map // Item id to immutable public record and its file identity
	rotationCache     sync.Map // operation-specific encrypted response until sealed on disk
	rotationProtector credentials.StateProtector
	writeFile         func(context.Context, string, []byte) error
	removeFile        func(context.Context, string) error
	syncDirectory     func(string) error
	clock             func() time.Time
}
type record struct {
	Schema          int    `json:"schema"`
	Item            Item   `json:"item"`
	Fingerprint     string `json:"fingerprint"`
	MaterialOp      string `json:"materialOperation"`
	ManualClaimFrom string `json:"manualClaimFrom,omitempty"`
}
type cachedRecord struct {
	info   os.FileInfo
	record record
}
type batchRecord struct {
	Schema int    `json:"schema"`
	Hash   string `json:"hash"`
	Batch  Batch  `json:"batch"`
}

func New(root string, protector credentials.StateProtector) *Repository {
	r := &Repository{registry: privatestate.NewRegistry(), writeFile: privatefile.Write, removeFile: privatefile.Remove, syncDirectory: privatefile.SyncDirectory, clock: func() time.Time { return time.Now().UTC() }}
	if root == "" {
		return r
	}
	absolute, err := filepath.Abs(root)
	if err != nil || filepath.Dir(absolute) == absolute {
		return r
	}
	r.root = filepath.Join(absolute, "credential-inventory", "v1")
	r.lockNamespace, err = accountlock.DirectoryIdentity(absolute)
	if err != nil || r.registry.Require(absolute) != nil {
		return r
	}
	r.available = r.registry.Register(absolute, protector) == nil
	if r.available {
		memory, err := credentials.NewMemoryStateProtector()
		if err != nil {
			r.available = false
		} else {
			r.rotationProtector = memory
		}
	}
	return r
}
func (r *Repository) Available() bool { return r != nil && r.available }
func (r *Repository) lock(key string) (func() error, error) {
	if r == nil || r.lockNamespace == "" {
		return nil, ErrUnavailable
	}
	release, err := accountlock.Acquire("https://credential-inventory.invalid", r.lockNamespace+"/"+key)
	if errors.Is(err, accountlock.ErrBusy) {
		return nil, ErrConflict
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	return release, nil
}

// LockSub2Target serializes inventory runs with the account-management import
// that cannot specify an expected remote ID. The lease is per data directory
// and target, and never holds the global inventory lock during a request.
func (r *Repository) LockSub2Target() (func() error, error) {
	return r.lock("target/sub2api/run")
}

func (r *Repository) itemPath(id string) string { return filepath.Join(r.root, "items", id+".json") }
func (r *Repository) materialPath(id string, generation int64) string {
	return filepath.Join(r.root, "materials", id, fmt.Sprintf("%d.json", generation))
}
func (r *Repository) batchPath(id string) string {
	return filepath.Join(r.root, "batches", hashParts("batch", id)+".json")
}
func (r *Repository) aliasPath(hash string) string {
	return filepath.Join(r.root, "aliases", hash+".json")
}

func (r *Repository) checkPath(path string) error {
	if r == nil || r.root == "" {
		return ErrUnavailable
	}
	base := filepath.Dir(filepath.Dir(r.root))
	rel, err := filepath.Rel(base, path)
	if err != nil || !filepath.IsLocal(rel) {
		return ErrInvalid
	}
	dir := base
	for _, part := range append([]string{""}, strings.Split(rel, string(filepath.Separator))...) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || (dir != path && !info.IsDir()) {
			return ErrUnavailable
		}
	}
	return nil
}
func (r *Repository) readRecord(ctx context.Context, path string, value any) (os.FileInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := r.checkPath(path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, ErrUnavailable
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || privatefile.Verify(f) != nil {
		return nil, ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, 4<<20+1))
	if err != nil || len(data) > 4<<20 || json.Unmarshal(data, value) != nil {
		return nil, ErrUnavailable
	}
	return opened, nil
}
func (r *Repository) writeRecord(ctx context.Context, path string, value any) error {
	if err := r.checkPath(path); err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 4<<20 {
		return ErrInvalid
	}
	if err = r.writeFile(ctx, path, raw); err != nil {
		if errors.Is(err, privatefile.ErrDurabilityUncertain) {
			return ErrUncertain
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	return nil
}
func copyItem(i Item) Item {
	i.History = slices.Clone(i.History)
	i.Compatible = slices.Clone(i.Compatible)
	return i
}
func (r *Repository) load(ctx context.Context, id string) (record, error) {
	if !validID(id) {
		return record{}, ErrInvalid
	}
	path := r.itemPath(id)
	if err := r.checkPath(path); err != nil {
		return record{}, err
	}
	saved, err := r.cachedRecord(ctx, id)
	if err != nil {
		return record{}, err
	}
	saved.Item = copyItem(saved.Item)
	return saved, nil
}

// cachedRecord returns immutable slices. The caller has validated the directory
// and must copy the public fields that it returns or changes.
func (r *Repository) cachedRecord(ctx context.Context, id string) (record, error) {
	if err := ctx.Err(); err != nil {
		return record{}, err
	}
	if !validID(id) {
		return record{}, ErrInvalid
	}
	path := r.itemPath(id)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return record{}, ErrNotFound
	}
	if err != nil || !info.Mode().IsRegular() {
		return record{}, ErrUnavailable
	}
	if value, ok := r.cache.Load(id); ok {
		cached := value.(cachedRecord)
		if os.SameFile(info, cached.info) && info.ModTime() == cached.info.ModTime() && info.Size() == cached.info.Size() && cached.info.Mode() == info.Mode() {
			return cached.record, nil
		}
	}
	var saved record
	opened, err := r.readRecord(ctx, path, &saved)
	if err != nil {
		return record{}, err
	}
	i := saved.Item
	if i.ID != id || i.Revision < 1 || i.Generation < 1 || !validID(saved.Fingerprint) || i.State == "" || i.Email == "" || !operationPattern.MatchString(saved.MaterialOp) {
		return record{}, ErrUnavailable
	}
	if saved.Schema != 3 && (!i.RemovalRequestedAt.IsZero() || !i.RemovedAt.IsZero()) ||
		!i.RemovedAt.IsZero() && i.RemovedAt.Before(i.RemovalRequestedAt) {
		return record{}, ErrUnavailable
	}
	switch saved.Schema {
	case 1:
		if saved.ManualClaimFrom != "" {
			return record{}, ErrUnavailable
		}
	case 2:
		if i.State != "claimed" || !manualClaimable(saved.ManualClaimFrom) {
			return record{}, ErrUnavailable
		}
	case 3:
		if saved.ManualClaimFrom != "" || i.RemovalRequestedAt.IsZero() {
			return record{}, ErrUnavailable
		}
	default:
		return record{}, ErrUnavailable
	}
	// Upgrade the read projection without a separate migration write. The next
	// ordinary item commit persists it under the same revision check and lease.
	if saved.Item.State == "quarantined" && (saved.Item.Code == "management_denied" || saved.Item.Code == "management_locked") && saved.Item.RemovalRequestedAt.IsZero() {
		r.restoreRejectedUpload(ctx, &saved)
		i = saved.Item
	}
	if i.LastClaimAt.IsZero() {
		// Earlier schema-1 files only recorded claim time in the event list.
		for _, event := range slices.Backward(i.History) {
			if event.State == "claimed" && event.Code == "CLAIMED" {
				saved.Item.LastClaimAt = event.At
				break
			}
		}
	}
	if i.UploadedAt.IsZero() && i.OperationID != "" && i.Binding != "" {
		// Schema-1 history records the committed local confirmation. A receipt
		// could already have been saved before a restart delayed that event.
		for _, event := range i.History {
			if event.State == "accepted" && event.OperationID == i.OperationID && event.Binding == i.Binding &&
				event.Target == i.Target && event.Instance == i.Instance && event.Generation == i.Generation && !event.At.IsZero() {
				saved.Item.UploadedAt = event.At
				saved.Item.UploadTimeSource = "confirmation"
				break
			}
		}
	}
	r.cache.Store(id, cachedRecord{opened, saved})
	return saved, nil
}
func (r *Repository) Get(ctx context.Context, id string) (Item, error) {
	saved, err := r.load(ctx, id)
	if err == nil && !saved.Item.RemovalRequestedAt.IsZero() {
		// A visible final rename can precede a failed directory flush. Readback
		// must confirm that entry before reporting deletion as settled to the UI.
		if err := r.syncDirectory(filepath.Dir(r.itemPath(id))); err != nil {
			return Item{}, ErrUncertain
		}
	}
	saved.Item.Actions = saved.Item.ActionsForLocalMaterial()
	return saved.Item, err
}
func (r *Repository) save(ctx context.Context, saved record, state, code string) (Item, error) {
	item := &saved.Item
	item.State, item.Code, item.Revision = state, code, item.Revision+1
	at := r.clock()
	if state == "claimed" && code == "CLAIMED" {
		item.LastClaimAt = at
	}
	item.Actions = LocalActions{}
	item.History = append(item.History, item.event(at, state, code))
	if err := r.writeRecord(ctx, r.itemPath(item.ID), saved); err != nil {
		return Item{}, err
	}
	item.Actions = item.ActionsForLocalMaterial()
	return *item, nil
}
func (item Item) event(at time.Time, state, code string) Event {
	return Event{
		At: at, State: state, Code: code, OperationID: item.OperationID, Target: item.Target, Instance: item.Instance,
		RemoteID: item.RemoteID, Binding: item.Binding, Digest: item.Digest, Generation: item.Generation,
		ConfigVersion: item.ConfigVersion, PolicyVersion: item.PolicyVersion, CleanupOperationID: item.CleanupOperationID,
		CleanupConfigVersion: item.CleanupConfigVersion, CleanupPolicyVersion: item.CleanupPolicyVersion,
	}
}
func (r *Repository) scan(ctx context.Context, history bool) ([]Item, error) {
	if r == nil || r.root == "" {
		return nil, ErrUnavailable
	}
	dir := filepath.Dir(r.itemPath("x"))
	if err := r.checkPath(dir); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Item{}, nil
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	result := make([]Item, 0, len(files))
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".private-") && strings.HasSuffix(f.Name(), ".tmp") {
			continue
		}
		if !strings.HasSuffix(f.Name(), ".json") {
			return nil, ErrUnavailable
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		saved, err := r.cachedRecord(ctx, strings.TrimSuffix(f.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		saved.Item.Actions = saved.Item.ActionsForLocalMaterial()
		if history {
			saved.Item.History = slices.Clone(saved.Item.History)
		} else {
			saved.Item.History = nil
		}
		saved.Item.Compatible = slices.Clone(saved.Item.Compatible)
		result = append(result, saved.Item)
	}
	return result, nil
}

// Snapshot reads every public projection once. No protected material is opened.
// Any later mutation must still compare the live item's revision or operation.
func (r *Repository) Snapshot(ctx context.Context) ([]Item, error) { return r.scan(ctx, true) }

func (r *Repository) List(ctx context.Context, q Query) (Page, error) {
	if q.Page < 0 || q.PageSize < 0 || q.PageSize > 200 || q.Page > 10000000 {
		return Page{}, ErrInvalid
	}
	if q.Page == 0 {
		q.Page = 1
	}
	if q.PageSize == 0 {
		q.PageSize = 25
	}
	all, err := r.scan(ctx, false)
	if err != nil {
		return Page{}, err
	}
	out := Page{Page: q.Page, PageSize: q.PageSize, Counts: map[string]int{}, Items: []Item{}}
	match := strings.ToLower(strings.TrimSpace(q.Search))
	var filtered []Item
	for _, i := range all {
		if !i.RemovedAt.IsZero() {
			continue
		}
		out.Counts[i.State]++
		if q.State != "" && i.State != q.State || q.Source != "" && i.Source != q.Source || q.BatchID != "" && i.BatchID != q.BatchID {
			continue
		}
		if match != "" && !strings.Contains(strings.ToLower(strings.Join([]string{i.Email, i.ID, i.UserID, i.Workspace, i.BatchID, i.RemoteID}, " ")), match) {
			continue
		}
		filtered = append(filtered, i)
	}
	sort.Slice(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		if a.ImportedAt.Equal(b.ImportedAt) {
			return a.ID < b.ID
		}
		return a.ImportedAt.After(b.ImportedAt)
	})
	out.Total = len(filtered)
	start := (q.Page - 1) * q.PageSize
	if start < len(filtered) {
		out.Items = filtered[start:min(start+q.PageSize, len(filtered))]
	}
	return out, nil
}

func (r *Repository) readMaterial(ctx context.Context, id string, generation int64, operation string) (Material, error) {
	if !r.Available() {
		return Material{}, ErrUnavailable
	}
	if !validID(id) || generation < 1 || !operationPattern.MatchString(operation) {
		return Material{}, ErrInvalid
	}
	path := r.materialPath(id, generation)
	raw, b, err := r.registry.ReadJSONWithBinding(ctx, path, materialPurpose, privatestate.MaxPlaintextBytes)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return Material{}, ErrMaterialMissing
		case errors.Is(err, credentials.ErrUnavailable), errors.Is(err, privatestate.ErrProtectionRequired):
			return Material{}, ErrUnavailable
		case ctx.Err() != nil:
			return Material{}, ctx.Err()
		default:
			return Material{}, ErrDecrypt
		}
	}
	var m Material
	if b.Schema != privatestate.Schema || b.Identity != privatestate.Identity(id) || b.Operation != operation || json.Unmarshal(raw, &m) != nil || m.Schema != 1 || m.ID != id || m.Generation != generation || m.OperationID != operation {
		return Material{}, ErrDecrypt
	}
	return m, nil
}

func (r *Repository) Material(ctx context.Context, id string, generation int64) (Material, error) {
	rec, err := r.load(ctx, id)
	if err != nil {
		return Material{}, err
	}
	if generation != rec.Item.Generation {
		return Material{}, ErrConflict
	}
	if !rec.Item.RemovalRequestedAt.IsZero() {
		return Material{}, ErrNotFound
	}
	return r.readMaterial(ctx, id, generation, rec.MaterialOp)
}
func compactEqual(a, b json.RawMessage) bool {
	// RawMessage is re-indented inside privatestate. Compare JSON text after
	// unmarshalling/remarshalling without decoding provider numbers to float64.
	var x, y json.RawMessage
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	l, _ := json.Marshal(x)
	r, _ := json.Marshal(y)
	return string(l) == string(r)
}
func sameMaterial(x, y Material) bool {
	return x.ID == y.ID && x.Generation == y.Generation && x.Format == y.Format && x.OperationID == y.OperationID && x.Name == y.Name &&
		compactEqual(x.Source, y.Source) && compactEqual(x.Current, y.Current) && (len(x.Container) == 0 && len(y.Container) == 0 || compactEqual(x.Container, y.Container))
}
func (r *Repository) seal(ctx context.Context, m Material) error {
	// A replay may only confirm the same immutable generation.
	existing, err := r.readMaterial(ctx, m.ID, m.Generation, m.OperationID)
	path := r.materialPath(m.ID, m.Generation)
	switch {
	case err == nil:
		// Import replays bind the ordered file contents. A renamed local
		// copy can confirm those bytes, retaining the first protected name.
		m.Name = existing.Name
		if !sameMaterial(existing, m) {
			return ErrConflict
		}
		if r.syncDirectory(filepath.Dir(path)) != nil {
			return ErrUncertain
		}
		return nil
	case !errors.Is(err, ErrMaterialMissing):
		return err
	}
	if err := r.registry.WriteJSON(ctx, path, materialPurpose, m.ID, m.OperationID, m); err != nil {
		if errors.Is(err, privatefile.ErrDurabilityUncertain) {
			return ErrUncertain
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	existing, err = r.readMaterial(ctx, m.ID, m.Generation, m.OperationID)
	if err != nil || !sameMaterial(existing, m) {
		return ErrUncertain
	}
	return nil
}
