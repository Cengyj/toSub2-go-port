package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
)

// Static errors deliberately discard file paths, raw records and account
// names. Both storage failures remain unconfirmed for existing callers.
var (
	errAccountAbsenceUnconfirmed = errors.New("无法确认本地账号不存在，已保留远端记录")
	ErrAccountMetadataUnreadable = fmt.Errorf("账号总表读取失败，%w", errAccountAbsenceUnconfirmed)
	ErrAccountOutputUnreadable   = fmt.Errorf("账号目录或导出资料读取失败，%w", errAccountAbsenceUnconfirmed)
)

// AccountAbsenceState describes local evidence only. The zero value and a
// missing result both fail closed. Only AccountAbsent permits a final check.
type AccountAbsenceState uint8

const (
	AccountUnconfirmed AccountAbsenceState = iota
	AccountAbsent
	AccountRetained
	AccountOutputMatch
	AccountOccupied
)

// AccountSubject contains only the ownership fields supplied by a
// trusted caller. It must not be exported in a receipt or a console response.
type AccountSubject struct {
	Email     string `json:"-"`
	UserID    string `json:"-"`
	Workspace string `json:"-"`
}

// A mailbox or a complete ChatGPT member/workspace pair independently
// establishes a local owner. Never infer membership from user_id or a token.
func (s AccountSubject) visitDigests(visit func([sha256.Size]byte)) {
	visit(sha256.Sum256([]byte("email:" + emailKey(s.Email))))
	if user, workspace := strings.TrimSpace(s.UserID), strings.TrimSpace(s.Workspace); user != "" && workspace != "" {
		pair, _ := json.Marshal([2]string{user, workspace})
		visit(sha256.Sum256(pair))
	}
}

func (s *AccountSubject) bindOutput(row *outputAccountIdentity) error {
	bind := func(field *string, raw json.RawMessage) bool {
		if len(raw) == 0 {
			return true
		}
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return false
		}
		if text = strings.TrimSpace(text); text != "" {
			if *field != "" && *field != text {
				return false
			}
			*field = text
		}
		return true
	}
	for _, source := range []outputOwnerFields{row.Credentials, row.Extra} {
		if !bind(&s.UserID, source.UserID) || !bind(&s.Workspace, source.Workspace) || !bind(&s.Workspace, source.AccountID) {
			return errAccountAbsenceUnconfirmed
		}
	}
	return nil
}

// AccountAbsence preserves each input key. An indexed owner (including
// retained history) takes precedence over export evidence, which in turn is
// more durable than temporary activity. An error invalidates the whole batch.
func (m *Manager) AccountAbsence(ctx context.Context, candidates []AccountSubject) (map[AccountSubject]AccountAbsenceState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return m.confirmAbsentAccounts(ctx, candidates, "")
}

// AbsentAccounts is the positive-only view for callers without diagnostics.
func (m *Manager) AbsentAccounts(ctx context.Context, candidates []AccountSubject) (map[AccountSubject]bool, error) {
	states, err := m.AccountAbsence(ctx, candidates)
	if err != nil {
		return nil, err
	}
	absent := make(map[AccountSubject]bool)
	for subject, state := range states {
		if state == AccountAbsent {
			absent[subject] = true
		}
	}
	return absent, nil
}

func (m *Manager) absenceReadyLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.store == nil || m.closing || m.admissionPaused || m.rootCtx.Err() != nil || m.restorePending ||
		m.outputSyncIncomplete || m.discoveryUnconfirmed || m.lastPersistError != nil {
		return errAccountAbsenceUnconfirmed
	}
	return nil
}

func (m *Manager) confirmAbsentAccounts(ctx context.Context, candidates []AccountSubject, held string) (map[AccountSubject]AccountAbsenceState, error) {
	states := make(map[AccountSubject]AccountAbsenceState, len(candidates))
	missing := make(map[string]bool, len(candidates))
	for _, subject := range candidates {
		states[subject] = AccountUnconfirmed
		if key := emailKey(subject.Email); key != "" {
			missing[key] = true
		}
	}
	if len(missing) == 0 {
		return states, ctx.Err()
	}
	m.mu.Lock()
	err := m.absenceReadyLocked(ctx)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := m.excludeStoredAccounts(ctx, missing, states); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	// A local writer may have completed during the disk read. No disk or
	// network I/O runs under the scheduler lock.
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.absenceReadyLocked(ctx); err != nil {
		return nil, err
	}
	for _, job := range m.jobs {
		delete(missing, emailKey(job.Email))
	}
	for _, entry := range m.trash {
		delete(missing, emailKey(entry.Email))
	}
	for subject, state := range states {
		key := emailKey(subject.Email)
		switch {
		case key == "":
			states[subject] = AccountUnconfirmed
		case !missing[key]:
			states[subject] = AccountRetained
		case state == AccountOutputMatch:
			continue
		case m.deleting[key] || m.importing[key] && key != held || m.emailUse[key] != "" || m.accountQueries[key] != nil:
			states[subject] = AccountOccupied
		default:
			states[subject] = AccountAbsent
		}
	}
	return states, nil
}

