package replenish

import (
	"context"
	"errors"
	"slices"
	"strings"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

var ErrProjectUploads = errors.New("当前项目的上传归属无法核实")
var ErrProjectIdentity = errors.New("带有本地上传标记的远端身份无法唯一核实")

func (s *Service) scopeObservation(ctx context.Context, target string, p Policy, c Connection, obs remote.Observation, items []inventory.Item) (remote.Observation, error) {
	if p.SourceScope != SourceProject {
		return obs, nil
	}
	inventoryByBinding := make(map[string]inventory.Item)
	inventoryByRemoteID := make(map[string]bool)
	unboundProjectItem := false
	for _, item := range items {
		if item.Target != target || item.Instance != c.BaseURL || item.Binding == "" {
			continue
		}
		switch item.State {
		case "dispatching", "upload_unknown", "accepted", "quota_pending", "verified", "deleting", "delete_unknown":
			inventoryByBinding[item.Binding] = item
			if item.RemoteID != "" {
				inventoryByRemoteID[item.RemoteID] = true
			} else {
				unboundProjectItem = true
			}
		}
	}
	uploads, err := s.repo.ProjectUploads(ctx, target, c.BaseURL)
	if err != nil {
		return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectUploads
	}
	manualByMarker := make(map[string]inventory.ProjectUpload, len(uploads))
	for _, ref := range uploads {
		manualByMarker[ref.Marker] = ref
		if ref.RemoteID != "" {
			inventoryByRemoteID[ref.RemoteID] = true
		} else {
			unboundProjectItem = true
		}
	}
	// Keep the whole listing for duplicate/limit checks and reconciliation.
	// Adapters may share the observation slice with another preflight.
	obs.Records = slices.Clone(obs.Records)
	seenMarker := make(map[string]bool)
	for n := range obs.Records {
		row := &obs.Records[n]
		// Older Sub2API uploads placed their marker in extra. A scoped key
		// cannot read that field or the current identity of a historical ID.
		if row.InScope && obs.IdentitiesRedacted && (inventoryByRemoteID[row.RemoteID] || unboundProjectItem) {
			return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
		}
		if row.InScope && inventoryByRemoteID[row.RemoteID] && row.Reason == "file_identity_unconfirmed" {
			return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
		}
		item, exists := inventoryByBinding[row.Binding]
		manual, found := manualByMarker[row.ProjectMarker]
		var marker string
		switch {
		case exists && (item.RemoteID == "" || item.RemoteID == row.RemoteID):
			if row.InScope && !bound(item, *row) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			marker = row.Binding
		case found && (manual.RemoteID == "" || manual.RemoteID == row.RemoteID):
			if row.InScope && (!strings.EqualFold(manual.Email, row.Email) || manual.UserID != row.UserID || manual.AccountID != row.AccountID) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			marker = row.ProjectMarker
		}
		row.InScope = row.InScope && marker != ""
		if marker != "" {
			if priorInScope, duplicate := seenMarker[marker]; duplicate && (priorInScope || row.InScope) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			seenMarker[marker] = row.InScope
		}
	}
	return obs, nil
}
