package accountinsight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/store"
)

type ticket struct {
	id, queryID     string
	revision        uint64
	automatic       bool
	manualRequested bool
	accountRevision string
	accountVersion  string
	cancel          context.CancelFunc
}

func (t *ticket) matches(a Account) bool {
	return t.id == a.ID && t.accountRevision == a.Revision && t.accountVersion == a.AccountVersion
}

type Service struct {
	mu                sync.Mutex
	writeMu           sync.Mutex
	settings          Settings
	provider          Provider
	disk              *store.Store
	persist           func(context.Context, string, any) error
	snapshots         map[string]storedSnapshot
	pending           []*ticket
	flights           map[string]*ticket
	active            int
	version, sequence uint64
	ctx               context.Context
	cancel            context.CancelFunc
	done              chan struct{}
	wake              chan struct{}
	wg                sync.WaitGroup
	closed            bool
	automaticPaused   bool
	lastError         string // query and cache operations, independent of settings durability
	now               func() time.Time
	tick, budget      time.Duration
	admissionInterval time.Duration
	nextAdmission     time.Time
}

func New(root string, p Provider) (*Service, error) {
	if root == "" || p.Accounts == nil && p.ListAccounts == nil || p.Acquire == nil {
		return nil, errors.New("账号查询服务配置不完整")
	}
	disk, err := store.New(filepath.Join(root, "account-insights"))
	if err != nil {
		return nil, errors.New("账号查询存储不可用")
	}
	s := &Service{provider: p, disk: disk, settings: DefaultSettings(), snapshots: map[string]storedSnapshot{}, flights: map[string]*ticket{}, wake: make(chan struct{}, 1), now: time.Now, tick: time.Second, budget: 30 * time.Second, admissionInterval: time.Second}
	s.persist = disk.WriteJSON
	if saved, err := s.readSettings(true); err == nil {
		s.settings = saved
	} else if errors.Is(err, ErrPersistence) {
		s.settings.PersistenceWarning = "账号查询设置版本或内容无效，已安全关闭；原文件保留"
	} else if !errors.Is(err, os.ErrNotExist) {
		s.settings.PersistenceWarning = "账号查询设置读取失败，已安全关闭；原文件保留"
	}
	accounts, listErr := s.listAccounts()
	if listErr != nil {
		s.restoreUnconfirmedSnapshots()
		return s, nil
	}
	active := accountMap(accounts)
	retained, retentionErr := s.retainedAccountIDs(active)
	if retentionErr != nil {
		s.lastError = ErrCacheCleanup.Error()
		s.restoreUnconfirmedSnapshots()
		return s, nil
	}
	for id := range retained {
		var row storedSnapshot
		err := s.readSnapshot(id, &row)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || row.SchemaVersion != 1 || row.Snapshot.ID != id {
			a, isActive := active[id]
			if !isActive {
				// A recoverable account is not queryable. Keep any unreadable
				// history untouched until it is restored or explicitly purged.
				continue
			}
			// A new account has no history; an unreadable existing cache is a
			// distinct recovery failure. Keep its file for diagnosis, expose no
			// partially decoded observations and allow a fresh read to recover.
			s.snapshots[a.ID] = storedSnapshot{SchemaVersion: 1, AccountRevision: a.Revision, Snapshot: Snapshot{
				ID: a.ID, AuthorizationMethod: a.AuthorizationMethod, Stale: true,
				LastAttempt: Attempt{Status: "failed", ErrorCode: "cache_unavailable", Message: "历史查询缓存无法读取，原文件已保留；可重新查询恢复"},
			}}
			continue
		}
		s.restoreSnapshot(row)
	}
	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), 5*time.Second)
	// PruneDeleted owns its recoverable warning and preserves configuration
	// warnings; a later successful cleanup can clear only its own warning.
	_ = s.PruneDeleted(cleanupCtx)
	cancelCleanup()
	return s, nil
}
func (s *Service) read(name string, out any) error {
	st, err := os.Lstat(s.disk.Path(name))
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("query state is not a regular file")
	}
	f, err := os.Open(s.disk.Path(name))
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(st, opened) || !opened.Mode().IsRegular() || opened.Size() > 4<<20 {
		return errors.New("query state changed or exceeds size limit")
	}
	if err := privatefile.Verify(f); err != nil {
		return err
	}
	d := json.NewDecoder(io.LimitReader(f, (4<<20)+1))
	if err := d.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := d.Decode(&trailing); err != io.EOF {
		return errors.New("query state has trailing or invalid JSON")
	}
	return nil
}
func snapshotFile(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:]) + ".json"
}
func validateSettings(c Settings) error {
	if c.SchemaVersion != 1 {
		return errors.New("不支持的查询配置版本")
	}
	if c.IntervalMinutes < 1 || c.IntervalMinutes > 1440 {
		return errors.New("更新间隔必须是 1–1440 分钟的整数")
	}
	if len(c.ExcludedAccountIDs) > 10000 {
		return errors.New("排除账号数量超过上限")
	}
	for _, id := range c.ExcludedAccountIDs {
		if strings.TrimSpace(id) == "" || len(id) > 256 {
			return errors.New("排除账号标识无效")
		}
	}
	return nil
}
func clone[T any](v T) T { b, _ := json.Marshal(v); var out T; _ = json.Unmarshal(b, &out); return out }
func (s *Service) Settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.detached()
}
func (s *Service) Update(ctx context.Context, c Settings) (Settings, error) {
	if err := validateSettings(c); err != nil {
		return s.Settings(), err
	}
	c = c.detached()
	slices.Sort(c.ExcludedAccountIDs)
	c.ExcludedAccountIDs = slices.Compact(c.ExcludedAccountIDs)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return s.Settings(), ErrClosed
	}
	// Keep the restored revision readable, but never wrap it to a value that
	// could admit an old client's configuration again.
	if c.Revision != s.settings.Revision || c.Revision == ^uint64(0) {
		s.mu.Unlock()
		return s.Settings(), ErrConflict
	}
	s.mu.Unlock()
	c.Revision++
	c.PersistenceWarning = ""
	visible, err := s.persistSettings(ctx, c)
	s.mu.Lock()
	switch err {
	case nil:
		s.settings = c
		s.cancelAllLocked("查询配置已变更，请按新配置更新")
		s.rescheduleLocked()
	case ErrConflict, ErrPersistenceUncertain:
		// Retain the highest observed or attempted revision, even if the
		// replacement is unreadable. Never admit a stale editor's retry.
		if visible != nil && visible.Revision >= s.settings.Revision {
			s.settings = *visible
		}
		s.settings.Revision = max(s.settings.Revision, c.Revision)
		s.settings.Enabled = false
		if err == ErrConflict {
			s.settings.PersistenceWarning = "查询设置版本已变化，已暂停查询，请重新读取并确认保存"
		} else {
			s.settings.PersistenceWarning = "配置文件持久性未确认，本次已停止；重启后的配置尚未确认，请重新读取并明确保存"
		}
		s.cancelAllLocked("查询已停止，但配置保存尚未确认")
	default:
		s.settings.PersistenceWarning = "查询设置未保存，请核对存储后重试"
		// A failed disable is fail-closed in this process, without claiming durable success.
		if !c.Enabled {
			s.settings.Enabled = false
			s.cancelAllLocked("查询已停止，但配置保存尚未确认")
		}
	}
	s.version++
	out := s.settings.detached()
	s.mu.Unlock()
	s.notify()
	return out, err
}
func (s *Service) notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// PauseAutomatic closes periodic admission without changing persisted user
// settings. Unstarted automatic work is retired; running leases finish normally.
func (s *Service) PauseAutomatic(paused bool) {
	s.mu.Lock()
	s.automaticPaused = paused
	s.mu.Unlock()
	s.notify()
}

