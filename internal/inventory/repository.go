package inventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/privatestate"
)

const (
	materialPurpose = "inventory-oauth-material-v1"
	maxRecordBytes  = 4 << 20 // Persisted metadata, including the operation journal.
)

type Repository struct {
	root              string
	itemDirs          [4]string // Fixed names only. No directory evidence is retained.
	lockNamespace     string
	registry          *privatestate.Registry
	available         bool
	cacheMu           sync.RWMutex // Protects map operations only, never disk reads.
	cache             map[string]cachedRecord
	rotationCache     sync.Map // operation-specific encrypted response until saved on disk
	rotationProtector credentials.StateProtector
	writeFile         func(context.Context, string, []byte) error
	removeFile        func(context.Context, string) error
	syncDirectory     func(string) error
	clock             func() time.Time
}
type record struct {
	Schema                  int    `json:"schema"`
	Item                    Item   `json:"item"`
	Fingerprint             string `json:"fingerprint"`
	MaterialOp              string `json:"materialOperation"`
	ManualClaimFrom         string `json:"manualClaimFrom,omitempty"`
	SubscriptionGeneration  int64  `json:"subscriptionGeneration,omitempty"`
	SubscriptionFingerprint string `json:"subscriptionFingerprint,omitempty"`
}
type cachedRecord struct {
	version privatefile.Version
	record  *record
}
type batchRecord struct {
	Schema          int              `json:"schema"`
	Hash            string           `json:"hash"`
	Batch           Batch            `json:"batch"`
	RestoreRevision map[string]int64 `json:"restoreRevision,omitempty"`
}

// NewMetadata opens the public identity, lease and receipt paths used by
// account-management jobs. Private material remains protected in this root.
func NewMetadata(root string) *Repository {
	r := &Repository{registry: privatestate.NewRegistry(), writeFile: privatefile.Write, removeFile: privatefile.Remove, syncDirectory: privatefile.SyncDirectory, clock: func() time.Time { return time.Now().UTC() }}
	if root == "" {
		return r
	}
	absolute, err := filepath.Abs(root)
	if err != nil || filepath.Dir(absolute) == absolute {
		return r
	}
	namespace, err := accountlock.DirectoryIdentity(absolute)
	if err != nil || r.registry.Require(absolute) != nil {
		return r
	}
	r.lockNamespace = namespace
	r.root = filepath.Join(absolute, "credential-inventory", "v1")
	r.itemDirs = [4]string{absolute, filepath.Dir(r.root), r.root, filepath.Join(r.root, "items")}
	return r
}

func New(root string, protector credentials.StateProtector) *Repository {
	r := NewMetadata(root)
	if r.root == "" || r.registry.Register(filepath.Dir(filepath.Dir(r.root)), protector) != nil {
		return r
	}
	memory, err := credentials.NewMemoryStateProtector()
	if err == nil {
		r.rotationProtector, r.available = memory, true
	}
	return r
}
func (r *Repository) Available() bool { return r != nil && r.available }
func (r *Repository) lock(key string) (func() error, error) {
	return r.lockMode(key, false)
}

func (r *Repository) lockMode(key string, shared bool) (func() error, error) {
	if r == nil || r.lockNamespace == "" {
		return nil, ErrUnavailable
	}
	acquire := accountlock.Acquire
	if shared {
		acquire = accountlock.AcquireShared
	}
	release, err := acquire("https://credential-inventory.invalid", r.lockNamespace+"/"+key)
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
		more, err := checkPathComponent(dir, dir != path)
		if err != nil || !more {
			return err
		}
	}
	return nil
}

func checkPathComponent(path string, requireDir bool) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || info.Mode()&os.ModeSymlink != 0 || requireDir && !info.IsDir() {
		return false, ErrUnavailable
	}
	return true, nil
}
func (r *Repository) readRecord(ctx context.Context, path string, value any) (os.FileInfo, error) {
	return r.readBufferedRecord(ctx, path, value, nil)
}

