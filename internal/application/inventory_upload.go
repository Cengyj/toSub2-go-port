package application

import (
	"context"
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func inventoryGrant(item inventory.Item, account map[string]any) (map[string]any, error) {
	creds, _ := account["credentials"].(map[string]any)
	extra, _ := account["extra"].(map[string]any)
	email, _ := creds["email"].(string)
	if item.ClientID != protocol.DefaultCodexClientID || creds["client_id"] != item.ClientID ||
		email == "" || !strings.EqualFold(email, item.Email) ||
		item.UserID == "" || creds["chatgpt_user_id"] != item.UserID ||
		item.Workspace == "" || creds["chatgpt_account_id"] != item.Workspace ||
		protocol.ValidateOAuthExportIdentity(creds, extra, item.Email) != nil {
		return nil, ErrInsightGrantIdentity
	}
	return creds, nil
}

func (c *AccountQualityController) InventoryUploadCheck(ctx context.Context, item inventory.Item, account map[string]any, validate func() error, record func(string) error) (func() error, error) {
	if c == nil || c.Service == nil {
		return nil, accountquality.ErrSettingsUnavailable
	}
	creds, err := inventoryGrant(item, account)
	if err != nil {
		return nil, err
	}
	access, _ := creds["access_token"].(string)
	if access == "" || !item.ExpiresAt.IsZero() && !time.Now().Before(item.ExpiresAt) {
		return nil, ErrInsightGrantUnavailable
	}
	grant := &AccountInsightGrant{Credentials: protocol.InsightCredentials{AccessToken: access, AccountID: item.Workspace, Email: item.Email, PlanType: item.Plan, AuthorizationMethod: jobs.AuthorizationMethodChatGPT}}
	check := func() error {
		if !item.ExpiresAt.IsZero() && !time.Now().Before(item.ExpiresAt) {
			return ErrInsightGrantUnavailable
		}
		return validate()
	}
	return c.Service.CheckInventoryUpload(ctx, accountquality.UploadProbe{Identity: item.ID, Validate: check, Run: func(ctx context.Context, opt modelprobe.Options) (modelprobe.Result, error) {
		client, close, e := c.newProbeClient(grant)
		if e != nil {
			return modelprobe.Result{}, e
		}
		defer close()
		return client.Probe(ctx, grant.Credentials, opt)
	}}, record)
}
func (c *AccountQualityController) RefreshInventory(ctx context.Context, i inventory.Item, account map[string]any) (protocol.TokenSet, error) {
	if i.State != "refreshing" || i.OperationID == "" {
		return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, inventory.ErrConflict)
	}
	creds, identityErr := inventoryGrant(i, account)
	if c == nil || identityErr != nil {
		return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, ErrInsightGrantIdentity)
	}
	refresh, _ := creds["refresh_token"].(string)
	if strings.TrimSpace(refresh) == "" {
		return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, ErrInsightGrantUnavailable)
	}
	doer, close, e := openReadOnlyTransport(c.cfg, &AccountInsightGrant{}, c.transportFactory)
	if e != nil {
		return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, e)
	}
	defer close()
	if err := ctx.Err(); err != nil {
		return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, err)
	}
	tokens, err := protocol.RefreshOAuthTokenOnce(ctx, doer, "https://auth.openai.com", i.ClientID, refresh)
	if transport.IsRequestDefinitelyUnsent(err) {
		return protocol.TokenSet{}, errors.Join(inventory.ErrRefreshUnsent, err)
	}
	return tokens, err
}
