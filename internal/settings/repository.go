// Package settings stores private console configuration independently of
// account credentials and operation recovery evidence. Saving a preference
// never starts a login, provider request, monitor or upload.
package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/privatestate"
)

type Scope string

const (
	SMS            Scope = "sms"
	Mail           Scope = "mail"
	Sub2API        Scope = "sub2api"
	Proxy          Scope = "proxy"
	maxConfigBytes       = 256 << 10
	purpose              = "console-settings-v1"
)

var (
	ErrInvalid     = errors.New("SETTINGS_INVALID: 配置范围、版本或内容无效")
	ErrBusy        = errors.New("配置正在由其他操作使用，本次未更改配置，请稍后重试")
	ErrConflict    = errors.New("SETTINGS_CONFLICT: 服务端配置已变化，请明确重新读取后再保存；浏览器配置仍保留")
	ErrUnavailable = errors.New("SETTINGS_UNAVAILABLE: 受保护的配置存储不可用，未清除浏览器配置")
	ErrUncertain   = errors.New("SETTINGS_UNCERTAIN: 配置保存结果待核实，未清除浏览器配置；请先读取并确认保存结果")
)

// Snapshot.Config is private. It may only be returned by authenticated,
// no-store endpoints, and must never enter ordinary logs or public projections.
type Snapshot struct {
	Version  int             `json:"version"`
	Scope    Scope           `json:"scope"`
	Revision int64           `json:"revision"`
	Config   json.RawMessage `json:"config"`
}

type Repository struct {
	root      string
	registry  *privatestate.Registry
	available bool
	read      func(context.Context, string, string, int64) ([]byte, privatestate.Binding, error)
	write     func(context.Context, string, string, string, string, any) error
	syncDir   func(string) error
	sub2      struct {
		sync.Mutex
		seen     atomic.Bool // Presence survives a failed decryption or a later removal.
		revision int64
		pending  bool
		file     privatefile.Version
	}
}

func New(root string, protector credentials.StateProtector) *Repository {
	r := &Repository{registry: privatestate.NewRegistry(), syncDir: privatefile.SyncDirectory}
	absolute, err := filepath.Abs(root)
	if root == "" || err != nil {
		return r
	}
	r.root = absolute
	if r.registry.Require(absolute) != nil {
		return r
	}
	r.available = r.registry.Register(absolute, protector) == nil
	r.read, r.write = r.registry.ReadJSONWithBinding, r.registry.WriteJSON
	return r
}

func (r *Repository) Available() bool { return r != nil && r.available }

func validScope(scope Scope) bool {
	switch scope {
	case SMS, Mail, Sub2API, Proxy:
		return true
	}
	return false
}
func (r *Repository) path(scope Scope) string {
	return filepath.Join(r.root, "console-settings", string(scope)+".json")
}

// FileInfo identifies a protected snapshot without opening its contents.
// Even a process lacking the platform key can distinguish legacy installations
// without a saved document from an existing document it cannot decrypt.
func (r *Repository) FileInfo(scope Scope) (os.FileInfo, error) {
	if !validScope(scope) || r == nil || r.root == "" {
		return nil, ErrUnavailable
	}
	info, err := os.Lstat(r.path(scope))
	if err == nil && scope == Sub2API {
		r.sub2.seen.Store(true)
	}
	if err == nil && !info.Mode().IsRegular() {
		return nil, ErrUnavailable
	}
	return info, err
}
func identity(scope Scope) string { return "console-settings/" + string(scope) }

func (r *Repository) Load(ctx context.Context, scope Scope) (Snapshot, error) {
	if !validScope(scope) {
		return Snapshot{}, ErrInvalid
	}
	if scope == Sub2API && r != nil && !r.sub2.seen.Load() {
		// A private recovery view may be the first to observe the file,
		// even on a host where the protector is not currently available.
		_, _ = r.FileInfo(scope)
	}
	if !r.Available() {
		return Snapshot{}, ErrUnavailable
	}
	return r.load(ctx, scope)
}

// Sub2Review reports only barriers already known to this process. A private
// read must not synchronize a directory, clear a pending confirmation, or
// certify a connection for use. HoldRevision checks again at admission.
func (r *Repository) Sub2Review(revision int64) (needsConfirmation, needsReplacement bool) {
	r.sub2.Lock()
	defer r.sub2.Unlock()
	return r.sub2ReviewLocked(revision)
}

func (r *Repository) sub2ReviewLocked(revision int64) (needsConfirmation, needsReplacement bool) {
	state := &r.sub2
	return revision == state.revision && state.pending, revision < state.revision || revision == 0 && state.seen.Load()
}

