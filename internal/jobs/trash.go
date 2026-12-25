package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
)

const (
	TrashStateTrashed = "trashed"
	TrashStatePurging = "purging"
)

var (
	ErrAccountInTrash         = errors.New("账号已在回收站，请先恢复或永久删除后再导入")
	ErrTrashPersistence       = errors.New("回收站变更保存失败，请检查数据目录后重试")
	ErrTrashUncertain         = errors.New("回收站变更已写入，但持久性尚未确认；请修复存储后重新确认，勿立即重启")
	ErrTrashPurging           = errors.New("账号已开始永久删除，不能恢复；请重试完成清理")
	ErrTrashNotFound          = errors.New("回收记录已变化或已处理，请刷新后核对")
	ErrTrashAccountScope      = errors.New("账号确认范围不完整或重复，请重新选择")
	ErrTrashAccountChanged    = errors.New("选中的账号已变化，请刷新账号列表后重新确认")
	ErrTrashBusy              = errors.New("账号正在执行其他操作，暂时无法处理，请稍后重试")
	ErrTrashConflict          = errors.New("回收记录与其他账号数据存在冲突，已停止清理，请核对账号记录")
	ErrTrashInspection        = errors.New("账号历史文件检查未完成，请检查本地数据目录后重试")
	ErrTrashLocalCleanup      = errors.New("关联账号数据清理未完成，待清理记录已保留")
	ErrTrashDirectoryCleanup  = errors.New("账号本地文件删除未完成，请检查数据目录权限后重试")
	ErrTrashCredentialCleanup = errors.New("安全凭据清理未完成，请检查系统凭据服务后重试")
	ErrTrashInsightCleanup    = errors.New("账号用量缓存清理未完成，请检查用量缓存存储后重试")
	ErrTrashQualityCleanup    = errors.New("模型检测缓存清理未完成，请检查模型检测缓存存储后重试")
	ErrTrashSMSCleanup        = errors.New("短信账号数据清理未完成，请检查本地短信数据存储后重试")
)

// TrashCleanupFailure preserves machine-readable causes while keeping private
// paths, account identifiers and credential-service output out of public errors.
// Callers may select only a known, fixed stage; arbitrary stage text is ignored.
func TrashCleanupFailure(stage error, cause error) error {
	switch stage {
	case ErrTrashNotFound, ErrTrashBusy, ErrTrashConflict, ErrTrashInspection,
		ErrTrashLocalCleanup, ErrTrashDirectoryCleanup, ErrTrashCredentialCleanup,
		ErrTrashInsightCleanup, ErrTrashQualityCleanup, ErrTrashSMSCleanup:
	default:
		stage = ErrTrashLocalCleanup
	}
	return &jobStageError{stage: stage, cause: cause}
}

// TrashCleanupStage chooses the public cause for a record, its HTTP receipt
// and automatic cleanup. A concrete failure can coexist with a busy hook,
// for example when its directory changed. The generic cleanup wrapper alone
// must not hide retryable contention. Callers handle durability and context
// failures separately, since they can affect the entire operation.
func TrashCleanupStage(err error) error {
	for _, stage := range []error{
		ErrTrashInspection, ErrTrashConflict, ErrTrashInsightCleanup, ErrTrashQualityCleanup,
		ErrTrashSMSCleanup, ErrTrashDirectoryCleanup, ErrTrashCredentialCleanup,
		ErrTrashNotFound, ErrTrashBusy, ErrTrashLocalCleanup,
	} {
		if errors.Is(err, stage) {
			return stage
		}
	}
	return nil
}

func trashHookFailure(err error) error {
	stage := TrashCleanupStage(err)
	if stage == ErrTrashNotFound {
		// Only the manager can establish that the group itself disappeared.
		stage = ErrTrashLocalCleanup
	}
	return TrashCleanupFailure(stage, err)
}

// TrashEntry retains an entire normalized-email history independently of the
// active scheduler. Private artifacts and credentials remain in their existing
// locations until an explicitly committed permanent purge.
type TrashEntry struct {
	ID             string     `json:"id"`
	Email          string     `json:"email"`
	DeletedAt      time.Time  `json:"deletedAt"`
	PurgeStartedAt *time.Time `json:"purgeStartedAt,omitempty"`
	State          string     `json:"state"`
	LastError      string     `json:"lastError,omitempty"`
	Jobs           []*Job     `json:"jobs"`
	// Private, durable IDs for which a retry requires positive ownership
	// evidence or a missing path. Older purges list only observed conflicts.
	directoryReview []string
}

// TrashSweepEntry is a scheduling hint. PurgeTrash rechecks the live entry
// and its ownership under the manager lock before committing a tombstone.
type TrashSweepEntry struct {
	ID        string
	DeletedAt time.Time
	State     string
}

func (entry *TrashEntry) sweepEntry() TrashSweepEntry {
	return TrashSweepEntry{ID: entry.ID, DeletedAt: entry.DeletedAt, State: entry.State}
}

