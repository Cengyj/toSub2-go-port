package accountinsight

import (
	"os"
	"strings"

	"tosub2-go-port/internal/protocol"
)

func (s *Service) listAccounts() ([]Account, error) {
	var list []Account
	var err error
	if s.provider.ListAccounts != nil {
		list, err = s.provider.ListAccounts()
	} else {
		list = s.provider.Accounts()
	}
	if err != nil {
		// Provider failures may contain paths or credentials. Keep the public
		// failure closed and never use an accompanying partial inventory.
		return nil, ErrAccountsUnavailable
	}
	return list, nil
}

func (s *Service) lookupAccount(id string) (Account, bool, error) {
	if s.provider.LookupAccount != nil {
		a, ok, err := s.provider.LookupAccount(id)
		if err != nil || ok && a.ID != id {
			return Account{}, false, ErrAccountsUnavailable
		}
		return a, ok, nil
	}
	list, err := s.listAccounts()
	if err != nil {
		return Account{}, false, err
	}
	a, ok := accountMap(list)[id]
	return a, ok, nil
}

func (s *Service) automaticAllowed(id string) bool {
	return s.provider.AutomaticAllowed == nil || s.provider.AutomaticAllowed(id)
}

// Explicit selections only depend on their own subjects when the provider can
// resolve them directly. A broken unrelated credential cannot disable a valid
// account. A partial selection is never used for admission.
func (s *Service) selectedAccounts(ids []string) (map[string]Account, error) {
	if s.provider.LookupAccount == nil {
		list, err := s.listAccounts()
		return accountMap(list), err
	}
	out := make(map[string]Account, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		a, ok, err := s.lookupAccount(id)
		if err != nil {
			return nil, err
		}
		if ok {
			out[id] = a
		}
	}
	return out, nil
}

func (s *Service) automaticSelections(accounts map[string]Account) map[string]bool {
	out := make(map[string]bool, len(accounts))
	for id := range accounts {
		out[id] = s.automaticAllowed(id)
	}
	return out
}

// When the inventory is unavailable at startup, restore only identifiable
// observations. They stay unavailable for work until the owner is verified.
// Unknown files and cache bytes remain untouched, including orphan candidates.
func (s *Service) restoreUnconfirmedSnapshots() {
	entries, err := os.ReadDir(s.disk.Root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if len(name) != 69 || !strings.HasSuffix(name, ".json") || !entry.Type().IsRegular() {
			continue
		}
		var row storedSnapshot
		if s.read(name, &row) != nil || row.SchemaVersion != 1 || row.Snapshot.ID == "" || snapshotFile(row.Snapshot.ID) != name {
			// The candidate itself may be damaged after replacement. A verified
			// journal can still identify and retain the previous observation.
			var pending snapshotPending
			if s.read(name+".pending", &pending) != nil || !validSnapshotPending(pending, pending.ID) || snapshotFile(pending.ID) != name {
				continue
			}
			row.Snapshot.ID = pending.ID
		}
		if s.readSnapshot(row.Snapshot.ID, &row) != nil {
			continue
		}
		s.restoreSnapshot(row)
	}
}

// Do not attach a retired provider's result or cooldown to another grant.
// Keep the original file for diagnosis and normal account retention.
func (s *Service) restoreSnapshot(row storedSnapshot) {
	snap := &row.Snapshot
	if _, err := protocol.NormalizeAuthorizationMethod(snap.AuthorizationMethod); err != nil {
		return
	}
	snap.Stale = true
	if snap.LastAttempt.Status == "running" || snap.LastAttempt.Status == "queued" {
		snap.LastAttempt.Status = "cancelled"
		snap.LastAttempt.Message = "上次查询已随服务停止中断"
	}
	s.snapshots[snap.ID] = row
}