// Enabled and Automatic govern the timer only. Explicit refreshes still
// require a known policy, including when a failed save forced Enabled off.
func (s *Service) automaticEnabledLocked() bool {
	return s.settings.Enabled && s.settings.Automatic && !s.automaticPaused
}

func (s *Service) manualAdmissionLocked() error {
	if s.closed || s.ctx == nil || s.ctx.Err() != nil {
		return ErrClosed
	}
	if s.settings.PersistenceWarning != "" {
		return ErrDisabled
	}
	return nil
}

func (s *Service) Activity() (queued, active int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending), s.active
}
func (s *Service) Start(parent context.Context) {
	s.mu.Lock()
	if s.ctx != nil || s.closed {
		s.mu.Unlock()
		return
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	s.done = make(chan struct{})
	done := s.done
	s.mu.Unlock()
	go func() {
		defer close(done)
		timer := time.NewTicker(s.tick)
		defer timer.Stop()
		for {
			select {
			case <-s.ctx.Done():
				s.mu.Lock()
				s.cancelAllLocked("服务已停止")
				s.mu.Unlock()
				s.wg.Wait()
				return
			case <-timer.C:
			case <-s.wake:
			}
			s.dispatch()
		}
	}()
}
func (s *Service) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	s.closed = true
	cancel, done := s.cancel, s.done
	s.cancelAllLocked("服务已停止")
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// Settings writes and cache cleanup can own storage independently of the
	// query loop. Wait for admitted local work without blocking the caller's
	// deadline on a mutex; closed already rejects any new settings mutation.
	finished := make(chan struct{})
	go func() {
		s.writeMu.Lock()
		s.writeMu.Unlock()
		if done != nil {
			<-done
		}
		close(finished)
	}()
	select {
	case <-finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Service) cancelAllLocked(reason string) {
	for _, t := range s.pending {
		s.finishQueuedLocked(t, reason)
	}
	s.pending = nil
	for _, t := range s.flights {
		if t.cancel != nil {
			t.cancel()
		}
	}
}
func (s *Service) finishQueuedLocked(t *ticket, reason string) {
	row := s.snapshots[t.id]
	row.Snapshot.LastAttempt.Status = "cancelled"
	row.Snapshot.LastAttempt.Message = reason
	n := s.now().UTC()
	row.Snapshot.LastAttempt.FinishedAt = &n
	row.Snapshot.Persisted = false
	next := n.Add(time.Duration(s.settings.IntervalMinutes) * time.Minute)
	row.Snapshot.NextCheckAt = &next
	s.snapshots[t.id] = row
	delete(s.flights, t.id)
}
func (s *Service) Cancel(id string) bool {
	cancelled, _ := s.CancelExpected(id, "", "")
	return cancelled
}

func (s *Service) CancelExpected(id, authorizationRevision, queryID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.flights[id]
	if t == nil {
		return false, nil
	}
	if authorizationRevision != "" && t.accountRevision != authorizationRevision || queryID != "" && t.queryID != queryID {
		return false, ErrAuthorizationChanged
	}
	if t.cancel != nil {
		t.cancel()
	} else {
		for i, q := range s.pending {
			if q == t {
				s.pending = append(s.pending[:i], s.pending[i+1:]...)
				break
			}
		}
		s.finishQueuedLocked(t, "查询已取消")
	}
	s.version++
	s.notify()
	return true, nil
}
func accountMap(list []Account) map[string]Account {
	m := make(map[string]Account, len(list))
	for _, a := range list {
		m[a.ID] = a
	}
	return m
}
func excluded(c Settings, id string) bool {
	for _, x := range c.ExcludedAccountIDs {
		if x == id {
			return true
		}
	}
	return false
}
func (s *Service) Refresh(ids []string) (Receipt, error) {
	return s.RefreshExpected(ids, nil)
}

// RefreshExpected binds a selection to the authorization revisions displayed
// by its caller. Validate the entire selection before admitting any target.
func (s *Service) RefreshExpected(ids []string, expected map[string]string) (Receipt, error) {
	return s.RefreshSelection(ids, nil, expected)
}

// RefreshSelection checks the owner and grant in the same snapshot. A
// reused ID can have identical file attributes without being the same row.
func (s *Service) RefreshSelection(ids []string, versions, expected map[string]string) (Receipt, error) {
	if len(ids) == 0 || len(ids) > 1000 {
		return Receipt{Accepted: []string{}, Merged: []string{}, Skipped: []Skip{}}, errors.New("请选择 1–1000 个账号")
	}
	accounts, err := s.selectedAccounts(ids)
	if err != nil {
		return Receipt{Accepted: []string{}, Merged: []string{}, Skipped: []Skip{}}, err
	}
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		selected[id] = true
	}
	for id, version := range versions {
		if version == "" || expected[id] == "" || accounts[id].AccountVersion != version {
			return Receipt{Accepted: []string{}, Merged: []string{}, Skipped: []Skip{}}, ErrAuthorizationChanged
		}
	}
	for id, revision := range expected {
		a, ok := accounts[id]
		if !selected[id] || !ok || revision == "" || a.Revision != revision {
			return Receipt{Accepted: []string{}, Merged: []string{}, Skipped: []Skip{}}, ErrAuthorizationChanged
		}
	}
	return s.refresh(ids, accounts, expected)
}