// An absent preference uses the local defaults. An existing document that the
// server cannot read is a configuration error, not a request to use defaults.
func (repo *Repository) LoadOptional(ctx context.Context, scope Scope) (json.RawMessage, error) {
	if !validScope(scope) {
		return nil, ErrInvalid
	}
	if repo == nil || repo.root == "" {
		return nil, nil
	}
	if !repo.Available() {
		if _, err := repo.FileInfo(scope); errors.Is(err, os.ErrNotExist) && (scope != Sub2API || !repo.sub2.seen.Load()) {
			return nil, nil
		}
		return nil, ErrUnavailable
	}
	snapshot, err := repo.loadForUse(ctx, scope, 0)
	if err != nil || snapshot.Revision == 0 {
		return nil, err
	}
	return snapshot.Config, nil
}

// HoldRevision binds an explicit process application to the saved generation.
// The caller keeps this scope's same OS lease used by Save/Confirm until its
// local configuration update finishes; checking then releasing before applying
// would allow another browser or process to publish a newer generation.
func (r *Repository) HoldRevision(ctx context.Context, scope Scope, revision int64) (Snapshot, func() error, error) {
	if !validScope(scope) || revision < 1 {
		return Snapshot{}, nil, ErrInvalid
	}
	if !r.Available() {
		return Snapshot{}, nil, ErrUnavailable
	}
	release, err := r.acquire(scope)
	if err != nil {
		return Snapshot{}, nil, err
	}
	snapshot, err := r.loadForUse(ctx, scope, revision)
	if err != nil {
		_ = release()
		return Snapshot{}, nil, err
	}
	return snapshot, release, nil
}

// Load remains available to recover an uncertain save. Applying a particular
// revision (already leased) and using the optional inventory connection must
// additionally prove publication of the exact protected Sub2API document.
func (r *Repository) loadForUse(ctx context.Context, scope Scope, expected int64) (Snapshot, error) {
	var before os.FileInfo
	var version privatefile.Version
	if scope == Sub2API {
		info, err := r.FileInfo(scope)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Snapshot{}, ErrUnavailable
		}
		before = info
		if before != nil {
			version = privatefile.VersionOf(before)
		}
	}
	saved, err := r.load(ctx, scope)
	if err != nil {
		return Snapshot{}, err
	}
	if expected != 0 && saved.Revision != expected {
		return Snapshot{}, ErrConflict
	}
	if scope != Sub2API {
		return saved, nil
	}

	state := &r.sub2
	state.Lock()
	defer state.Unlock()
	if pending, replace := r.sub2ReviewLocked(saved.Revision); pending || replace {
		return Snapshot{}, ErrUncertain
	}
	if saved.Revision == 0 && before == nil {
		return saved, nil // Only installations without protected settings may use legacy defaults.
	}
	if before == nil || saved.Revision == 0 || !r.sameSub2File(before, version) {
		return Snapshot{}, ErrUncertain
	}
	if !state.file.Matches(version) {
		// First use after restart or replacement by another process. A
		// writer may have published the file but not yet confirmed it.
		if expected == 0 {
			release, err := r.acquire(scope)
			if err != nil {
				return Snapshot{}, err
			}
			defer release()
		}
		if r.syncDir(filepath.Dir(r.path(scope))) != nil || !r.sameSub2File(before, version) {
			return Snapshot{}, ErrUncertain
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return Snapshot{}, ctx.Err()
	}
	state.file = version
	return saved, nil
}

// On filesystems without a reusable version, bind only this single read and
// flush to the same file. A subsequent use must always verify it again.
func (r *Repository) sameSub2File(before os.FileInfo, version privatefile.Version) bool {
	after, err := r.FileInfo(Sub2API)
	return err == nil && os.SameFile(before, after) && before.Mode() == after.Mode() && before.Size() == after.Size() &&
		before.ModTime().Equal(after.ModTime()) && (version.Inode == 0 || version.Matches(privatefile.VersionOf(after)))
}

// Called under the publication lease. Retain only generation metadata, never
// the protected configuration. A locally uncertain result needs an explicit
// Confirm or a later successful save, even if a private read already succeeds.
func (r *Repository) publication(saved Snapshot, err error) (Snapshot, error) {
	if saved.Scope != Sub2API {
		return saved, err
	}
	state := &r.sub2
	state.Lock()
	defer state.Unlock()
	state.revision, state.pending, state.file = saved.Revision, err != nil, privatefile.Version{}
	if err == nil {
		if info, statErr := r.FileInfo(Sub2API); statErr == nil {
			state.file = privatefile.VersionOf(info)
		}
	}
	return saved, err
}

