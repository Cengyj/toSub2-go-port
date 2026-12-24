// Package recyclebin owns the persisted retention policy and local cleanup loop.
// Account archival and irreversible deletion remain in the jobs transaction.
package recyclebin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/store"
)

const settingsFile = "recycle-bin-settings.json"

var ErrConflict = errors.New("回收站设置已被其他页面修改，请重新读取")
var ErrClosed = errors.New("回收站服务正在关闭")
var ErrUncertain = errors.New("回收站设置保存结果待核实，当前进程已暂停自动到期清理；请修复存储后重新确认保存，勿立即重启")
var ErrPersistence = errors.New("回收站设置未保存，请检查本地存储后重试")
var errInvalidPolicy = errors.New("回收站设置格式无效，未启用自动清理")

type Settings struct {
	SchemaVersion      int    `json:"schemaVersion"`
	Revision           uint64 `json:"revision"`
	RetentionDays      int    `json:"retentionDays"`
	PersistenceWarning string `json:"persistenceWarning,omitempty"`
}
type Status struct {
	Running    bool       `json:"running"`
	LastRunAt  *time.Time `json:"lastRunAt,omitempty"`
	LastError  string     `json:"lastError,omitempty"`
	LastPurged int        `json:"lastPurged"`
}

// Repository allows the scheduler to be exercised without any real accounts.
type Repository interface {
	// ListTrashForSweep returns unique entries in TrashSweepEntry.Compare order.
	ListTrashForSweep() []jobs.TrashSweepEntry
	HasAnyTrash(ids ...string) bool
	PurgeTrash(context.Context, []string) (int, error)
}
type Service struct {
	mu              sync.Mutex
	gate            chan struct{}
	nextSweep       jobs.TrashSweepEntry // position only, owned by gate
	disk            *store.Store
	repo            Repository
	settings        Settings
	status          Status
	statusErrorIDs  []string
	uncertain       bool
	closed          bool
	automaticPaused bool
	cancel          context.CancelFunc
	done            chan struct{}
	wake            chan struct{}
	writeSettings   func(context.Context, Settings) error
}

func New(root string, repo Repository) (*Service, error) {
	if repo == nil {
		return nil, errors.New("回收站仓库不可用")
	}
	disk, err := store.New(root)
	if err != nil {
		return nil, err
	}
	settings, err := readPolicy(context.Background(), disk, true)
	if store.IsNotFound(err) {
		settings = Settings{SchemaVersion: 1, Revision: 1}
	} else if err != nil {
		return nil, fmt.Errorf("读取回收站设置失败: %w", err)
	}
	settings.PersistenceWarning = ""
	s := &Service{disk: disk, repo: repo, settings: settings, gate: make(chan struct{}, 1), wake: make(chan struct{}, 1)}
	s.writeSettings = func(ctx context.Context, value Settings) error {
		return disk.WriteJSON(ctx, settingsFile, value)
	}
	return s, nil
}

// A decoder can stop at a syntax error before discovering a read failure.
// Only a complete, bounded read can establish that a policy is malformed.
// After the initial lookup, disappearance is a new conflict, not absence.
func readPolicyFile(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, store.ErrSourceChanged
	}
	file, err := os.Open(path)
	if store.IsNotFound(err) {
		return nil, store.ErrSourceChanged
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) {
		return nil, store.ErrSourceChanged
	}
	raw, err := privatefile.ReadSized(file, opened.Size(), int(store.DefaultJSONLimit), nil)
	if err != nil {
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, after) || opened.Size() != after.Size() || !opened.ModTime().Equal(after.ModTime()) {
		return nil, store.ErrSourceChanged
	}
	return raw, ctx.Err()
}

// A duplicate field or case alias must not turn a disabled policy into a
// deletion order. Only legacy reads may default omitted days to zero. Schema
// and revision never get defaults in an existing document.
func readPolicy(ctx context.Context, disk *store.Store, allowOmittedDays bool) (Settings, error) {
	raw, err := readPolicyFile(ctx, disk.Path(settingsFile))
	if err != nil {
		return Settings{}, err
	}
	var policy Settings
	if !allowOmittedDays {
		policy.RetentionDays = -1
	}
	if authmaterial.DecodeMetadata(raw, &policy) != nil || policy.SchemaVersion != 1 || policy.Revision == 0 ||
		policy.RetentionDays < 0 || policy.RetentionDays > 3650 {
		return Settings{}, errInvalidPolicy
	}
	return policy, nil
}

