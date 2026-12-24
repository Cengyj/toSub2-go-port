package replenish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"reflect"
	"strings"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
)

// The pointer names the operation, including when its outcome is still
// unknown. Only a confirmed run for this instance and remote account can
// settle a missing, previously accepted upload.
func (s *Service) selectedDeletionPath(instance, id string) string {
	key := sha256.Sum256([]byte(instance + "\x00" + id))
	return s.path("sub2api", "account-deletions/"+hex.EncodeToString(key[:]))
}

func (s *Service) DeleteSub2Account(ctx context.Context, operationID string, rev int64, configRev, remoteID string, observedAt time.Time) (Run, error) {
	if !remote.ValidSub2AccountID(remoteID) || rev < 0 || configRev == "" || observedAt.IsZero() {
		return Run{}, ErrPolicy
	}
	return s.run(ctx, Run{Target: "sub2api", Action: "delete-account", OperationID: operationID, PolicyRevision: rev, ConfigRevision: configRev, RemoteID: remoteID, SelectedAt: observedAt.UTC()}, nil)
}

func selectedRemoteAccount(records []remote.Record, id string) *remote.Record {
	var found *remote.Record
	for i := range records {
		row := &records[i]
		if row.RemoteID == id {
			if !row.InScope || found != nil {
				return nil
			}
			found = row
		}
	}
	return found
}

func projectMarkerDigest(marker string) string {
	if marker == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(marker))
	return hex.EncodeToString(sum[:])
}

// Do not expose creation metadata or free-form notes in the public account
// DTO. A visible foreign note also prevents attributing a redacted row by ID
// alone when an observation is reloaded to recompute advance eligibility.
func selectionDigest(row *remote.Record) string {
	digest := row.Sub2SelectionDigest()
	if row.UnrecognizedNote {
		return "n:" + digest
	}
	if digest != "" {
		return "c:" + digest
	}
	return ""
}

func validSelectionHash(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validSelectionStamp(stamp string) bool {
	return (strings.HasPrefix(stamp, "c:") || strings.HasPrefix(stamp, "n:")) && validSelectionHash(stamp[2:])
}

func selectionHasUnknownNote(digest string) bool {
	return digest != "" && (!validSelectionStamp(digest) || digest[0] == 'n')
}

// An empty checked map is affirmative evidence. An explicit empty or null
// value for this ID cannot stand for a missing marker or note.
func (s *storedObservation) selectionEvidence(id string) (string, string, bool) {
	project, marked := s.ProjectMarkerDigests[id]
	stamp, stamped := s.SelectionDigests[id]
	if !s.SelectionIdentityChecked || s.ProjectMarkerDigests == nil || s.SelectionDigests == nil || marked && !validSelectionHash(project) ||
		stamped && !validSelectionStamp(stamp) {
		return "", "", false
	}
	return project, stamp, true
}

func unsentDeletionCode(err error) string {
	if reason := code(err); reason != "upload_unsent" {
		return reason
	}
	return "delete_unsent"
}

func (s *Service) deleteSelectedAccount(ctx context.Context, p Policy, c Connection, r *Run) (resultCode string) {
	r.CleanupResults = []CleanupResult{{OperationID: r.OperationID, RemoteID: r.RemoteID,
		ObservedAt: r.SelectedAt, Outcome: "not_sent", Code: "not_attempted"}}
	result := &r.CleanupResults[0]
	defer func() {
		result.Code = resultCode
		cleanupTotals(r)
	}()
	if pending, err := s.pendingAccountDeletion(c.BaseURL, r.RemoteID); err != nil {
		return code(err)
	} else if pending != "" {
		result.OperationID = pending
		return "cleanup_verification_pending"
	}
	// The request identifies the account as displayed to the operator. Capture
	// that record before the live preflight replaces the observation on disk.
	var saved storedObservation
	err := read(s.path(r.Target, "observation"), &saved)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return code(err)
	}
	// An empty, present map confirms that the last observation checked for
	// this evidence. Older public snapshots cannot disprove a cleared note
	// or a replaced account and remain display-only until observed again.
	project, stamp, confirmed := saved.selectionEvidence(r.RemoteID)
	if !confirmed || saved.Schema != 2 || saved.Revision != r.ConfigRevision || !saved.Summary.Complete ||
		sourceScope(saved.Summary.SourceScope) != p.SourceScope || !saved.Summary.At.Equal(r.SelectedAt) || !freshHealth(r.SelectedAt, time.Now()) {
		return "delete_account_unavailable"
	}
	selected := selectedRemoteAccount(saved.Summary.Records, r.RemoteID)
	if selected == nil {
		return "delete_account_unavailable"
	}
	result.UpstreamStatus = selected.UpstreamStatus
	if selected.Account != nil {
		result.Email, result.AccountName = selected.Account.Email, selected.Account.Name
	}
	observed, _, err := s.observe(ctx, r.Target, p, c, r)
	if err != nil {
		result.HTTPStatus = httpStatus(err)
		return code(err)
	}
	live := selectedRemoteAccount(observed.Records, r.RemoteID)
	if live == nil || live.Binding != selected.Binding || projectMarkerDigest(live.ProjectMarker) != project ||
		selectionDigest(live) != stamp ||
		!reflect.DeepEqual(live.Account, selected.Account) {
		return "delete_account_unavailable"
	}
	target, ok := c.Adapter.(interface {
		DeleteAccount(context.Context, string) error
	})
	if !ok {
		return "delete_unsent"
	}
	beforeSend := func() error {
		if err := s.publishDeletionIntent(ctx, c, r, result); err != nil {
			return err
		}
		now := time.Now()
		if !freshHealth(r.SelectedAt, now) || !freshHealth(observed.At, now) {
			return conditionUnavailable("delete_account_unavailable")
		}
		return nil
	}
	err = target.DeleteAccount(remote.WithBeforeSend(ctx, beforeSend), r.RemoteID)
	r.HTTPStatus = httpStatus(err)
	result.HTTPStatus = r.HTTPStatus
	if errors.Is(err, remote.ErrUnsent) {
		result.Outcome = "not_sent"
		return unsentDeletionCode(err)
	}
	r.CleanupDispatched = 1
	switch {
	case err == nil:
		result.Outcome, result.Code = "deleted", "delete_confirmed"
		cleanupTotals(r)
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
		result.Outcome = "rejected"
		return code(err)
	case errors.Is(err, remote.ErrRejected):
		result.Outcome = "rejected"
		if r.HTTPStatus == http.StatusNotFound {
			return "delete_account_not_found_or_forbidden"
		}
		return "delete_rejected"
	default:
		result.Outcome = "unknown"
		r.Pending = 1
		return "delete_unknown"
	}
}
