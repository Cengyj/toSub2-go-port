package replenish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"reflect"
	"time"

	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

// The pointer names the operation, including when its outcome is still
// unknown. Only a confirmed run for this instance and remote account can
// settle a missing, previously accepted upload.
func (s *Service) selectedDeletionPath(instance, id string) string {
	key := sha256.Sum256([]byte(instance + "\x00" + id))
	return s.path("sub2api", "account-deletions/"+hex.EncodeToString(key[:]))
}

func (s *Service) selectedDeletionConfirmed(instance string, item inventory.Item) (bool, error) {
	var operationID string
	err := read(s.selectedDeletionPath(instance, item.RemoteID), &operationID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !ValidID(operationID) {
		return false, ErrStorage
	}
	var run Run
	if err = read(s.runPath("sub2api", operationID), &run); err != nil {
		return false, err
	}
	if run.Schema != 1 || run.Target != "sub2api" || run.Action != "delete-account" || run.OperationID != operationID || run.RemoteID != item.RemoteID {
		return false, ErrStorage
	}
	return run.Code == "delete_confirmed" && run.Cleaned == 1 && !item.UploadedAt.IsZero() && !item.UploadedAt.After(run.SelectedAt), nil
}

// DeleteSub2Account acts on one observed remote account. Its own operation
// journal is independent of any local credential and of automatic cleanup.
func (s *Service) DeleteSub2Account(ctx context.Context, operationID string, rev int64, configRev, remoteID string, observedAt time.Time) (Run, error) {
	if !remote.ValidSub2AccountID(remoteID) || rev < 0 || configRev == "" || observedAt.IsZero() {
		return Run{}, ErrPolicy
	}
	return s.run(ctx, Run{Target: "sub2api", Action: "delete-account", OperationID: operationID, PolicyRevision: rev, ConfigRevision: configRev, RemoteID: remoteID, SelectedAt: observedAt.UTC()})
}

func selectedRemoteAccount(observation Summary, id string) *remote.Record {
	var found *remote.Record
	for i := range observation.Records {
		row := &observation.Records[i]
		if row.RemoteID == id {
			if !row.InScope || found != nil {
				return nil
			}
			found = row
		}
	}
	return found
}

func (s *Service) deleteSelectedAccount(ctx context.Context, p Policy, c Connection, r *Run) string {
	// The request identifies the account as displayed to the operator. Capture
	// that record before the live preflight replaces the observation on disk.
	var saved storedObservation
	err := read(s.path(r.Target, "observation"), &saved)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return code(err)
	}
	if saved.Schema != 2 || saved.Revision != r.ConfigRevision || !saved.Summary.Complete ||
		sourceScope(saved.Summary.SourceScope) != p.SourceScope || !saved.Summary.At.Equal(r.SelectedAt) || !freshHealth(r.SelectedAt, time.Now()) {
		return "delete_account_unavailable"
	}
	selected := selectedRemoteAccount(saved.Summary, r.RemoteID)
	if selected == nil {
		return "delete_account_unavailable"
	}
	observed, _, err := s.observe(ctx, r.Target, p, c, r)
	if err != nil {
		return code(err)
	}
	live := selectedRemoteAccount(observed, r.RemoteID)
	if live == nil || live.Binding != selected.Binding || !reflect.DeepEqual(live.Account, selected.Account) {
		return "delete_account_unavailable"
	}
	target, ok := c.Adapter.(interface {
		DeleteAccount(context.Context, string) error
	})
	if !ok {
		return "delete_unsent"
	}
	beforeSend := func() error {
		if err := s.current(ctx, r, c); err != nil {
			return err
		}
		// A crashed owner after this point may have sent the request. Replays
		// must return that uncertainty without a second mutation.
		intent := *r
		intent.Pending = 1
		if err := commit(ctx, s.runPath(r.Target, r.OperationID), intent); err != nil {
			return err
		}
		if err := commit(ctx, s.selectedDeletionPath(c.BaseURL, r.RemoteID), r.OperationID); err != nil {
			return err
		}
		return s.current(ctx, r, c)
	}
	err = target.DeleteAccount(remote.WithBeforeSend(ctx, beforeSend), r.RemoteID)
	r.HTTPStatus = httpStatus(err)
	if errors.Is(err, remote.ErrUnsent) {
		if reason := code(err); reason != "upload_unsent" {
			return reason
		}
		return "delete_unsent"
	}
	r.CleanupDispatched = 1
	switch {
	case err == nil:
		r.Cleaned = 1
		// A restart during the readback must still report the confirmed
		// deletion, with the timestamp and account ID from this operation.
		r.Code, r.FinishedAt = "delete_confirmed", time.Now().UTC()
		if e := commit(context.WithoutCancel(ctx), s.runPath(r.Target, r.OperationID), *r); e != nil {
			return r.Code
		}
		if _, _, e := s.observe(ctx, r.Target, p, c, r); e != nil {
			r.InspectionCode = code(e)
			r.HTTPStatus = 0 // The follow-up observation has its own result.
		}
		return r.Code
	case managementRefused(code(err)):
		return code(err)
	case errors.Is(err, remote.ErrRejected):
		if r.HTTPStatus == http.StatusNotFound {
			return "delete_account_not_found_or_forbidden"
		}
		return "delete_rejected"
	default:
		r.Pending = 1
		return "delete_unknown"
	}
}
