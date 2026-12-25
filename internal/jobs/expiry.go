package jobs

import (
	"context"
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/protocol"
)

// NormalizeExpiry accepts an absolute RFC3339 timestamp. Human date formats
// and time zones belong at the input boundary, never in stored account data.
func NormalizeExpiry(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	expires, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || expires.IsZero() || expires.UTC().Year() < 1 || expires.UTC().Year() > 9999 {
		return "", errors.New("到期时间必须是包含时区的有效日期时间")
	}
	return expires.UTC().Format(time.RFC3339Nano), nil
}

// EffectiveExpiry is the single precedence rule for local account expiry.
// Access-token expiry is intentionally unrelated to this display metadata.
func EffectiveExpiry(job *Job) (expiresAt, source string) {
	if job != nil {
		if value, err := NormalizeExpiry(job.ManualExpiresAt); err == nil && value != "" {
			return value, "manual"
		}
		if value, err := NormalizeExpiry(job.SubscriptionExpiresAt); err == nil && value != "" {
			return value, "subscription"
		}
	}
	return "", "unknown"
}

func manualExpiryForValues(current string, values map[string]any) (string, bool, error) {
	value, present := values["manualExpiresAt"]
	if !present {
		return current, false, nil
	}
	text, ok := value.(string)
	if !ok {
		return "", true, errors.New("手工到期时间必须是日期时间字符串")
	}
	normalized, err := NormalizeExpiry(text)
	return normalized, true, err
}

func onlyManualExpiryValues(values map[string]any) bool {
	_, present := values["manualExpiresAt"]
	return present && len(values) == 1
}

var ErrManualExpiryChanged = errors.New("账号或手动到期时间已变化，请刷新后重新确认")

// ManualExpirySelection captures the identity and editable override shown to
// the user. Subscription observations can change independently of this field.
type ManualExpirySelection struct {
	ID, Email       string
	CreatedAt       time.Time
	ManualExpiresAt string
}

// SetManualExpiryContext edits local metadata only. A nil value explicitly
// clears the override. Running/queued authentication and credentials are not
// touched. A definite write failure restores the prior value; uncertainty
// after replacement keeps the visible new value and reports uncertain storage.
func (m *Manager) SetManualExpiryContext(ctx context.Context, id string, value *time.Time) (*Job, error) {
	return m.SetManualExpiryChecked(ctx, id, value, nil)
}

// SetManualExpiryChecked compares the original selection under the same lock
// as publication. A rejected stale request cannot acknowledge even a no-op.
func (m *Manager) SetManualExpiryChecked(ctx context.Context, id string, value *time.Time, expected *ManualExpirySelection) (*Job, error) {
	expires := ""
	if value != nil {
		var err error
		expires, err = NormalizeExpiry(value.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return nil, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if expected != nil {
		current := m.jobs[id]
		if !current.MatchesAccountIdentity(expected.ID, expected.Email, expected.CreatedAt) || current.ManualExpiresAt != expected.ManualExpiresAt {
			return nil, ErrManualExpiryChanged
		}
	}
	return m.setManualExpiryLocked(ctx, id, expires)
}

func (m *Manager) setManualExpiryLocked(ctx context.Context, id, expires string) (*Job, error) {
	return m.editLocalDisplayLocked(ctx, id, func(job *Job) bool {
		changed := job.ManualExpiresAt != expires
		job.ManualExpiresAt = expires
		return changed
	})
}

// editLocalDisplayLocked allows a local label or reminder to be edited while a
// query is in flight. The update returns whether its own value changed.
func (m *Manager) editLocalDisplayLocked(ctx context.Context, id string, update func(*Job) bool) (*Job, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.closing || m.rootCtx.Err() != nil {
		return nil, errors.New("job manager is shutting down")
	}
	job, ok := m.jobs[id]
	if !ok {
		return nil, osErrNotFound(id)
	}
	if m.deleting[emailKey(job.Email)] || m.importing[emailKey(job.Email)] {
		return nil, errors.New("account is being deleted or restored")
	}
	before := cloneJob(job)
	// An explicit same-value retry must flush any unresolved persistence error.
	if !update(job) && m.lastPersistError == nil {
		return before, nil
	}
	job.markDisplayUpdate()
	if err := applyManualExpiryCommitResult(job, before, m.persistLocked()); err != nil {
		return nil, err
	}
	return cloneJob(job), nil
}

// Pure metadata does not admit execution. Keep an already visible replacement
// on directory-sync failure, otherwise a later unrelated write would silently
// replace it with the old value. Its crash durability remains explicitly unknown.
func applyManualExpiryCommitResult(job, before *Job, err error) error {
	if err == nil {
		return nil
	}
	if metadataReplaced(err) {
		return &jobStageError{stage: ErrAdmissionUncertain, cause: err}
	}
	*job = *before
	return &jobStageError{stage: ErrAdmissionPersistence, cause: err}
}

// Saved claims are inspected only when the export omits an explicit expiry.
func subscriptionExpiry(account, credentials, extra map[string]any) string {
	for _, fields := range []map[string]any{credentials, extra} {
		if value, present := fields["subscription_expires_at"]; present {
			text, _ := value.(string)
			normalized, _ := NormalizeExpiry(text)
			return normalized
		}
	}
	return savedClaimSubscriptionExpiry(account, credentials, extra)
}

func savedClaimSubscriptionExpiry(account, credentials, extra map[string]any) string {
	access, _ := credentials["access_token"].(string)
	idToken, _ := credentials["id_token"].(string)
	metadata := protocol.ExtractOAuthTokenMetadata(protocol.TokenSet{AccessToken: access, IDToken: idToken})
	// Explicit export metadata can be newer than its tokens. Do not associate
	// an old workspace or tier's deadline with the selected account.
	for _, fields := range []map[string]any{credentials, extra} {
		for _, key := range []string{"chatgpt_account_id", "account_id"} {
			if expected, _ := fields[key].(string); strings.TrimSpace(expected) != "" && strings.TrimSpace(expected) != metadata.ChatGPTAccountID {
				return ""
			}
		}
	}
	exportedPlan, claimPlan := accountplan.FromExplicitAccount(account), accountplan.Normalize(metadata.PlanType)
	if exportedPlan != "unknown" && claimPlan != "unknown" && exportedPlan != claimPlan {
		return ""
	}
	normalized, _ := NormalizeExpiry(metadata.SubscriptionExpiresAt)
	return normalized
}