// A batch and its individual preflights usually see the same aggregate.
// Reuse only its verified ID/email pairs, never an earlier absence decision.
// The live scheduler and all account directories are checked afresh.
func (m *Manager) excludeRetainedOwners(ctx context.Context, missing map[string]bool) error {
	path := m.store.Path("job-meta.json")
	before, regular, err := privatefile.LstatVersion(path)
	if err != nil || !regular {
		return errAccountAbsenceUnconfirmed
	}
	m.mu.Lock()
	projection := m.metadataProjection
	m.mu.Unlock()
	// begin creates a fresh map for each publication. Its immutable source
	// rows can be consumed without holding the scheduler lock or copying jobs.
	if version := projection.ownersVerified; version != nil && before.Matches(*version) {
		for _, row := range projection.current {
			delete(missing, emailKey(row.source.Email))
		}
		return ctx.Err()
	}
	rows, err := readRetainedMetadata(ctx, path)
	if err != nil {
		return err
	}
	for _, row := range rows {
		delete(missing, emailKey(row.Email))
	}
	if before.Inode == 0 {
		return ctx.Err()
	}
	after, _, err := privatefile.LstatVersion(path)
	if err != nil || !before.Matches(after) {
		return errAccountAbsenceUnconfirmed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(rows) != len(m.metadataProjection.current) {
		return ctx.Err()
	}
	for _, row := range rows {
		source := m.metadataProjection.current[row.ID].source
		if source == nil || source.ID != row.ID || source.Email != row.Email {
			return ctx.Err()
		}
	}
	m.metadataProjection.ownersVerified = &before
	return ctx.Err()
}

func (m *Manager) excludeStoredAccounts(ctx context.Context, missing map[string]bool, states map[AccountSubject]AccountAbsenceState) error {
	root, err := os.Lstat(m.store.Root)
	if err != nil || !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return ErrAccountOutputUnreadable
	}
	if err := m.excludeRetainedOwners(ctx, missing); err != nil {
		return ErrAccountMetadataUnreadable
	}
	if len(missing) == 0 {
		return nil
	}
	// An indexed directory can contain more than its primary account.
	// Scan all candidates together, without importing or executing anything.
	dirs, err := os.ReadDir(m.store.Root)
	if err != nil {
		return ErrAccountOutputUnreadable
	}
	m.mu.Lock()
	prior := m.directoryOwners
	m.mu.Unlock()
	scan := directoryOwnerScan{
		previous: prior, current: make(map[ownerFileName]*ownerFileProjection, len(prior)),
		missing: make(map[[sha256.Size]byte]bool, len(missing)),
	}
	for subject := range states {
		subject.visitDigests(func(key [sha256.Size]byte) { scan.missing[key] = true })
	}
	var refs issuedResultIndex
	for _, entry := range dirs {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := entry.Name()
		if !safeAccountID(id) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return ErrAccountOutputUnreadable
		}
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(m.store.Root, id)
		if err := scan.check(ctx, dir, id, "job-meta.json"); err != nil {
			return ErrAccountOutputUnreadable
		}
		if err := refs.walkAccountArtifacts(ctx, dir, func(name string) error {
			return scan.check(ctx, dir, id, name)
		}); err != nil {
			return ErrAccountOutputUnreadable
		}
	}
	for subject := range states {
		subject.visitDigests(func(key [sha256.Size]byte) {
			if !scan.missing[key] {
				states[subject] = AccountOutputMatch
			}
		})
	}
	m.mu.Lock()
	if !m.closing && ctx.Err() == nil {
		m.directoryOwners = scan.current
	}
	m.mu.Unlock()
	return ctx.Err()
}

// Bound both the number of files and the total owner digests. Keep neither
// grants, logs, plaintext addresses nor negative lookups. Each scan builds an
// immutable generation with just the files still present. Large documents
// and filesystems without a reliable version fall back to a fresh read.
const maxOwnerFiles, maxOwnerDigests = 16384, 32768

type ownerFileName struct{ id, name string }

type ownerFileProjection struct {
	version privatefile.Version
	owners  [][sha256.Size]byte
}

type directoryOwnerScan struct {
	previous, current map[ownerFileName]*ownerFileProjection
	missing           map[[sha256.Size]byte]bool
	retained          int
}

