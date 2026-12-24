package inventoryremote

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/sub2api"
)

var sub2CleanupProofPattern = regexp.MustCompile(`^sub2_account_(error|cooldown|quota):[a-f0-9]{64}$`)

type sub2RepairFailuresKey struct{}

type sub2RepairGuard struct {
	revisions map[string]string // all children, empty revision unless rejected
	skipped   []int64           // ordered IDs without a child
	absence   *Sub2AbsenceGuard
}

// WithSub2RepairFailures pins the original 401 population for one automatic
// maintenance request. The parent owns the immutable, sorted skip list.
func WithSub2RepairFailures(ctx context.Context, revisions map[string]string, skipped ...int64) context.Context {
	return context.WithValue(ctx, sub2RepairFailuresKey{}, &sub2RepairGuard{revisions: revisions, skipped: skipped})
}

func Sub2CleanupAfterRepair(ctx context.Context, row Record) bool {
	guard, _ := ctx.Value(sub2RepairFailuresKey{}).(*sub2RepairGuard)
	if guard == nil {
		// Ordinary manual observations have no repair evidence. A live
		// selection made under a parent cannot outlive that parent.
		return row.sub2RepairEvidence == nil && row.sub2Absent == nil
	}
	if len(guard.skipped) > 0 {
		id, err := strconv.ParseInt(row.RemoteID, 10, 64)
		if err != nil {
			return false
		}
		if _, skipped := slices.BinarySearch(guard.skipped, id); skipped {
			return row.UpstreamStatus == http.StatusUnauthorized && row.sub2RepairEvidence == guard && row.sub2Absent != nil
		}
	}
	if row.UpstreamStatus == http.StatusUnauthorized {
		return row.sub2RepairEvidence == guard && row.sub2Absent == nil
	}
	// A changed 401 cannot use the independent 402/403/429 rule.
	_, original := guard.revisions[row.RemoteID]
	return !original
}

func sub2CleanupStatus(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusPaymentRequired || status == http.StatusForbidden || status == http.StatusTooManyRequests
}

// Sub2CleanupEligible describes an account-level HTTP error selected by the
// operator's cleanup policy. It does not claim that the grant is irrecoverable.
func Sub2CleanupEligible(r Record, now time.Time) bool {
	if (r.UpstreamStatus == http.StatusTooManyRequests) != strings.HasPrefix(r.CleanupProof, "sub2_account_quota:") {
		return false
	}
	return r.InScope && ValidSub2AccountID(r.RemoteID) && r.Account != nil && r.Source == scopedAccountSource &&
		sub2CleanupStatus(r.UpstreamStatus) && sub2CleanupProofPattern.MatchString(r.CleanupProof) &&
		provedTime(r.ProofAt, now) && provedTime(r.ObservedAt, now) &&
		(strings.HasPrefix(r.CleanupProof, "sub2_account_error:") || r.sub2CleanupUntil != nil && now.Before(*r.sub2CleanupUntil))
}

// Older observations retained the temporary error but lost its cutoff.
// Only explicit cooldowns and rate limits need this evidence. A permanent
// account error or independent scheduling setting follows the listing.
func (r *Record) Sub2SchedulingExpired(now time.Time) bool {
	// An older identity veto returned before projecting the diagnostic.
	// These account errors on an active row came from a cooldown, but
	// that cache omitted its cutoff. Ordinary restricted rows have no code.
	if r.State == Unknown {
		switch r.UpstreamStatus {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden:
			return r.SchedulingBlockUntil == nil && r.CleanupStatus == "unavailable" &&
				r.Source == scopedAccountSource && r.Reason == "scoped_grant_redacted" &&
				r.Account != nil && r.Account.Status == "active" && (r.Account.Schedulable == nil || *r.Account.Schedulable)
		}
		return false
	}
	if r.State != Rejected && r.State != Limited {
		return false
	}
	if r.SchedulingBlockUntil != nil {
		return !now.Before(*r.SchedulingBlockUntil)
	}
	return r.Reason == "remote_oauth_401_cooldown" ||
		r.Reason == "upstream_429" && r.UpstreamStatus == http.StatusTooManyRequests && r.Account != nil && r.Account.Status == "active" ||
		strings.HasPrefix(r.CleanupProof, "sub2_account_cooldown:") || strings.HasPrefix(r.CleanupProof, "sub2_account_quota:")
}