func (s *Service) Settings() Settings { s.mu.Lock(); defer s.mu.Unlock(); return s.settings }
func (s *Service) Status() Status {
	s.mu.Lock()
	out := s.status
	errorIDs := append([]string(nil), s.statusErrorIDs...)
	if out.LastRunAt != nil {
		at := *out.LastRunAt
		out.LastRunAt = &at
	}
	s.mu.Unlock()
	// Manual cleanup or restore can resolve a record failure before the next
	// scheduled sweep. Reconcile this read without rewriting newer status or
	// holding the service mutex while acquiring the repository's locks.
	if out.LastError != "" && len(errorIDs) > 0 && !s.repo.HasAnyTrash(errorIDs...) {
		out.LastError = ""
	}
	return out
}
func (s *Service) lock(ctx context.Context) error {
	select {
	case s.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			s.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Service) unlock() { <-s.gate }
func (s *Service) Update(ctx context.Context, requested Settings) (Settings, error) {
	if requested.SchemaVersion != 1 || requested.RetentionDays < 0 || requested.RetentionDays > 3650 {
		return s.Settings(), errors.New("保留天数必须是 0–3650 的整数，0 表示关闭自动清理")
	}
	if err := s.lock(ctx); err != nil {
		return s.Settings(), err
	}
	defer s.unlock()
	s.mu.Lock()
	if s.closed {
		out := s.settings
		s.mu.Unlock()
		return out, ErrClosed
	}
	if requested.Revision != s.settings.Revision {
		out := s.settings
		s.mu.Unlock()
		return out, ErrConflict
	}
	if requested.RetentionDays == s.settings.RetentionDays && !s.uncertain {
		out := s.settings
		s.mu.Unlock()
		return out, nil
	}
	if s.settings.Revision == ^uint64(0) {
		out := s.settings
		s.mu.Unlock()
		return out, ErrConflict
	}
	next := Settings{SchemaVersion: 1, Revision: s.settings.Revision + 1, RetentionDays: requested.RetentionDays}
	repair := s.uncertain
	s.mu.Unlock()
	visible, err := s.persistSettings(ctx, next, repair)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		if errors.Is(err, ErrUncertain) || errors.Is(err, ErrConflict) {
			s.settings = visible
			s.settings.PersistenceWarning = ErrUncertain.Error()
			s.uncertain = true
		}
		return s.settings, err
	}
	s.settings = next
	s.uncertain = false
	s.wakeAutomaticLocked()
	return next, nil
}

func (s *Service) persistSettings(ctx context.Context, next Settings, repair bool) (Settings, error) {
	// After an unconfirmed write, a newer policy can become readable while
	// storage is being repaired. Require the user to review that version.
	if repair {
		current, err := readPolicy(ctx, s.disk, true)
		if err != nil && !store.IsNotFound(err) && !errors.Is(err, errInvalidPolicy) {
			// Reject this attempt before writing. The earlier unconfirmed
			// revision and its automatic cleanup pause remain in force.
			return Settings{}, ErrPersistence
		}
		if err == nil && current.Revision >= next.Revision {
			return current, ErrConflict
		}
	}
	if err := s.writeSettings(ctx, next); err != nil {
		if errors.Is(err, store.ErrDurabilityUncertain) {
			return next, ErrUncertain
		}
		return Settings{}, ErrPersistence
	}
	// Finish local verification even if the browser disconnected after the
	// replacement. A newly written zero must be present, not missing or null.
	stored, err := readPolicy(context.WithoutCancel(ctx), s.disk, false)
	if err != nil || stored != next {
		if err == nil && stored.Revision > next.Revision {
			return stored, ErrUncertain
		}
		return next, ErrUncertain
	}
	return stored, nil
}