func readOwnerRecord(ctx context.Context, path, name string) ([]byte, error) {
	if name != "totp-setup-result.json" {
		return readRegularJSON(path)
	}
	// Keep the standard private reader's binding validation and JSON view.
	// A canceled preflight must also interrupt a blocked protector.
	journal, err := protocol.ReadTOTPResetJournalContext(ctx, path)
	if err != nil {
		return nil, err
	}
	return json.Marshal(journal)
}

func (s *directoryOwnerScan) check(ctx context.Context, dir, id, name string) error {
	path := filepath.Join(dir, name)
	version, regular, err := privatefile.LstatVersion(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !regular {
		return errAccountAbsenceUnconfirmed
	}
	key := ownerFileName{id, name}
	if cached := s.previous[key]; cached != nil && version.Matches(cached.version) {
		for _, owner := range cached.owners {
			delete(s.missing, owner)
		}
		if len(s.current) < maxOwnerFiles && s.retained+len(cached.owners) <= maxOwnerDigests {
			s.current[key] = cached
			s.retained += len(cached.owners)
		}
		return nil
	}
	data, err := readOwnerRecord(ctx, path, name)
	if err != nil {
		return err
	}
	entry := &ownerFileProjection{version: version}
	cacheable := version.Inode != 0 && len(s.current) < maxOwnerFiles
	observe := func(digest [sha256.Size]byte) {
		delete(s.missing, digest)
		if cacheable && s.retained+len(entry.owners) < maxOwnerDigests {
			entry.owners = append(entry.owners, digest)
		} else {
			cacheable = false
		}
	}
	visit := func(email string, _ bool, row *outputAccountIdentity) error {
		if email == "" {
			return errAccountAbsenceUnconfirmed
		}
		subject := AccountSubject{Email: email}
		if row != nil {
			if err := subject.bindOutput(row); err != nil {
				return err
			}
		}
		subject.visitDigests(observe)
		return nil
	}
	if name == "job-meta.json" {
		rows, _, err := decodeDirectoryOwners(ctx, id, data)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := visit(emailKey(row.Email), true, nil); err != nil {
				return err
			}
		}
	} else if err := visitAccountArtifact(name, data, visit); err != nil {
		return err
	}
	if version.Inode != 0 {
		after, _, err := privatefile.LstatVersion(path)
		if err != nil || !version.Matches(after) {
			return errAccountAbsenceUnconfirmed
		}
	}
	if cacheable {
		s.current[key] = entry
		s.retained += len(entry.owners)
	}
	return nil
}

// HoldAbsentAccount rechecks after obtaining both account operation and CLI
// publication leases. It excludes same-email admission and discovery until
// the caller releases it after transport cleanup, even on cancellation.
func (m *Manager) HoldAbsentAccount(ctx context.Context, subject AccountSubject) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	key := emailKey(subject.Email)
	m.mu.Lock()
	if err := m.absenceReadyLocked(ctx); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if err := m.accountQueryAdmissionLocked(ctx, key); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if m.findByEmailLocked(key) != nil || m.trashContainsLocked("", key) {
		m.mu.Unlock()
		return nil, ErrAccountQueryBusy
	}
	m.importing[key] = true
	m.wg.Add(1)
	acquire := m.accountOperationLease
	m.mu.Unlock()
	if acquire == nil {
		acquire = func(key string) (func() error, error) { return accountlock.Acquire("https://chatgpt.com", key) }
	}
	unlock, err := acquire(key)
	var publication func() error
	if err == nil && unlock != nil {
		var identity string
		identity, err = accountlock.DirectoryIdentity(m.store.Root)
		if err == nil {
			publication, err = accountlock.Acquire(accountPublicationOrigin, identity+"/"+key)
		}
	}
	release := sync.OnceFunc(func() {
		if publication != nil {
			_ = publication()
		}
		if unlock != nil {
			_ = unlock()
		}
		m.mu.Lock()
		delete(m.importing, key)
		m.mu.Unlock()
		m.wg.Done()
	})
	if err != nil || publication == nil {
		release()
		if errors.Is(err, accountlock.ErrBusy) {
			return nil, ErrAccountQueryBusy
		}
		return nil, errAccountAbsenceUnconfirmed
	}
	states, err := m.confirmAbsentAccounts(ctx, []AccountSubject{subject}, key)
	if err == nil && states[subject] == AccountAbsent {
		return release, nil
	}
	release()
	if err != nil {
		return nil, err
	}
	switch states[subject] {
	case AccountRetained, AccountOutputMatch, AccountOccupied:
		return nil, ErrAccountQueryBusy
	default:
		return nil, errAccountAbsenceUnconfirmed
	}
}