func (r *Repository) load(ctx context.Context, scope Scope) (Snapshot, error) {
	raw, binding, err := r.read(ctx, r.path(scope), purpose, maxConfigBytes+4096)
	if errors.Is(err, os.ErrNotExist) {
		return Snapshot{Version: 1, Scope: scope, Config: json.RawMessage("null")}, nil
	}
	if err != nil {
		return Snapshot{}, ErrUnavailable
	}
	if scope == Sub2API {
		r.sub2.seen.Store(true)
	}
	var saved Snapshot
	if json.Unmarshal(raw, &saved) != nil || saved.Version != 1 || saved.Scope != scope || saved.Revision < 1 ||
		binding.Schema != privatestate.Schema || binding.Identity != privatestate.Identity(identity(scope)) || binding.Operation != strconv.FormatInt(saved.Revision, 10) || validateConfig(saved.Config) != nil {
		return Snapshot{}, ErrUnavailable
	}
	if scope == Sub2API {
		// Even a private recovery read can establish that a previous
		// connection is obsolete. It never certifies the current file or
		// clears an outstanding confirmation of this same generation.
		state := &r.sub2
		state.Lock()
		if saved.Revision > state.revision {
			state.revision, state.pending, state.file = saved.Revision, false, privatefile.Version{}
		}
		state.Unlock()
	}
	return saved, nil
}

func validateConfig(raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || len(raw) > maxConfigBytes || raw[0] != '{' || authmaterial.ValidateUnambiguousJSON(raw) != nil {
		return ErrInvalid
	}
	return nil
}

// Save uses a per-root, per-scope OS lease and reads the current revision while
// holding it. Two browser tabs or two local processes cannot silently replace
// each other's configuration. Unknown fields and explicit zero values survive.
func (r *Repository) Save(ctx context.Context, scope Scope, revision int64, config json.RawMessage) (Snapshot, error) {
	if !validScope(scope) || revision < 0 || revision == math.MaxInt64 || validateConfig(config) != nil {
		return Snapshot{}, ErrInvalid
	}
	if !r.Available() {
		return Snapshot{}, ErrUnavailable
	}
	release, err := r.acquire(scope)
	if err != nil {
		return Snapshot{}, err
	}
	defer release()
	current, err := r.load(ctx, scope)
	if err != nil {
		return Snapshot{}, err
	}
	if current.Revision != revision {
		return Snapshot{}, ErrConflict
	}
	next := Snapshot{Version: 1, Scope: scope, Revision: revision + 1, Config: append(json.RawMessage(nil), config...)}
	if err := r.write(ctx, r.path(scope), purpose, identity(scope), strconv.FormatInt(next.Revision, 10), next); err != nil {
		if errors.Is(err, privatefile.ErrDurabilityUncertain) {
			return r.publication(next, ErrUncertain)
		}
		return Snapshot{}, ErrUnavailable
	}
	// A write receipt alone is not sufficient to remove the browser's only
	// copy. Require decryption and complete configuration readback first.
	readback, err := r.load(ctx, scope)
	if err != nil || !equal(next, readback) {
		return r.publication(next, ErrUncertain)
	}
	return r.publication(readback, nil)
}

// Confirm only completes local durability/readback after an unknown save. It
// never resends an external request or replaces the configuration.
func (r *Repository) Confirm(ctx context.Context, scope Scope, revision int64) (Snapshot, error) {
	if !validScope(scope) || revision < 1 {
		return Snapshot{}, ErrInvalid
	}
	if !r.Available() {
		return Snapshot{}, ErrUnavailable
	}
	release, err := r.acquire(scope)
	if err != nil {
		return Snapshot{}, err
	}
	defer release()
	saved, err := r.load(ctx, scope)
	if err != nil {
		return Snapshot{}, err
	}
	if saved.Revision != revision {
		return Snapshot{}, ErrConflict
	}
	if scope == Sub2API {
		// A restored older document requires an explicit new Save. Merely
		// confirming it cannot undo a more recent connection decision.
		r.sub2.Lock()
		stale := revision < r.sub2.revision
		r.sub2.Unlock()
		if stale {
			return Snapshot{}, ErrConflict
		}
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if err := r.syncDir(filepath.Dir(r.path(scope))); err != nil {
		return r.publication(saved, ErrUncertain)
	}
	checked, err := r.load(ctx, scope)
	if err != nil || !equal(saved, checked) {
		return r.publication(saved, ErrUncertain)
	}
	return r.publication(checked, nil)
}

func equal(a, b Snapshot) bool {
	var left, right bytes.Buffer
	return a.Version == b.Version && a.Scope == b.Scope && a.Revision == b.Revision &&
		json.Compact(&left, a.Config) == nil && json.Compact(&right, b.Config) == nil && bytes.Equal(left.Bytes(), right.Bytes())
}

func (r *Repository) acquire(scope Scope) (func() error, error) {
	rootIdentity, err := accountlock.DirectoryIdentity(r.root)
	if err != nil {
		return nil, ErrUnavailable
	}
	// Resolve aliases only for coordination. The original root still governs
	// protected reads/writes, including rejection of a symlink at that root.
	key := rootIdentity + "/" + string(scope)
	release, err := accountlock.Acquire("https://console-settings.invalid", key)
	if errors.Is(err, accountlock.ErrBusy) {
		return nil, ErrBusy
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	return release, nil
}