// Compare orders the public list and sweep cursor by the same immutable keys.
func (entry TrashSweepEntry) Compare(other TrashSweepEntry) int {
	if order := other.DeletedAt.Compare(entry.DeletedAt); order != 0 {
		return order
	}
	return strings.Compare(entry.ID, other.ID)
}

// SetTrashPauseHook suspends local external ownership with the email gate held,
// before canceling any worker, without mu. Failure must leave data retained.
func (m *Manager) SetTrashPauseHook(h func(context.Context, []*Job) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.trashPauseHook = h
}

// SetTrashPurgeHook installs idempotent local cleanup for data owned outside
// jobs. It runs only after a durable purging tombstone and without mu held.
func (m *Manager) SetTrashPurgeHook(h func(context.Context, *TrashEntry) error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.trashPurgeHook = h
}

func (m *Manager) ListTrash() []*TrashEntry {
	m.mu.Lock()
	out := make([]*TrashEntry, 0, len(m.trash))
	for _, entry := range m.trash {
		out = append(out, publicTrashEntry(entry))
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].sweepEntry().Compare(out[j].sweepEntry()) < 0
	})
	return out
}

// ListTrashForSweep avoids copying and redacting every retained job and log
// when only the deletion time, state and ID are needed.
func (m *Manager) ListTrashForSweep() []TrashSweepEntry {
	m.mu.Lock()
	out := make([]TrashSweepEntry, 0, len(m.trash))
	for _, entry := range m.trash {
		out = append(out, entry.sweepEntry())
	}
	m.mu.Unlock()
	slices.SortFunc(out, TrashSweepEntry.Compare)
	return out
}

// HasAnyTrash checks a bounded set of trash IDs against current membership
// without producing another sorted snapshot or loading retained history.
func (m *Manager) HasAnyTrash(ids ...string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		if m.trash[id] != nil {
			return true
		}
	}
	return false
}

func (m *Manager) GetTrash(id string) (*TrashEntry, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.trash[id]
	if !ok {
		return nil, false
	}
	return publicTrashEntry(entry), true
}

// MatchesTrashJob rechecks the original group after a slow, unlocked history
// read. A later move of the same account belongs to a different group.
func (m *Manager) MatchesTrashJob(trashID string, expected *Job) bool {
	if expected == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if group := m.trash[trashID]; group != nil {
		for _, job := range group.Jobs {
			if job.MatchesAccountIdentity(expected.ID, expected.Email, expected.CreatedAt) {
				return true
			}
		}
	}
	return false
}

func publicTrashEntry(entry *TrashEntry) *TrashEntry {
	copy := *entry
	copy.directoryReview = nil
	if entry.PurgeStartedAt != nil {
		at := *entry.PurgeStartedAt
		copy.PurgeStartedAt = &at
	}
	copy.Jobs = make([]*Job, 0, len(entry.Jobs))
	for _, job := range entry.Jobs {
		copy.Jobs = append(copy.Jobs, SanitizeJobForPublic(job))
	}
	sort.Slice(copy.Jobs, func(i, j int) bool {
		if copy.Jobs[i].CreatedAt.Equal(copy.Jobs[j].CreatedAt) {
			return copy.Jobs[i].ID < copy.Jobs[j].ID
		}
		return copy.Jobs[i].CreatedAt.Before(copy.Jobs[j].CreatedAt)
	})
	return &copy
}

// RetainedAccountIDs includes trash so restart cannot prune caches while the
// account remains recoverable or permanent cleanup is incomplete.
func (m *Manager) RetainedAccountIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	set := make(map[string]struct{}, len(m.jobs))
	for id := range m.jobs {
		set[id] = struct{}{}
	}
	for _, entry := range m.trash {
		for _, job := range entry.Jobs {
			set[job.ID] = struct{}{}
		}
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (m *Manager) trashContainsLocked(id, email string) bool {
	key := emailKey(email)
	for _, entry := range m.trash {
		if key != "" && emailKey(entry.Email) == key {
			return true
		}
		if id != "" {
			for _, job := range entry.Jobs {
				if job.ID == id {
					return true
				}
			}
		}
	}
	return false
}

func (m *Manager) trashMutationAllowedLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.closing || m.rootCtx.Err() != nil {
		return errors.New("job manager is shutting down")
	}
	return nil
}

func (m *Manager) releaseTrashGates(emails map[string]bool, targets ...*Job) {
	m.mu.Lock()
	for key := range emails {
		delete(m.deleting, key)
	}
	for _, job := range targets {
		delete(m.trashArchives, job.ID)
	}
	if len(m.trashArchives) == 0 {
		m.trashArchives = nil
	}
	m.mu.Unlock()
	m.wakeScheduler()
}

func (m *Manager) verifyMoveArchivesLocked(ctx context.Context, targets []*Job) error {
	for _, job := range targets {
		if err := m.checkNoPurgeMarker(ctx, job.ID); err != nil {
			return err
		}
		if err := m.trashArchives[job.ID].verify(m, job); err != nil {
			return err
		}
	}
	return nil
}