// Startup, a new policy and leaving maintenance share one pending check.
// A no-op application of the startup maintenance state must not enqueue a
// second full batch.
func (s *Service) wakeAutomaticLocked() {
	if s.done == nil || s.automaticPaused || s.closed {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// ExpiresAt deliberately uses elapsed UTC days, independent of request timezones.
// A policy change applies to existing entries from their original deletion time.
func ExpiresAt(entry *jobs.TrashEntry, days int) *time.Time {
	if entry == nil {
		return nil
	}
	expiry, ok := expiryTime(entry.DeletedAt, days)
	if !ok {
		return nil
	}
	return &expiry
}

func expiryTime(deletedAt time.Time, days int) (time.Time, bool) {
	if days <= 0 || deletedAt.IsZero() {
		return time.Time{}, false
	}
	return deletedAt.UTC().Add(time.Duration(days) * 24 * time.Hour), true
}

// A single precedence order decides whether the sweep may continue, which
// public diagnostic to show and whether removing the record can resolve it.
// Concrete failures must survive a joined busy or stale-snapshot error.
func classifySweepFailure(err error) (stage error, message string, recordScoped bool) {
	for _, global := range []error{ErrUncertain, jobs.ErrTrashUncertain, jobs.ErrTrashPersistence} {
		if errors.Is(err, global) {
			return global, global.Error(), false
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded, "本轮自动清理已超时，未完成的记录将在下次自动检查时继续处理", false
	case errors.Is(err, context.Canceled):
		return context.Canceled, "本轮自动清理已中断，未完成的记录仍保留，后续自动检查会继续处理", false
	}
	stage = jobs.TrashCleanupStage(err)
	switch stage {
	case nil:
		return nil, "回收站清理未完成；请查看记录详情，核对本地存储或凭据服务后重试", false
	case jobs.ErrTrashNotFound:
		return stage, "回收记录已变化，请刷新列表核对后等待下次自动检查", true
	case jobs.ErrTrashBusy:
		return stage, "部分回收记录正由其他操作处理，将在下次自动检查时重试", true
	}
	return stage, stage.Error(), stage != jobs.ErrTrashInspection
}

func (s *Service) Sweep(ctx context.Context, now time.Time) error {
	return s.sweep(ctx, now, nil)
}

func (s *Service) sweep(ctx context.Context, now time.Time, ticks <-chan time.Time) (sweepErr error) {
	if err := s.lock(ctx); err != nil {
		return err
	}
	defer s.unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}
	if s.automaticPaused {
		s.mu.Unlock()
		return nil
	}
	if ticks != nil {
		// A tick can wait behind a policy save. At admission one snapshot
		// covers both triggers. A later change still wakes a separate sweep.
		select {
		case <-s.wake:
		default:
		}
		select {
		case <-ticks:
		default:
		}
		now = time.Now()
	}
	policy := s.settings
	uncertain := s.uncertain
	s.status.Running = true
	s.mu.Unlock()
	purged := 0
	var errorIDs, busyIDs []string
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		at := now.UTC()
		s.status.Running = false
		s.status.LastRunAt = &at
		s.status.LastPurged = purged
		s.status.LastError = ""
		s.statusErrorIDs = nil
		if sweepErr != nil {
			_, message, recordScoped := classifySweepFailure(sweepErr)
			s.status.LastError = message
			if recordScoped {
				s.statusErrorIDs = append([]string(nil), errorIDs...)
			}
		}
	}()
	if uncertain {
		return ErrUncertain
	}
	// A fresh snapshot supplies all eligibility. The first unvisited key
	// survives insertions at the head. If removed, start with its successor.
	entries := s.repo.ListTrashForSweep()
	start, attempted := 0, 0
	if s.nextSweep.ID != "" {
		start, _ = slices.BinarySearchFunc(entries, s.nextSweep, jobs.TrashSweepEntry.Compare)
		s.nextSweep = jobs.TrashSweepEntry{}
	}
	for i := range entries {
		entry := entries[(start+i)%len(entries)]
		if err := ctx.Err(); err != nil {
			s.nextSweep = entry
			return err
		}
		if attempted >= 20 {
			s.nextSweep = entry
			break
		}
		// A committed purge is irreversible and resumable even if expiry is disabled.
		if entry.State != jobs.TrashStatePurging {
			expiry, ok := expiryTime(entry.DeletedAt, policy.RetentionDays)
			if entry.State != jobs.TrashStateTrashed || !ok || now.Before(expiry) {
				continue
			}
		}
		s.mu.Lock()
		paused := s.automaticPaused || s.closed
		s.mu.Unlock()
		if paused {
			s.nextSweep = entry
			break
		}
		attempted++
		count, err := s.repo.PurgeTrash(ctx, []string{entry.ID})
		purged += count
		if err == nil {
			continue
		}
		if ctx.Err() != nil && !errors.Is(err, ctx.Err()) {
			err = errors.Join(err, ctx.Err())
		}
		stage, _, _ := classifySweepFailure(err)
		if stage == jobs.ErrTrashNotFound && !s.repo.HasAnyTrash(entry.ID) {
			continue
		}
		if stage == jobs.ErrTrashBusy {
			busyIDs = append(busyIDs, entry.ID)
			continue
		}
		// A failure reported for one account can affect shared storage.
		// Do not mark further entries purging until this position is rechecked.
		s.nextSweep = entry
		errorIDs = []string{entry.ID}
		return err
	}
	if len(busyIDs) > 0 {
		errorIDs = busyIDs
		return jobs.ErrTrashBusy
	}
	return nil
}
func (s *Service) Start(parent context.Context) {
	s.mu.Lock()
	if s.closed || s.done != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.done = make(chan struct{})
	done := s.done
	s.wakeAutomaticLocked()
	s.mu.Unlock()
	go func() {
		defer close(done)
		timer := time.NewTicker(time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-s.wake:
			}
			sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_ = s.sweep(sweepCtx, time.Time{}, timer.C)
			cancel()
		}
	}()
}

// PauseAutomatic preserves the retention policy while maintenance drains an
// already admitted purge. Sweep checks the flag before admitting another item.
func (s *Service) PauseAutomatic(paused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if paused != s.automaticPaused {
		s.automaticPaused = paused
		s.wakeAutomaticLocked()
	}
}
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// The background loop is not the only owner of local side effects:
	// Update and an explicit Sweep also hold gate. Do not report a clean
	// shutdown while an already-admitted write or purge is still running.
	// closed prevents queued callers from starting work after this barrier.
	if err := s.lock(ctx); err != nil {
		return err
	}
	s.unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
