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

	for _, item := range items {
		// A second explicit upload can leave more than one recorded account.
		// Each accepted operation still belongs to the project after the user
		// switches targets or removes the local material.
		for _, event := range item.History {
			if event.State == "accepted" && event.Target == target && event.Instance == c.BaseURL && event.Binding != "" {
				previous := item
				previous.Binding, previous.RemoteID = event.Binding, event.RemoteID
				inventoryByBinding[event.Binding] = previous
				if event.RemoteID != "" {
					inventoryByRemoteID[event.RemoteID] = true
				}
			}
		}
		if item.Target == target && item.Instance == c.BaseURL && item.Binding != "" {
			switch item.State {
			case "dispatching", "upload_unknown", "accepted", "quota_pending", "verified", "deleting", "delete_unknown":
				inventoryByBinding[item.Binding] = item
				if item.RemoteID != "" {
					inventoryByRemoteID[item.RemoteID] = true
				}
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
		}
	}
	// Keep the whole listing for duplicate/limit checks and reconciliation.
	// Adapters may share the observation slice with another preflight.
	obs.Records = slices.Clone(obs.Records)
	seenMarker := make(map[string]bool)
	for n := range obs.Records {
		row := &obs.Records[n]
		if row.InScope && inventoryByRemoteID[row.RemoteID] && row.Reason == "file_identity_unconfirmed" {
			return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
		}
		item, exists := inventoryByBinding[row.Binding]
		manual, found := manualByMarker[row.ProjectMarker]
		var marker string
		switch {
		case exists && (item.RemoteID == "" || item.RemoteID == row.RemoteID):
			if row.InScope && !obs.IdentitiesRedacted && !bound(item, *row) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			marker = row.Binding
		case found && (manual.RemoteID == "" || manual.RemoteID == row.RemoteID):
			if row.InScope && !obs.IdentitiesRedacted && (!strings.EqualFold(manual.Email, row.Email) || manual.UserID != row.UserID || manual.AccountID != row.AccountID) {
				return remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectIdentity
			}
			marker = row.ProjectMarker
		case row.InScope && obs.IdentitiesRedacted && inventoryByRemoteID[row.RemoteID]:
			// Some earlier versions kept the marker in a hidden field. An
			// exact receipt ID still identifies a visible project record.
			marker = row.RemoteID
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