// A list request owns one bounded buffer. JSON decoding copies the public fields
// before the next file can reuse the backing array. Individual reads do
// not retain any buffer. All callers still check the opened file itself.
func (r *Repository) readBufferedRecord(ctx context.Context, path string, value any, buf *[]byte) (os.FileInfo, error) {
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
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxRecordBytes {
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
	return decodeOpenedRecord(f, opened, value, buf)
}

func decodeOpenedRecord(f *os.File, opened os.FileInfo, value any, buf *[]byte) (os.FileInfo, error) {
	var scratch []byte
	if buf != nil {
		scratch = *buf
	}
	data, err := privatefile.ReadSized(f, opened.Size(), maxRecordBytes, scratch)
	if buf != nil {
		*buf = data
	}
	// Ambiguous fields can otherwise turn a pending import or an unknown
	// delivery into a settled outcome when decoding into a typed record.
	if err != nil || authmaterial.DecodeInventoryMetadata(data, value) != nil {
		return nil, ErrUnavailable
	}
	return opened, nil
}
func (r *Repository) writeRecord(ctx context.Context, path string, value any) error {
	if err := r.checkPath(path); err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > maxRecordBytes {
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
	if i.AutoInspection != nil {
		inspection := *i.AutoInspection
		i.AutoInspection = &inspection
	}
	return i
}
func (r *Repository) readItem(ctx context.Context, id string) (*record, error) {
	if !validID(id) {
		return nil, ErrInvalid
	}
	if r == nil || r.root == "" {
		return nil, ErrUnavailable
	}
	// The directory ancestry is fixed by NewMetadata. Repeat each Lstat for
	// every ID, including between two rows of one batch. cachedRecord checks
	// the final file itself before any cache lookup.
	for _, dir := range r.itemDirs {
		more, err := checkPathComponent(dir, true)
		if err != nil {
			return nil, err
		}
		if !more {
			break
		}
	}
	return r.cachedRecord(ctx, id, nil)
}

func (r *Repository) load(ctx context.Context, id string) (record, error) {
	saved, err := r.readItem(ctx, id)
	if err != nil {
		return record{}, err
	}
	value := *saved
	value.Item = copyItem(value.Item)
	return value, nil
}

// cachedRecord returns an immutable record. Callers validate the directory
// and item ID, and must copy any mutable fields they publish or change.
func (r *Repository) cachedRecord(ctx context.Context, id string, buf *[]byte) (*record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Both callers validated this ID as 64 lower-case hexadecimal bytes.
	path := r.itemDirs[len(r.itemDirs)-1] + string(filepath.Separator) + id + ".json"
	version, regular, err := privatefile.LstatVersion(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil || !regular {
		return nil, ErrUnavailable
	}
	r.cacheMu.RLock()
	cached := r.cache[id]
	r.cacheMu.RUnlock()
	if cached.version.Matches(version) {
		return cached.record, nil
	}
	var saved record
	opened, err := r.readBufferedRecord(ctx, path, &saved, buf)
	if err != nil {
		return nil, err
	}
	// Never turn a recent, untrusted timestamp into reusable evidence
	// just because decoding or receipt recovery took a long time.
	if !version.Matches(privatefile.VersionOf(opened)) {
		version = privatefile.Version{}
	}
	return r.projectItem(ctx, id, &saved, version)
}

func (r *Repository) projectItem(ctx context.Context, id string, saved *record, version privatefile.Version) (*record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	i := saved.Item
	if i.ID != id || i.Revision < 1 || i.Generation < 1 || !validID(saved.Fingerprint) || i.State == "" || i.Email == "" || !operationPattern.MatchString(saved.MaterialOp) {
		return nil, ErrUnavailable
	}
	if saved.Schema != 3 && (!i.RemovalRequestedAt.IsZero() || !i.RemovedAt.IsZero()) ||
		!i.RemovedAt.IsZero() && i.RemovedAt.Before(i.RemovalRequestedAt) {
		return nil, ErrUnavailable
	}
	switch saved.Schema {
	case 1:
		if saved.ManualClaimFrom != "" {
			return nil, ErrUnavailable
		}
	case 2:
		if i.State != "claimed" || !manualClaimable(saved.ManualClaimFrom) {
			return nil, ErrUnavailable
		}
	case 3:
		if saved.ManualClaimFrom != "" || i.RemovalRequestedAt.IsZero() {
			return nil, ErrUnavailable
		}
	default:
		return nil, ErrUnavailable
	}
	// Upgrade the read projection without a separate migration write. The next
	// ordinary item commit persists it under the same revision check and lease.
	// The legacy rejection projection also depends on a separately published
	// receipt, including whether its directory can be synced. The item version
	// alone can never certify this projection, even when the receipt is absent.
	needsReceipt := i.State == "quarantined" && (i.Code == "management_denied" || i.Code == "management_locked") && i.RemovalRequestedAt.IsZero()
	if needsReceipt {
		r.restoreRejectedUpload(ctx, saved)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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
	if !needsReceipt && version.Inode != 0 {
		r.cacheMu.Lock()
		if r.cache == nil {
			r.cache = make(map[string]cachedRecord)
		}
		r.cache[saved.Item.ID] = cachedRecord{version, saved}
		r.cacheMu.Unlock()
	}
	return saved, nil
}
func (r *Repository) Get(ctx context.Context, id string) (Item, error) {
	return r.get(ctx, id, true)
}

// GetState uses the detail read's identity and durability checks but does
// not copy the journal for a client that only needs to recheck a selection.
func (r *Repository) GetState(ctx context.Context, id string) (Item, error) {
	return r.get(ctx, id, false)
}

func (r *Repository) get(ctx context.Context, id string, history bool) (Item, error) {
	saved, err := r.readItem(ctx, id)
	if err != nil {
		return Item{}, err
	}
	item := saved.Item
	if !item.RemovalRequestedAt.IsZero() {
		// A visible final rename can precede a failed directory flush. Readback
		// must confirm that entry before reporting deletion as settled to the UI.
		if err := r.syncDirectory(r.itemDirs[len(r.itemDirs)-1]); err != nil {
			return Item{}, ErrUncertain
		}
	}
	if !history {
		item.History = nil
	}
	item.Actions = item.ActionsForLocalMaterial()
	return copyItem(item), nil
}
func (r *Repository) save(ctx context.Context, saved record, state, code string) (Item, error) {
	item := &saved.Item
	item.State, item.Code, item.Revision = state, code, item.Revision+1
	at := r.clock()
	if state == "claimed" && code == "CLAIMED" {
		item.LastClaimAt = at
	}
	item.Actions = LocalActions{}
	event := item.event(at, state, code)
	if state == "accepted" {
		event.UploadedAt, event.UploadTimeSource = item.UploadedAt, item.UploadTimeSource
	}
	if event.importReservation() {
		event.BatchID, event.FileIndex, event.ItemIndex = item.BatchID, item.FileIndex, item.ItemIndex
	}
	item.History = append(item.History, event)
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
	return r.currentMaterial(ctx, rec)
}

// readMaterial authenticates the envelope, including the generation and
// operation. Older versions could still seal a restored grant under the
// previous owner's ID even after an email change. Check the canonical
// fields written by every v1 importer before exposing or using a grant.
// Rotation keeps Source at the original generation; only Current carries
// the active token fingerprint.
func (r *Repository) currentMaterial(ctx context.Context, rec record) (Material, error) {
	i := rec.Item
	m, err := r.readMaterial(ctx, i.ID, i.Generation, rec.MaterialOp)
	if err != nil {
		return Material{}, err
	}
	var current struct {
		Credentials struct {
			Access    string `json:"access_token"`
			Refresh   string `json:"refresh_token"`
			Client    string `json:"client_id"`
			User      string `json:"chatgpt_user_id"`
			Workspace string `json:"chatgpt_account_id"`
			Email     string `json:"email"`
		} `json:"credentials"`
	}
	if json.Unmarshal(m.Current, &current) != nil {
		return Material{}, ErrDecrypt
	}
	c := current.Credentials
	owner := Item{ClientID: c.Client, UserID: c.User, Workspace: c.Workspace, Email: c.Email}
	if m.Format != i.Source || !sameImportOwner(i, owner) || c.Access == "" || c.Refresh == "" ||
		hashParts("grant-v1", c.Access, c.Refresh) != rec.Fingerprint || IdentityID(i.ClientID, i.UserID, i.Workspace, i.Email) != i.ID {
		return Material{}, ErrConflict
	}
	return m, nil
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
