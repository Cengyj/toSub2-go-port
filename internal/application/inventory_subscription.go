package application

import (
	"context"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

// RefreshInventorySubscription shares the account subscription protocol but
// commits under an inventory lease, without creating or executing a Job.
func RefreshInventorySubscription(ctx context.Context, grant *AccountInsightGrant, client *protocol.InsightsClient, options protocol.InsightsOptions) (inventory.Item, protocol.InsightResult, error) {
	var result protocol.InsightResult
	if grant == nil || grant.InventoryLease == nil || client == nil {
		return inventory.Item{}, result, ErrInsightGrantUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return inventory.Item{}, result, err
	}
	if grant.ExpiresAt != nil && !time.Now().Before(*grant.ExpiresAt) {
		return inventory.Item{}, result, ErrSubscriptionAuthorizationExpired
	}
	if err := grant.Validate(); err != nil {
		return inventory.Item{}, result, err
	}
	queryCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(grant.Context(), cancel)
	defer cancel()
	defer stop()
	result = client.QuerySubscription(queryCtx, grant.Credentials, options)
	if err := ctx.Err(); err != nil {
		return inventory.Item{}, result, err
	}
	if queryCtx.Err() != nil {
		return inventory.Item{}, result, jobs.ErrAccountQuerySuperseded
	}
	if err := grant.Validate(); err != nil {
		return inventory.Item{}, result, err
	}
	subscription := result.Subscription
	if subscription == nil || !subscription.IdentityVerified || subscription.Scope != "account" || subscription.AccountID != grant.Credentials.AccountID || accountplan.Normalize(subscription.PlanType) == "unknown" {
		failure := protocol.InsightError{Component: "subscription", Code: "subscription_unconfirmed", Message: "未取得可确认的当前套餐，已保留上次结果；未重新登录"}
		if len(result.Errors) != 0 {
			failure = result.Errors[0]
		}
		return inventory.Item{}, result, &SubscriptionRefreshError{Failure: failure}
	}
	updated, err := grant.InventoryLease.CommitSubscription(ctx, inventory.SubscriptionObservation{
		PlanType: subscription.PlanType, Source: subscription.Source, ObservedAt: subscription.ObservedAt,
		AccountID: subscription.AccountID, ExpiresAt: subscription.ExpiresAt,
	})
	return updated, result, err
}