// The response fields are current account state, not the management request's
// HTTP status. Original messages stay in memory; only a fingerprint is retained
// so the final preflight can detect a changed failure or a replacement account.
func readSub2CleanupEvidence(r *Record, account map[string]any, now time.Time) {
	status, until := sub2api.AccountDiagnostic(account, now)
	source, evidence := "", ""
	if !until.IsZero() {
		source, evidence = "cooldown", until.Format(time.RFC3339Nano)+"\x00"+str(account["temp_unschedulable_reason"])
		r.sub2CleanupUntil = new(until)
	} else if status != 0 {
		source, evidence = "error", str(account["error_message"])
	}
	if status == 0 {
		// For OpenAI OAuth, Sub2API sets these paired fields after an actual
		// account-wide 429. Model-only limits and usage snapshots are separate.
		limited, reset := instant(account["rate_limited_at"]), instant(account["rate_limit_reset_at"])
		if !limited.IsZero() && !limited.After(now) && reset.After(now) && reset.After(limited) {
			status, source, evidence = 429, "rate_limit", limited.Format(time.RFC3339Nano)+"\x00"+reset.Format(time.RFC3339Nano)
			r.sub2CleanupUntil = new(reset)
		}
	}
	if status == 0 {
		// The restricted DTO omits these fields. A generic error does not
		// establish which of the operator-selected status codes occurred.
		_, hasError := account["error_message"]
		_, hasCooldown := account["temp_unschedulable_until"]
		_, hasRateLimit := account["rate_limited_at"]
		if str(account["status"]) == "error" || !fullSub2Account(account) && !hasError && !hasCooldown && !hasRateLimit {
			r.CleanupStatus = "unavailable"
		} else {
			r.CleanupStatus = "no_match"
		}
		return
	}
	r.UpstreamStatus = status
	// The manager's scheduling block can outlast the stricter proof needed
	// for cleanup. Do not share a mutable timestamp with the private guard.
	if r.sub2CleanupUntil != nil {
		r.SchedulingBlockUntil = new(*r.sub2CleanupUntil)
	}
	if status == http.StatusTooManyRequests {
		proof, deadline := sub2QuotaCleanupEvidence(r, account, source, now)
		if proof == "" || !now.Before(deadline) {
			r.CleanupStatus, r.State, r.Reason = "no_match", Limited, "upstream_429"
			return
		}
		source, evidence, r.sub2CleanupUntil = "quota", evidence+"\x00"+proof, &deadline
	} else if _, valid := codexGrantClaims(sub2api.RemoteCredentialEvidence(mapping(account["credentials"])), mapping(account["extra"])); !valid {
		// A conflicting grant vetoes cleanup. It cannot cancel an
		// independently observed block on an otherwise active account.
		if source == "cooldown" && r.State != Disabled && r.Account != nil && r.Account.Status == "active" {
			r.setSub2Diagnostic(status, source)
		}
		r.CleanupStatus = "unavailable"
		return
	}
	r.CleanupStatus = "matched"
	r.ProofAt = now
	// updated_at also changes for quota/probe metadata. The creation identity,
	// actual error evidence and explicit settings below fence the deletion;
	// an unrelated timestamp must not indefinitely postpone an unchanged 401.
	r.CleanupProof = "sub2_account_" + source + ":" + digest([]byte(evidence+"\x00"+str(account["created_at"])))
	r.setSub2Diagnostic(status, source)
}

func (r *Record) setSub2Diagnostic(status int, source string) {
	r.State, r.Reason = Rejected, "remote_account_http_error"
	if status == 402 || status == 429 {
		r.State = Limited
	}
	if status == 401 && source == "cooldown" {
		r.Reason = "remote_oauth_401_cooldown"
	}
}

func (s *subTarget) Delete(ctx context.Context, selected Record) error {
	if !Sub2CleanupEligible(selected, time.Now()) || !Sub2CleanupAfterRepair(ctx, selected) {
		return errors.Join(ErrUnsent, ErrNotOwned)
	}
	current, err := s.Observe(ctx)
	if err != nil {
		return errors.Join(ErrUnsent, err)
	}
	if !current.Complete {
		return errors.Join(ErrUnsent, ErrIncomplete)
	}
	var match *Record
	for i := range current.Records {
		row := &current.Records[i]
		if row.RemoteID == selected.RemoteID {
			if match != nil {
				return errors.Join(ErrUnsent, ErrNotOwned)
			}
			match = row
		}
	}
	if match == nil || !Sub2CleanupEligible(*match, time.Now()) || !Sub2CleanupAfterRepair(ctx, *match) || match.Binding != selected.Binding ||
		match.UnrecognizedNote != selected.UnrecognizedNote || !reflect.DeepEqual(match.sub2SelectionDigest, selected.sub2SelectionDigest) ||
		match.ProjectMarker != selected.ProjectMarker || !reflect.DeepEqual(match.Account, selected.Account) ||
		match.UpstreamStatus != selected.UpstreamStatus || match.CleanupProof != selected.CleanupProof {
		return errors.Join(ErrUnsent, ErrNotOwned)
	}
	if err := validateObservation(ctx, current); err != nil {
		return err
	}
	if selected.sub2Absent != nil {
		if match.sub2Absent == nil || *selected.sub2Absent != *match.sub2Absent {
			return errors.Join(ErrUnsent, ErrNotOwned)
		}
		// Publishing the intent can span several durable writes. Check
		// ownership afterwards so an intervening local import wins. Keep
		// the leases through the sole physical request and its cleanup.
		candidate := *match.sub2Absent
		candidate.Observed = Sub2Markers(current.Records)
		if !candidate.MarkersMatchListing() {
			return errors.Join(ErrUnsent, ErrNotOwned)
		}
		before := ctx
		var release func()
		defer func() {
			if release != nil {
				release()
			}
		}()
		ctx = WithBeforeSend(before, func() error {
			if err := CheckBeforeSend(before); err != nil {
				return err
			}
			var err error
			release, err = match.sub2RepairEvidence.absence.Hold(before, candidate)
			if errors.Is(err, ErrSub2LocalChanged) {
				return ErrSub2LocalChanged
			}
			if err != nil || release == nil {
				return ErrSub2LocalUnavailable
			}
			return before.Err()
		})
	}
	return s.DeleteAccount(withCleanupDeadline(ctx, &selected, match), selected.RemoteID)
}

// The durable intent and final configuration checks may outlast a temporary
// cooldown. Recheck both evidence clocks after that work.
func withCleanupDeadline(ctx context.Context, selected, live *Record) context.Context {
	return WithBeforeSend(ctx, func() error {
		if err := CheckBeforeSend(ctx); err != nil {
			return err
		}
		now := time.Now()
		if !Sub2CleanupEligible(*selected, now) || !Sub2CleanupEligible(*live, now) {
			return ErrNotOwned
		}
		return nil
	})
}
