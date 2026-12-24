package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

// ReadOnlyTransportFactory supplies a fixed transport without replacing grant
// acquisition, ownership, identity checks or the allowed protocol endpoints.
type ReadOnlyTransportFactory = readOnlyTransportFactory

var ErrInsightAuthorizationExpired = errors.New("saved observation authorization is expired")

func credentialQueryGateError(code string) error {
	switch code {
	case "":
		return nil
	case "busy":
		return jobs.ErrAccountQueryBusy
	case "recovery_pending":
		return ErrInsightRecoveryPending
	case "invalid_credentials":
		return ErrInsightGrantIdentity
	case "authorization_expired":
		return ErrInsightAuthorizationExpired
	default:
		return ErrInsightGrantUnavailable
	}
}

// LoadCredentialInsightGrant owns the same email lock as login/query workers,
// then the inventory item lock. It never creates a job or refreshes a token.
// Metadata revisions are optional admission CAS; the retained authorization
// identity remains bound to its generation and actual protected material.
func LoadCredentialInsightGrant(ctx context.Context, cfg config.Config, manager *jobs.Manager, repo *inventory.Repository, id string, revision, generation int64) (_ *AccountInsightGrant, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if manager == nil || repo == nil || !inventory.ValidItemID(id) || revision < 0 || generation < 0 {
		return nil, ErrInsightGrantUnavailable
	}
	hint, err := repo.GetState(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := credentialQueryGateError(inventory.QueryUnavailableReason(hint)); err != nil {
		return nil, err
	}
	emailLease, err := manager.ReserveEmailObservation(ctx, hint.Email)
	if err != nil {
		return nil, err
	}
	ctx = emailLease.Context()
	var lease *inventory.QueryLease
	var once sync.Once
	release := func() {
		once.Do(func() {
			if lease != nil {
				lease.Release()
			}
			emailLease.Release()
		})
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	checkAccount := func() error {
		if e := ctx.Err(); e != nil {
			return e
		}
		busy, e := manager.CheckInventoryAccount(ctx, hint.Email)
		if e != nil {
			if errors.Is(e, context.Canceled) || errors.Is(e, context.DeadlineExceeded) || errors.Is(e, jobs.ErrTOTPRecoveryPending) || errors.Is(e, jobs.ErrTOTPSetupVerificationPending) || errors.Is(e, jobs.ErrTOTPRecoveryRequired) {
				return e
			}
			return ErrInsightCredentialsUnavailable
		}
		if busy {
			return jobs.ErrAccountQueryBusy
		}
		return nil
	}
	if err := checkAccount(); err != nil {
		return nil, err
	}
	lease, err = repo.AcquireQuery(ctx, id, revision, generation)
	if err != nil {
		if errors.Is(err, inventory.ErrConflict) {
			return nil, jobs.ErrAccountQueryBusy
		}
		return nil, err
	}
	item := lease.Item()
	if item.ID != id || !strings.EqualFold(item.Email, hint.Email) {
		return nil, ErrInsightGrantIdentity
	}
	if err := checkAccount(); err != nil {
		return nil, err
	}
	material := lease.Material()
	account, err := material.Account()
	if err != nil {
		return nil, ErrInsightGrantUnavailable
	}
	creds, _ := account["credentials"].(map[string]any)
	extra, _ := account["extra"].(map[string]any)
	evidence, err := protocol.InspectOAuthExport(creds, extra, item.Email)
	if err != nil {
		return nil, ErrInsightGrantIdentity
	}
	email, emailOK := insightIdentityField([]map[string]any{creds, extra}, true, "email")
	workspace, workspaceOK := insightIdentityField([]map[string]any{creds, extra}, false, "chatgpt_account_id", "account_id")
	userSources := []map[string]any{creds, extra}
	for _, claims := range []map[string]any{evidence.Access, evidence.ID} {
		userSources = append(userSources, claims)
		for _, key := range []string{"auth", "https://api.openai.com/auth", "https://api.openai.com/profile"} {
			nested, _ := claims[key].(map[string]any)
			userSources = append(userSources, nested)
		}
	}
	user, userOK := insightIdentityField(userSources, false, "chatgpt_user_id")
	method, methodErr := jobs.AuthorizationMethodForClientIdentity(creds, extra)
	if !emailOK || !workspaceOK || !userOK || !strings.EqualFold(email, item.Email) || workspace == "" || workspace != item.Workspace || user != item.UserID ||
		item.ClientID != protocol.DefaultCodexClientID || creds["client_id"] != item.ClientID || methodErr != nil || method != jobs.AuthorizationMethodChatGPT {
		return nil, ErrInsightGrantIdentity
	}
	access, _ := creds["access_token"].(string)
	if strings.TrimSpace(access) == "" || strings.ContainsAny(access, "\r\n") {
		return nil, ErrInsightGrantUnavailable
	}
	metadata := evidence.Metadata
	if metadata.ChatGPTAccountID != "" && metadata.ChatGPTAccountID != workspace || metadata.Email != "" && !strings.EqualFold(metadata.Email, email) {
		return nil, ErrInsightGrantIdentity
	}
	if tokenMethod, e := jobs.AuthorizationMethodForClientIdentity(evidence.Access, nil); e != nil || tokenMethod != "" && tokenMethod != method {
		return nil, ErrInsightGrantIdentity
	}
	plan := accountplan.Normalize(item.Plan)
	if plan == "unknown" {
		plan = accountplan.FromExplicitAccount(account)
	}
	if plan == "unknown" {
		plan = accountplan.Normalize(metadata.PlanType)
	}
	expiry := insightGrantExpiry(creds["expires_at"], metadata.ExpiresAt)
	if !item.ExpiresAt.IsZero() && (expiry == nil || item.ExpiresAt.Before(*expiry)) {
		value := item.ExpiresAt
		expiry = &value
	}
	identity, _ := json.Marshal([]any{"credential", id, item.Generation, method, workspace, email, string(material.Current)})
	digest := sha256.Sum256(identity)
	g := &AccountInsightGrant{InventoryLease: lease, AuthorizationRevision: lease.AuthorizationRevision(),
		IdentityKey: hex.EncodeToString(digest[:]), TokenExpiresAt: metadata.ExpiresAt, ExpiresAt: expiry,
		Credentials:  protocol.InsightCredentials{AccessToken: access, AccountID: workspace, Email: email, AuthorizationMethod: method, PlanType: plan},
		queryContext: lease.Context(), queryRelease: release}
	g.queryValidate = func() error {
		if !emailLease.Valid() {
			return jobs.ErrAccountQuerySuperseded
		}
		if e := lease.Validate(); e != nil {
			return jobs.ErrAccountQuerySuperseded
		}
		if e := checkAccount(); e != nil {
			return jobs.ErrAccountQuerySuperseded
		}
		return nil
	}
	if err := g.Validate(); err != nil {
		return nil, err
	}
	return g, nil
}