// RefreshAll considers the full server inventory, independent of the current
// console page or filters. Accounts beyond the bounded queue are reported as
// skipped, so every unique account is represented in the receipt.
func (s *Service) RefreshAll() (Receipt, error) {
	list, err := s.listAccounts()
	if err != nil {
		return Receipt{Accepted: []string{}, Merged: []string{}, Skipped: []Skip{}}, err
	}
	ids := make([]string, 0, len(list))
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	return s.refresh(ids, accountMap(list))
}

func (s *Service) refresh(ids []string, accounts map[string]Account, expected ...map[string]string) (Receipt, error) {
	out := Receipt{Accepted: []string{}, Merged: []string{}, Skipped: []Skip{}}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.manualAdmissionLocked(); err != nil {
		return out, err
	}
	s.sequence++
	now := s.now()
	out.QueryID = fmt.Sprintf("q-%d-%d", now.UnixNano(), s.sequence)
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		a, ok := accounts[id]
		if !ok {
			out.Skipped = append(out.Skipped, Skip{id, "账号不存在"})
			continue
		}
		if flight := s.flights[id]; flight != nil {
			if !flight.matches(a) {
				if len(expected) > 0 && expected[0][id] != "" {
					out.Skipped = append(out.Skipped, Skip{id, "旧授权的查询尚未结束，请等待后重新选择"})
				} else {
					// Legacy callers merge with an outstanding reservation even
					// when its cancelled transport has not released yet.
					out.Merged = append(out.Merged, id)
				}
				continue
			}
			// A manual request must not merge into work paused by another
			// monitor mode. Promote its still-pending ticket to manual admission.
			if flight.automatic && flight.cancel == nil && a.CanQuery {
				flight.automatic = false
			} else if flight.automatic && a.CanQuery {
				flight.manualRequested = true
			}
			out.Merged = append(out.Merged, id)
			continue
		}
		if state, reason, _ := s.refreshStateLocked(a, now); state != "eligible" {
			out.Skipped = append(out.Skipped, Skip{id, reason})
			continue
		}
		s.enqueueLocked(a, out.QueryID, false)
		out.Accepted = append(out.Accepted, id)
	}
	s.notify()
	return out, nil
}
func (s *Service) enqueueLocked(a Account, qid string, automatic bool) {
	row := s.snapshots[a.ID]
	if row.AccountRevision != a.Revision {
		row = storedSnapshot{SchemaVersion: 1, AccountRevision: a.Revision, Snapshot: Snapshot{ID: a.ID, AuthorizationMethod: a.AuthorizationMethod}}
	}
	row.Snapshot.LastAttempt = Attempt{QueryID: qid, Status: "queued"}
	row.Snapshot.Persisted = false
	s.snapshots[a.ID] = row
	t := &ticket{id: a.ID, queryID: qid, revision: s.settings.Revision, automatic: automatic, accountRevision: a.Revision, accountVersion: a.AccountVersion}
	s.flights[a.ID] = t
	s.pending = append(s.pending, t)
	s.version++
}