// TrashAccountIdentity binds a directory selection to the visible record for
// an email. Changes to display metadata do not replace that record.
type TrashAccountIdentity struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"createdAt"`
}

// TrashMoveResult reports the exact history IDs admitted past the pause hook.
// Release their local gates even if a later step fails. Only a nonzero Moved
// count publishes a changed group, and a durability error remains unconfirmed.
type TrashMoveResult struct {
	Moved     int
	TargetIDs []string
}

// TrashAccounts stops and retains every record for each selected email. No
// private files or credentials are deleted. Active jobs and trash commit in one
// atomic metadata replacement before success becomes visible.
func (m *Manager) TrashAccounts(ctx context.Context, ids []string) (int, error) {
	move, err := m.TrashAccountsChecked(ctx, ids, nil)
	return move.Moved, err
}

// TrashAccountsChecked binds optional directory identities to the complete ID
// set. Legacy ID-only callers can still select any record in the email group.
func (m *Manager) TrashAccountsChecked(ctx context.Context, ids []string, accounts []TrashAccountIdentity) (TrashMoveResult, error) {
	var move TrashMoveResult
	var expected map[string]TrashAccountIdentity
	if accounts != nil {
		if len(accounts) == 0 || len(accounts) != len(ids) {
			return move, ErrTrashAccountScope
		}
		expected = make(map[string]TrashAccountIdentity, len(accounts))
		for _, account := range accounts {
			if _, exists := expected[account.ID]; exists || !safeAccountID(account.ID) || emailKey(account.Email) == "" {
				return move, ErrTrashAccountScope
			}
			expected[account.ID] = account
		}
	}
	m.mu.Lock()
	if err := m.trashMutationAllowedLocked(ctx); err != nil {
		m.mu.Unlock()
		return move, err
	}
	emails := map[string]bool{}
	var confirmed map[string]*Job
	if accounts != nil {
		confirmed = make(map[string]*Job, len(accounts))
	}
	for _, id := range ids {
		job, ok := m.jobs[id]
		if expected != nil {
			account, selected := expected[id]
			if !selected {
				m.mu.Unlock()
				return move, ErrTrashAccountScope
			}
			delete(expected, id)
			key := emailKey(account.Email)
			if !ok || confirmed[key] != nil || !job.MatchesAccountIdentity(account.ID, account.Email, account.CreatedAt) {
				m.mu.Unlock()
				return move, ErrTrashAccountChanged
			}
			confirmed[key] = job
		}
		if !ok {
			m.mu.Unlock()
			return move, osErrNotFound(id)
		}
		key := emailKey(job.Email)
		if key == "" || m.deleting[key] || m.importing[key] {
			m.mu.Unlock()
			return move, errors.New("account is already being changed")
		}
		if m.trashContainsLocked(id, key) {
			m.mu.Unlock()
			return move, ErrAccountInTrash
		}
		emails[key] = true
	}
	if len(emails) == 0 {
		m.mu.Unlock()
		return move, nil
	}
	targets := make([]*Job, 0)
	archives := make(map[string]logArchiveSnapshot)
	for _, job := range m.jobs {
		key := emailKey(job.Email)
		if emails[key] {
			// Use the directory's creation-time and ID tie break while collecting
			// the full history, before pausing or canceling any selected group.
			if representative := confirmed[key]; representative != nil && newerAccountRecord(job, representative) {
				m.mu.Unlock()
				return move, ErrTrashAccountChanged
			}
			if err := m.checkNoPurgeMarker(ctx, job.ID); err != nil {
				m.mu.Unlock()
				return move, err
			}
			archive, err := m.inspectLogArchive(job)
			if err != nil {
				m.mu.Unlock()
				return move, err
			}
			archives[job.ID] = archive
			targets = append(targets, job)
		}
	}
	for key := range emails {
		m.deleting[key] = true
	}
	// Overflow writes may use a copy of the job while the pause hook runs.
	// Keep the original archive identity visible to every such writer.
	if m.trashArchives == nil {
		m.trashArchives = archives
	} else {
		maps.Copy(m.trashArchives, archives)
	}
	hook := m.trashPauseHook
	var hookJobs []*Job
	if hook != nil {
		hookJobs = make([]*Job, 0, len(targets))
		for _, job := range targets {
			hookJobs = append(hookJobs, SanitizeJobForPublic(job))
		}
	}
	m.mu.Unlock()
	defer m.releaseTrashGates(emails, targets...)
	releasePublications, err := m.claimTrashPublications(ctx, emails)
	if err != nil {
		return move, err
	}
	defer releasePublications()
	if hook != nil {
		if err := hook(ctx, hookJobs); err != nil {
			if ctx.Err() != nil {
				return move, ctx.Err()
			}
			if errors.Is(err, ErrTrashConflict) {
				return move, ErrTrashConflict
			}
			return move, fmt.Errorf("account resources could not be safely paused: %s", safeError(err))
		}
	}
	m.mu.Lock()
	move.TargetIDs = make([]string, len(targets))
	for i, job := range targets {
		move.TargetIDs[i] = job.ID
	}
	if err := m.trashMutationAllowedLocked(ctx); err != nil {
		m.mu.Unlock()
		return move, err
	}
	// Canceling a queued job can itself overflow the retained summary.
	if err := m.verifyMoveArchivesLocked(ctx, targets); err != nil {
		m.mu.Unlock()
		return move, err
	}
	for key := range emails {
		m.cancelAccountQueryLocked(key)
	}
	cancellations := make([]JobEvent, 0, len(targets))
	for _, job := range targets {
		delete(m.restart, job.ID)
		delete(m.inputPreparing, job.ID)
		m.removePendingLocked(job.ID)
		if cancel := m.active[job.ID]; cancel != nil {
			cancel.cancel()
			continue
		}
		if job.Status == StatusQueued {
			interruptTOTPWorkflow(job, "流程已取消，后续步骤未执行")
			job.Status = StatusCanceled
			if !restoreCanceledSuboperation(job) {
				job.Prompt = "操作已取消"
			}
			job.OperationStatus, job.OperationError = "canceled", ""
			now := time.Now().UTC()
			job.UpdatedAt, job.FinishedAt = now, &now
			cancellations = append(cancellations, m.applyEventLocked(JobEvent{JobID: job.ID, Status: job.Status, Stage: "cancel", Prompt: job.Prompt, At: now}))
		}
	}
	if err := m.persistLocked(); err != nil {
		m.mu.Unlock()
		return move, &jobStageError{stage: ErrCancellationPersistence, cause: err}
	}
	for _, event := range cancellations {
		m.publishEventLocked(event)
	}
	m.mu.Unlock()
	if err := m.waitTrashRelease(ctx, emails, targets); err != nil {
		return move, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.trashMutationAllowedLocked(ctx); err != nil {
		return move, err
	}
	entries := make(map[string]*TrashEntry, len(emails))
	previousPause := make(map[string][2]bool, len(targets))
	if err := m.verifyMoveArchivesLocked(ctx, targets); err != nil {
		return move, err
	}
	for _, job := range targets {
		if err := m.archiveAutomaticChildLocked(job); err != nil {
			return move, &jobStageError{stage: ErrAutomaticChildStorage, cause: err}
		}
		if err := m.archiveTrashHistoryLocked(ctx, job); err != nil {
			if ctx.Err() != nil {
				return move, ctx.Err()
			}
			return move, &jobStageError{stage: errors.New("account logs could not be safely archived; account remains active"), cause: err}
		}
		previousPause[job.ID] = [2]bool{job.RecoveryPaused, job.AutoRepairSyncPaused}
	}
	if err := ctx.Err(); err != nil {
		return move, err
	}
	now := time.Now().UTC()
	for _, job := range targets {
		job.RecoveryPaused, job.AutoRepairSyncPaused = true, true
		key := emailKey(job.Email)
		entry := entries[key]
		if entry == nil {
			entry = &TrashEntry{ID: newID(), Email: key, DeletedAt: now, State: TrashStateTrashed}
			entries[key] = entry
		}
		entry.Jobs = append(entry.Jobs, job)
		delete(m.jobs, job.ID)
	}
	for _, entry := range entries {
		m.trash[entry.ID] = entry
	}
	// The manager lock still hides this candidate from every reader. A
	// completed replacement is already observable on disk, so rolling it
	// back here would let the next writer resurrect the archived accounts.
	if err := m.persistTrashLocked(); err != nil {
		if errors.Is(err, ErrTrashUncertain) {
			move.Moved = len(entries)
			return move, err
		}
		for _, entry := range entries {
			delete(m.trash, entry.ID)
			for _, job := range entry.Jobs {
				job.RecoveryPaused, job.AutoRepairSyncPaused = previousPause[job.ID][0], previousPause[job.ID][1]
				m.jobs[job.ID] = job
			}
		}
		return move, err
	}
	move.Moved = len(entries)
	return move, nil
}

func (m *Manager) persistTrashLocked() error {
	if err := m.persistLocked(); err != nil {
		stage := ErrTrashPersistence
		if metadataReplaced(err) {
			stage = ErrTrashUncertain
		}
		return &jobStageError{stage: stage, cause: err}
	}
	return nil
}

func (m *Manager) waitTrashRelease(ctx context.Context, emails map[string]bool, jobs []*Job) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		m.mu.Lock()
		busy := false
		for key := range emails {
			if m.accountQueries[key] != nil {
				busy = true
			}
		}
		for _, job := range jobs {
			if m.active[job.ID] != nil {
				busy = true
			}
		}
		m.mu.Unlock()
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.rootCtx.Done():
			return m.rootCtx.Err()
		case <-ticker.C:
		}
	}
}

// A restore needs only the current owners. A purge keeps its first directory
// observations through lease acquisition and the cleanup of earlier groups.
func (m *Manager) selectTrashLocked(ctx context.Context, ids []string, restoring bool, checked map[string]accountDirectory) ([]*TrashEntry, map[string]bool, bool, error) {
	if err := m.trashMutationAllowedLocked(ctx); err != nil {
		return nil, nil, false, err
	}
	// Preserve the HTTP contract: any missing group invalidates the whole
	// request, even when another group is already busy or irreversible.
	pending := false
	selected := make([]*TrashEntry, 0, len(ids))
	emails, seen := map[string]bool{}, map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		entry, ok := m.trash[id]
		if !ok {
			return nil, nil, false, ErrTrashNotFound
		}
		pending = pending || entry.State == TrashStatePurging
		selected = append(selected, entry)
	}
	for _, entry := range selected {
		if restoring && entry.State != TrashStateTrashed {
			return nil, nil, pending, ErrTrashPurging
		}
		key := emailKey(entry.Email)
		if m.deleting[key] || m.importing[key] || m.emailUse[key] != "" || m.accountQueries[key] != nil {
			return nil, nil, pending, ErrTrashBusy
		}
		for _, job := range m.jobs {
			if emailKey(job.Email) == key {
				return nil, nil, pending, ErrTrashConflict
			}
		}
		for _, job := range entry.Jobs {
			if err := ctx.Err(); err != nil {
				return nil, nil, pending, err
			}
			if m.jobs[job.ID] != nil {
				return nil, nil, pending, ErrTrashConflict
			}
			dir, err := m.inspectRetainedDirectory(job.ID, key, !restoring)
			if err != nil {
				return nil, nil, pending, err
			}
			if err := m.bindTrashDirectory(ctx, entry, job, &dir); err != nil {
				return nil, nil, pending, err
			}
			if !restoring || dir.marker != "" {
				checked[job.ID] = dir
			}
		}
		for otherID, other := range m.trash {
			if otherID != entry.ID && emailKey(other.Email) == key {
				return nil, nil, pending, ErrTrashConflict
			}
		}
		emails[key] = true
	}
	return selected, emails, pending, nil
}

// TrashActionResult records the transaction's own visible outcome. A restore
// with ErrTrashUncertain is provisional. A purge counts only groups whose
// final removal committed before the first failure.
type TrashActionResult struct {
	Count        int
	AffectedIDs  []string
	PurgePending bool
}

func (result *TrashActionResult) addHistory(jobs []*Job) {
	for _, job := range jobs {
		result.AffectedIDs = append(result.AffectedIDs, job.ID)
	}
}

// RestoreTrash restores visibility only. It never reads/writes credentials,
// prepares recovery artifacts, queues jobs, or repeats an earlier operation.
func (m *Manager) RestoreTrash(ctx context.Context, ids []string) (int, error) {
	result, err := m.RestoreTrashWithResult(ctx, ids)
	return result.Count, err
}

// RestoreTrashWithResult captures restored histories under the publication lock.
func (m *Manager) RestoreTrashWithResult(ctx context.Context, ids []string) (TrashActionResult, error) {
	var result TrashActionResult
	m.mu.Lock()
	defer m.mu.Unlock()
	interrupted := make(map[string]accountDirectory)
	entries, _, _, err := m.selectTrashLocked(ctx, ids, true, interrupted)
	if err != nil || len(entries) == 0 {
		return result, err
	}
	restored := make(map[string]*Job)
	for _, entry := range entries {
		for _, job := range entry.Jobs {
			candidate, err := m.restoredArchiveJob(job)
			if err != nil {
				return result, err
			}
			restored[job.ID] = candidate
		}
	}
	if err := m.removeInterruptedPurgeMarkers(ctx, interrupted); err != nil {
		return result, err
	}
	maps.Copy(m.jobs, restored)
	for _, entry := range entries {
		delete(m.trash, entry.ID)
	}
	err = m.persistTrashLocked()
	if err != nil && !errors.Is(err, ErrTrashUncertain) {
		for _, entry := range entries {
			m.trash[entry.ID] = entry
			for _, job := range entry.Jobs {
				delete(m.jobs, job.ID)
			}
		}
		return result, err
	}
	result.Count = len(entries)
	for _, entry := range entries {
		result.addHistory(entry.Jobs)
	}
	return result, err
}

// PurgeTrash commits an irreversible, retryable tombstone before deleting any
// local data. A failure retains that marker and can never make files live again.
func (m *Manager) PurgeTrash(ctx context.Context, ids []string) (int, error) {
	result, err := m.purgeTrash(ctx, ids, false)
	return result.Count, err
}

// PurgeTrashWithResult includes the confirmed histories for the console.
// Automatic sweeps need only the count and skip the history copy.
func (m *Manager) PurgeTrashWithResult(ctx context.Context, ids []string) (TrashActionResult, error) {
	return m.purgeTrash(ctx, ids, true)
}

func (m *Manager) purgeTrash(ctx context.Context, ids []string, includeHistory bool) (TrashActionResult, error) {
	m.mu.Lock()
	checked := make(map[string]accountDirectory, len(ids))
	entries, emails, pending, err := m.selectTrashLocked(ctx, ids, false, checked)
	result := TrashActionResult{PurgePending: pending}
	if err != nil || len(entries) == 0 {
		m.mu.Unlock()
		return result, err
	}
	// In-process deletion gates do not cover another console/CLI using the
	// same protected credentials. Reserve every account before committing an
	// irreversible purge, and hold the leases through hooks and vault cleanup.
	acquire := m.accountOperationLease
	if acquire == nil {
		acquire = func(email string) (func() error, error) { return accountlock.Acquire("https://chatgpt.com", email) }
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return result, err
		}
		release, err := acquire(entry.Email)
		if release != nil {
			defer release()
		}
		if err != nil || release == nil {
			m.mu.Unlock()
			if errors.Is(err, accountlock.ErrBusy) {
				return result, TrashCleanupFailure(ErrTrashBusy, err)
			}
			return result, TrashCleanupFailure(ErrTrashLocalCleanup, err)
		}
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return result, err
	}
	before := make(map[string]TrashEntry, len(entries))
	now := time.Now().UTC()
	for _, entry := range entries {
		before[entry.ID] = *entry
		entry.State, entry.LastError = TrashStatePurging, ""
		if entry.PurgeStartedAt == nil {
			at := now
			entry.PurgeStartedAt = &at
		}
	}
	// Publish the ownership requirement with the irreversible marker, before
	// the first hook can run or a later group can be left for a restart.
	created, err := m.preparePurgeMarkers(ctx, entries, checked)
	if err == nil {
		err = m.persistTrashLocked()
	}
	if err != nil {
		if errors.Is(err, ErrTrashUncertain) {
			result.PurgePending = true
			m.mu.Unlock()
			return result, err
		}
		for _, entry := range entries {
			*entry = before[entry.ID]
		}
		if cleanupErr := discardPurgeMarkers(created); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
		m.mu.Unlock()
		return result, err
	}
	for key := range emails {
		m.deleting[key] = true
	}
	hook, vault := m.trashPurgeHook, m.vault
	m.mu.Unlock()
	defer m.releaseTrashGates(emails)
	result.PurgePending = true
	for i, entry := range entries {
		fail := func(cause error) (TrashActionResult, error) {
			return result, m.recordPurgeFailure(entries[i:], checked, cause)
		}
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		directories, err := m.trashDirectories(ctx, entry)
		if err != nil {
			return fail(err)
		}
		inspected := make([]accountDirectory, 0, len(directories))
		for _, id := range directories {
			dir, err := m.inspectRetainedDirectory(id, entry.Email, true)
			if err != nil {
				return fail(err)
			}
			original, known := checked[id]
			if !known && dir.info != nil && (!dir.identified || dir.marker != "") {
				return fail(ErrTrashConflict)
			}
			if known {
				if err := original.recheck(dir); err != nil {
					return fail(err)
				}
				dir.verify, dir.verifyArchive = original.verify, original.verifyArchive
			} else if err := m.retainLogArchive(ctx, dir.history(), &dir); err != nil {
				return fail(err)
			}
			checked[id] = dir
		}
		if err := m.retainPurgeDirectories(ctx, entry, directories, checked); err != nil {
			// The additional history itself failed to commit. Recording a
			// diagnostic must not re-publish that same uncertain selection.
			if errors.Is(err, ErrTrashPersistence) || errors.Is(err, ErrTrashUncertain) {
				return result, err
			}
			return fail(err)
		}
		for _, id := range directories {
			inspected = append(inspected, checked[id])
		}
		if hook != nil {
			if err := hook(ctx, publicTrashEntry(entry)); err != nil {
				if ctx.Err() != nil {
					return fail(ctx.Err())
				}
				return fail(trashHookFailure(err))
			}
		}
		if err := m.removeAccountDirectories(ctx, inspected); err != nil {
			return fail(err)
		}
		if vault != nil {
			if err := credentials.DeleteContext(ctx, vault, entry.Email); err != nil && !errors.Is(err, os.ErrNotExist) {
				if ctx.Err() != nil {
					return fail(ctx.Err())
				}
				return fail(TrashCleanupFailure(ErrTrashCredentialCleanup, err))
			}
		}
		m.mu.Lock()
		delete(m.trash, entry.ID)
		if err := m.persistTrashLocked(); err != nil {
			// Deletion already ran. Retain a non-restorable marker for an
			// explicit retry, even if the final replacement is visible.
			m.trash[entry.ID] = entry
			entry.LastError = err.Error()
			m.mu.Unlock()
			return result, err
		}
		if includeHistory {
			// Discovery can append directories to the tombstone for cleanup.
			// The saved slice length still describes the selected history.
			result.addHistory(before[entry.ID].Jobs)
		}
		result.Count++
		result.PurgePending = result.Count < len(entries)
		m.mu.Unlock()
	}
	return result, nil
}

// Check all discovered paths in one pass over current owners. This is called
// both after scanning and immediately before the retained set is published.
func (m *Manager) checkPurgeOwnersLocked(entry *TrashEntry, ids []string) error {
	key, _ := m.accountPathKey()
	paths := make(map[string]bool, len(ids))
	for _, id := range ids {
		path := key(id)
		if paths[path] {
			return ErrTrashConflict
		}
		paths[path] = true
	}
	for id := range m.jobs {
		if paths[key(id)] {
			return ErrTrashConflict
		}
	}
	for otherID, other := range m.trash {
		if otherID == entry.ID {
			continue
		}
		for _, job := range other.Jobs {
			if paths[key(job.ID)] {
				return ErrTrashConflict
			}
		}
	}
	return nil
}

// Make additional historical IDs visible to external local cleanup hooks and
// retain their ownership durably if any later deletion step fails. These IDs
// join only an already irreversible purge, never a restorable trash entry.
func (m *Manager) retainPurgeDirectories(ctx context.Context, entry *TrashEntry, ids []string, checked map[string]accountDirectory) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Directory inspection deliberately runs without mu. Recheck ownership
	// in the same critical section that adds each ID to the durable marker;
	// an explicit-ID import may have acquired it since inspection finished.
	if err := m.checkPurgeOwnersLocked(entry, ids); err != nil {
		return err
	}
	known := make(map[string]bool, len(entry.Jobs))
	for _, job := range entry.Jobs {
		known[job.ID] = true
	}
	previous, previousReview := entry.Jobs, entry.directoryReview
	var created []createdPurgeMarker
	rollback := func(err error) error {
		entry.Jobs, entry.directoryReview = previous, previousReview
		return errors.Join(err, discardPurgeMarkers(created))
	}
	for _, id := range ids {
		if known[id] {
			continue
		}
		dir, ok := checked[id]
		if !ok || !dir.identified || dir.id != id || emailKey(dir.email) != emailKey(entry.Email) {
			return rollback(ErrTrashConflict)
		}
		job := dir.history()
		if err := m.sealRetainedArchive(ctx, job, &dir, &created); err != nil {
			return rollback(err)
		}
		checked[id] = dir
		entry.Jobs = append(entry.Jobs, job)
		entry.directoryReview = append(entry.directoryReview, id)
		known[id] = true
	}
	if len(previous) == len(entry.Jobs) {
		return nil
	}
	if err := m.persistTrashLocked(); err != nil {
		entry.LastError = err.Error()
		if !errors.Is(err, ErrTrashUncertain) {
			return rollback(err)
		}
		return err
	}
	return nil
}

func (entry *TrashEntry) requiresDirectoryReview(id string) bool {
	return len(entry.directoryReview) == len(entry.Jobs) || slices.Contains(entry.directoryReview, id)
}

func (m *Manager) recordPurgeFailure(pending []*TrashEntry, checked map[string]accountDirectory, err error) error {
	// Ownership is already durable for the whole batch. Report any observed
	// replacements too, without retrying hooks or rescanning all later files.
	type failure struct {
		entry *TrashEntry
		cause error
	}
	var failures []failure
	for i, entry := range pending {
		var cause error
		if i == 0 {
			cause = err
		}
		for _, job := range entry.Jobs {
			dir := checked[job.ID]
			if i != 0 {
				info, checkErr := m.accountDirectoryInfo(job.ID)
				if checkErr != nil {
					cause = errors.Join(cause, checkErr)
				} else if dir.pathReplaced(info) {
					cause = TrashCleanupFailure(ErrTrashConflict, cause)
				}
				continue
			}
			current, checkErr := m.inspectRetainedDirectory(dir.id, dir.email, true)
			if checkErr != nil {
				cause = errors.Join(cause, checkErr)
			}
			// Directory identity is known before reading the owner's files.
			// A failed metadata read must not erase evidence of a replacement.
			if evidenceErr := dir.recheck(current); evidenceErr != nil {
				cause = errors.Join(cause, evidenceErr)
			}
		}
		if cause != nil {
			failures = append(failures, failure{entry, cause})
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	causes := make([]error, 0, len(failures)+1)
	for _, f := range failures {
		if stage := TrashCleanupStage(f.cause); stage != nil {
			f.entry.LastError = stage.Error()
		} else {
			f.entry.LastError = safeError(f.cause)
		}
		causes = append(causes, f.cause)
	}
	causes = append(causes, m.persistTrashLocked())
	return errors.Join(causes...)
}

// Older CLI runs may have left another private directory for the same email
// before it was indexed. Include it in permanent cleanup, otherwise removing
// the final tombstone would let directory discovery revive that account.
func (m *Manager) trashDirectories(ctx context.Context, entry *TrashEntry) ([]string, error) {
	ids := make(map[string]bool, len(entry.Jobs))
	for _, job := range entry.Jobs {
		ids[job.ID] = true
	}
	if m.store != nil {
		root, err := os.Lstat(m.store.Root)
		if err != nil {
			return nil, TrashCleanupFailure(ErrTrashInspection, err)
		}
		if !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
			return nil, ErrTrashInspection
		}
		directories, err := os.ReadDir(m.store.Root)
		if err != nil {
			return nil, TrashCleanupFailure(ErrTrashInspection, err)
		}
		// A case-preserving volume can enumerate an existing record with a
		// different spelling. Keep its published ID and inspect the path once.
		alias, err := m.recordedDirectories(nil, ids)
		if err != nil {
			return nil, err
		}
		for _, directory := range directories {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			id := directory.Name()
			if ids[id] || !directory.IsDir() || directory.Type()&os.ModeSymlink != 0 || !safeAccountID(id) || alias(id) {
				continue
			}
			raw, err := readRegularJSON(filepath.Join(m.store.Root, id, "job-meta.json"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, TrashCleanupFailure(ErrTrashInspection, err)
			}
			email := ""
			if rows, exclusive, _ := decodeDirectoryOwners(ctx, id, raw); exclusive {
				email = rows[0].Email
			} else {
				email, _, err = inspectRecoveryExport(m.store.Root, id, "")
				if err != nil {
					return nil, TrashCleanupFailure(ErrTrashInspection, err)
				}
			}
			if email == "" {
				// A detached fixed-name grant is ownership evidence only.
				var supported bool
				email, supported, err = inspectIssuedGrant(filepath.Join(m.store.Root, id, "oauth-grant.json"))
				if err != nil {
					return nil, TrashCleanupFailure(ErrTrashInspection, err)
				}
				// Match startup discovery's TOTP-only recovery identity. Leaving
				// this journal behind would rediscover the account after its
				// final tombstone disappears. The reader rejects symlink files.
				if !supported {
					if raw, readErr := optionalRecoveryJSON(filepath.Join(m.store.Root, id, "totp-setup-result.json")); readErr != nil {
						return nil, TrashCleanupFailure(ErrTrashInspection, readErr)
					} else if raw != nil {
						var result map[string]any
						if json.Unmarshal(raw, &result) == nil && resultBool(result, "reset_totp_requested") {
							email = resultString(result, "email")
						}
					}
				}
			}
			if emailKey(email) == emailKey(entry.Email) {
				ids[id] = true
			}
		}
	}
	result := slices.Sorted(maps.Keys(ids))
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkPurgeOwnersLocked(entry, result); err != nil {
		return nil, err
	}
	return result, nil
}

// A purge commits both fields together. Neither field alone authorizes
// restoration or permanent deletion after a restart.
func (entry *TrashEntry) validPurgeState() bool {
	switch entry.State {
	case TrashStateTrashed:
		return entry.PurgeStartedAt == nil
	case TrashStatePurging:
		return entry.PurgeStartedAt != nil && !entry.PurgeStartedAt.IsZero()
	default:
		return false
	}
}

var trashFields = recoveryNames("id", "email", "deletedAt", "purgeStartedAt", "state", "lastError", "jobs", "purgeDirectoryReview")

// decodeTrash fails closed on malformed tombstones: startup must not rediscover
// retained private files into the active account list.
func decodeTrash(raw json.RawMessage) (map[string]*TrashEntry, map[string]bool, map[string]bool, error) {
	entries, ids, emails := map[string]*TrashEntry{}, map[string]bool{}, map[string]bool{}
	if len(raw) == 0 {
		return entries, ids, emails, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil, nil, errors.New("invalid null trash metadata")
	}
	var values []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, nil, nil, errors.New("invalid trash metadata")
	}
	for _, fields := range values {
		if !trashFields.valid(fields) {
			return nil, nil, nil, errors.New("invalid trash metadata fields")
		}
		entry := new(TrashEntry)
		var jobs []json.RawMessage
		for key, field := range map[string]any{
			"id": &entry.ID, "email": &entry.Email, "deletedAt": &entry.DeletedAt,
			"purgeStartedAt": &entry.PurgeStartedAt, "state": &entry.State, "lastError": &entry.LastError, "jobs": &jobs,
		} {
			if value := fields[key]; value != nil && json.Unmarshal(value, field) != nil {
				return nil, nil, nil, errors.New("invalid trash metadata")
			}
		}
		key := emailKey(entry.Email)
		if !safeID(entry.ID) || key == "" || entry.DeletedAt.IsZero() || len(jobs) == 0 || entries[entry.ID] != nil || emails[key] || !entry.validPurgeState() {
			return nil, nil, nil, errors.New("invalid trash entry")
		}
		entry.Email = key
		entry.LastError = safeError(errors.New(entry.LastError))
		for _, rawJob := range jobs {
			job, ok := decodeJobRecord(rawJob)
			if !ok || !safeAccountID(job.ID) || emailKey(job.Email) != key || ids[job.ID] {
				return nil, nil, nil, errors.New("invalid retained trash job")
			}
			job.Input, job.MailAPIURL = nil, ""
			// Retention pauses all work, regardless of the saved flags.
			job.RecoveryPaused, job.AutoRepairSyncPaused = true, true
			entry.Jobs = append(entry.Jobs, job)
			ids[job.ID] = true
		}
		if review := fields["purgeDirectoryReview"]; review != nil {
			if entry.State != TrashStatePurging || json.Unmarshal(review, &entry.directoryReview) != nil ||
				len(entry.directoryReview) == 0 || len(entry.directoryReview) > len(entry.Jobs) {
				return nil, nil, nil, errors.New("invalid purge directory review")
			}
			owned := make(map[string]bool, len(entry.Jobs))
			for _, job := range entry.Jobs {
				owned[job.ID] = true
			}
			for _, id := range entry.directoryReview {
				if !owned[id] {
					return nil, nil, nil, errors.New("unowned or repeated purge directory")
				}
				delete(owned, id)
			}
		}
		entries[entry.ID], emails[key] = entry, true
	}
	return entries, ids, emails, nil
}
