package accountquality

import (
	"errors"
	"os"
)

// Provider errors may contain paths or upstream details. Only this stable,
// public-safe sentinel crosses the service boundary.
func (s *Service) accounts() (map[string]Account, error) {
	accounts, err := s.readAccounts()
	s.setAccountsError(err)
	return accounts, err
}

func (s *Service) readAccounts() (map[string]Account, error) {
	var list []Account
	if s.provider.ListAccounts != nil {
		var err error
		list, err = s.provider.ListAccounts()
		if err != nil {
			return nil, ErrAccountsUnavailable
		}
	} else {
		list = s.provider.Accounts()
	}
	return accountMap(list), nil
}

func (s *Service) retained(active map[string]Account) (map[string]bool, error) {
	out := make(map[string]bool, len(active))
	for id := range active {
		out[id] = true
	}
	var ids []string
	if s.provider.ListRetainedIDs != nil {
		var err error
		ids, err = s.provider.ListRetainedIDs()
		if err != nil {
			return nil, ErrAccountsUnavailable
		}
	} else if s.provider.RetainedIDs != nil {
		ids = s.provider.RetainedIDs()
	}
	for _, id := range ids {
		if id != "" {
			out[id] = true
		}
	}
	return out, nil
}

func (s *Service) accountView() (map[string]Account, map[string]bool, error) {
	accounts, err := s.readAccounts()
	if err != nil {
		s.setAccountsError(err)
		return nil, nil, err
	}
	retained, err := s.retained(accounts)
	if err != nil {
		s.setAccountsError(err)
		return nil, nil, err
	}
	s.setAccountsError(nil)
	return accounts, retained, nil
}

func (s *Service) selectedAccounts(ids []string) (map[string]Account, error) {
	if s.provider.LookupAccount == nil {
		return s.accounts()
	}
	accounts := make(map[string]Account, len(ids))
	for _, id := range ids {
		if _, exists := accounts[id]; exists {
			continue
		}
		a, exists, err := s.provider.LookupAccount(id)
		if err != nil || exists && a.ID != id {
			return nil, ErrAccountsUnavailable
		}
		if exists {
			if a.Key == "" {
				a.Key = a.ID
			}
			accounts[id] = a
		}
	}
	return accounts, nil
}

func (s *Service) account(id string) (Account, bool, error) {
	accounts, err := s.selectedAccounts([]string{id})
	a, exists := accounts[id]
	return a, exists, err
}

// selectionView uses independent owner lookups for explicit IDs. A damaged
// inventory directory must not disable a verified account from another owner.
// Missing IDs still require explicit retention evidence; unknown is not deleted.
func (s *Service) selectionView(ids []string, all bool) (map[string]Account, map[string]bool, error) {
	if all || s.provider.LookupAccount == nil {
		return s.accountView()
	}
	accounts, err := s.selectedAccounts(ids)
	if err != nil {
		return nil, nil, err
	}
	retained := make(map[string]bool, len(ids))
	var retainedAll map[string]bool
	for _, id := range ids {
		if _, active := accounts[id]; active {
			retained[id] = true
			continue
		}
		if s.provider.IsRetained != nil {
			keep, err := s.provider.IsRetained(id)
			if err != nil {
				return nil, nil, ErrAccountsUnavailable
			}
			retained[id] = keep
			continue
		}
		if retainedAll == nil {
			retainedAll, err = s.retained(nil)
			if err != nil {
				return nil, nil, err
			}
		}
		retained[id] = retainedAll[id]
	}
	return accounts, retained, nil
}

func (s *Service) setAccountsError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if (s.accountsErr == nil) != (err == nil) {
		s.version++
	}
	s.accountsErr = err
}

// loadRows is deliberately independent of writeGate: a display read must not
// wait for a long policy or completion write. Only previously unloaded IDs
// are read, and an admitted writer marks its row loaded before publication.
// Startup directory errors therefore preserve files and recover lazily after
// a later complete directory read, without replaying interrupted requests.
func (s *Service) loadRows(accounts map[string]Account, retained map[string]bool) {
	s.loadMu.Lock()
	defer s.loadMu.Unlock()
	for id, keep := range retained {
		if !keep {
			continue
		}
		s.mu.Lock()
		loaded := s.loaded[id]
		s.mu.Unlock()
		if loaded {
			continue
		}
		var row storedRow
		err := readPrivateJSON(s.disk.Root, snapshotFile(id), &row)
		missing := errors.Is(err, os.ErrNotExist)
		if !missing {
			if prior, pending := s.pendingSnapshotRow(id); pending {
				row = prior
			} else if err != nil || row.SchemaVersion != 1 || row.Snapshot.ID != id {
				row = storedRow{SchemaVersion: 1, Snapshot: Snapshot{ID: id, Stale: true, LastAttempt: Attempt{Status: "failed", ErrorCode: "cache_unavailable", Message: "历史检测结果无法读取，原文件保留"}}}
			} else {
				backfillResultRevision(&row)
				backfillHTTPObservation(&row, accounts[id], accounts[id].ID != "", s.now().UTC())
				row.Snapshot.ProbeHistory = normalizeProbeHistory(row.Snapshot.ProbeHistory)
				backfillProbeHistory(&row.Snapshot, s.now().UTC())
				row.Snapshot.HTTPObservation = nil
				row.Snapshot.Persisted = true
				if row.Snapshot.LastAttempt.Status == "queued" || row.Snapshot.LastAttempt.Status == "running" {
					row.Snapshot.LastAttempt.Status = "cancelled"
					row.Snapshot.LastAttempt.ErrorCode = "interrupted"
					row.Snapshot.LastAttempt.Message = "上次检测已随服务停止中断，不会自动重放"
					row.Snapshot.Persisted = false
				}
			}
		}
		s.mu.Lock()
		if !s.loaded[id] {
			if !missing {
				s.rows[id] = row
			}
			s.loaded[id] = true
		}
		s.mu.Unlock()
	}
}
