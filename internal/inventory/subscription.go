package inventory

import (
	"context"
	"math"
	"strings"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/protocol"
)

// SubscriptionObservation contains only an identity-verified live observation.
// A nil expiry explicitly means unknown; it never inherits a token lifetime.
type SubscriptionObservation struct {
	PlanType   string
	Source     string
	ObservedAt time.Time
	AccountID  string
	ExpiresAt  *string
}

func subscriptionExpiry(value string) (string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", true
	}
	date, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || date.IsZero() || date.UTC().Year() < 1 || date.UTC().Year() > 9999 {
		return "", false
	}
	return date.UTC().Format(time.RFC3339Nano), true
}

func subscriptionSource(source string) bool {
	return source == "chatgpt_accounts" || source == "chatgpt_subscriptions"
}

// CommitSubscription keeps the query's item lease through the local commit.
// Metadata must not append an operation event or replace a recovery code.
func (l *QueryLease) CommitSubscription(ctx context.Context, observation SubscriptionObservation) (Item, error) {
	var updated Item
	if l == nil {
		return updated, ErrConflict
	}
	if ctx == nil {
		ctx = context.Background()
	}
	commitCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(l.Context(), cancel)
	defer cancel()
	defer stop()
	plan := accountplan.Normalize(observation.PlanType)
	if plan == "unknown" || !subscriptionSource(observation.Source) || observation.ObservedAt.IsZero() || observation.ObservedAt.UTC().Year() < 1 || observation.ObservedAt.UTC().Year() > 9999 {
		return updated, ErrInvalid
	}
	expires := ""
	if observation.ExpiresAt != nil {
		var ok bool
		expires, ok = subscriptionExpiry(*observation.ExpiresAt)
		if !ok {
			return updated, ErrInvalid
		}
	}
	err := l.withCurrent(commitCtx, func(rec record) error {
		if observation.AccountID == "" || observation.AccountID != rec.Item.Workspace {
			return ErrConflict
		}
		rec.Item.Plan, rec.Item.SubscriptionExpiresAt = plan, expires
		rec.Item.SubscriptionPlanCheckedAt = observation.ObservedAt.UTC()
		rec.Item.SubscriptionPlanSource, rec.Item.SubscriptionPlanStale = observation.Source, false
		rec.SubscriptionGeneration, rec.SubscriptionFingerprint = rec.Item.Generation, rec.Fingerprint
		var err error
		updated, err = l.repo.saveDisplayMetadata(commitCtx, rec)
		return err
	})
	return updated, err
}

func (r *Repository) saveDisplayMetadata(ctx context.Context, rec record) (Item, error) {
	if err := ctx.Err(); err != nil {
		return Item{}, err
	}
	if rec.Item.Revision < 1 || rec.Item.Revision == math.MaxInt64 {
		return Item{}, ErrConflict
	}
	rec.Item.Revision++
	rec.Item.Actions = LocalActions{}
	if err := r.writeRecord(ctx, r.itemPath(rec.Item.ID), rec); err != nil {
		return Item{}, err
	}
	rec.Item.Actions = rec.Item.ActionsForLocalMaterial()
	return copyItem(rec.Item), nil
}

// Imported subscription dates follow the same explicit-metadata precedence as
// account exports. Only subscription fields are eligible, never expires_at.
func importedSubscriptionExpiry(account map[string]any) string {
	creds, _ := account["credentials"].(map[string]any)
	extra, _ := account["extra"].(map[string]any)
	for _, fields := range []map[string]any{creds, extra} {
		if value, found := fields["subscription_expires_at"]; found {
			text, _ := value.(string)
			normalized, _ := subscriptionExpiry(text)
			return normalized
		}
	}
	access, _ := creds["access_token"].(string)
	idToken, _ := creds["id_token"].(string)
	metadata := protocol.ExtractOAuthTokenMetadata(protocol.TokenSet{AccessToken: access, IDToken: idToken})
	for _, fields := range []map[string]any{creds, extra} {
		for _, name := range []string{"chatgpt_account_id", "account_id"} {
			if workspace, _ := fields[name].(string); workspace != "" && workspace != metadata.ChatGPTAccountID {
				return ""
			}
		}
	}
	explicit, claim := accountplan.FromExplicitAccount(account), accountplan.Normalize(metadata.PlanType)
	if explicit != "unknown" && claim != "unknown" && explicit != claim {
		return ""
	}
	normalized, _ := subscriptionExpiry(metadata.SubscriptionExpiresAt)
	return normalized
}

func invalidateSubscription(rec *record, next Item) {
	i := &rec.Item
	i.Plan, i.SubscriptionExpiresAt = next.Plan, next.SubscriptionExpiresAt
	i.SubscriptionPlanStale = i.SubscriptionPlanStale || !i.SubscriptionPlanCheckedAt.IsZero() || i.SubscriptionPlanSource != ""
	i.SubscriptionPlanCheckedAt, i.SubscriptionPlanSource = time.Time{}, ""
	rec.SubscriptionGeneration, rec.SubscriptionFingerprint = 0, ""
}

// Use the provider's newly returned tokens before retaining an omitted old ID
// token. Otherwise its old plan/expiry can override a successful token rotation.
func updateRotatedSubscription(account map[string]any, tokens protocol.TokenSet) {
	creds, _ := account["credentials"].(map[string]any)
	extra, _ := account["extra"].(map[string]any)
	metadata := protocol.ExtractOAuthTokenMetadata(tokens)
	oldPlan, plan := accountplan.FromAccount(account), accountplan.Normalize(metadata.PlanType)
	if metadata.SubscriptionExpiryReported || plan != "unknown" && oldPlan != plan {
		// Keep an explicit unknown marker so a retained ID token cannot revive
		// the old date during parsing, recovery, reimport or service restart.
		creds["subscription_expires_at"] = ""
		delete(extra, "subscription_expires_at")
	}
	if metadata.SubscriptionExpiresAt != "" {
		creds["subscription_expires_at"] = metadata.SubscriptionExpiresAt
	}
	if plan != "unknown" {
		for _, fields := range []map[string]any{account, creds, extra} {
			for _, name := range []string{"chatgpt_plan_type", "plan_type", "planType", "subscription_plan", "https://api.openai.com/auth.chatgpt_plan_type"} {
				if _, exists := fields[name]; exists {
					fields[name] = plan
				}
			}
		}
		creds["plan_type"] = metadata.PlanType
	}
}
