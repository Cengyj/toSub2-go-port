package application

import (
	"context"
	"errors"
	"sync"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

// AccountInsightController owns observation queries against committed grants.
// Service owns scheduling and history; the controller binds account ownership,
// fixed transport identity and diagnostics without authentication or refresh.
type AccountInsightController struct {
	cfg              config.Config
	manager          *jobs.Manager
	transportFactory readOnlyTransportFactory
	subjects         *ObservationSubjects
}

func NewAccountInsightController(cfg config.Config, manager *jobs.Manager) *AccountInsightController {
	return &AccountInsightController{cfg: cfg, manager: manager, subjects: NewObservationSubjects(cfg, manager, nil)}
}

// These dependencies are installed before starting the controller's service.
// A repository provider also keeps isolated vault replacements in the same
// console bound to the current repository, rather than an obsolete pointer.
func (c *AccountInsightController) SetInventoryProvider(repository func() *inventory.Repository) {
	c.subjects = NewObservationSubjects(c.cfg, c.manager, repository)
}

func (c *AccountInsightController) SetReadOnlyTransportFactory(factory ReadOnlyTransportFactory) {
	c.transportFactory = factory
}

func (c *AccountInsightController) Provider(timezone func() string) accountinsight.Provider {
	return accountinsight.Provider{Accounts: c.accounts, ListAccounts: c.listAccounts, LookupAccount: c.lookupAccount,
		RetainedIDs: c.manager.RetainedAccountIDs, ListRetainedIDs: c.subjects.RetainedIDs, Acquire: c.acquire, Timezone: timezone}
}

func (c *AccountInsightController) accounts() []accountinsight.Account {
	list, _ := c.listAccounts()
	return list
}

func insightSubject(subject ObservationSubject) accountinsight.Account {
	return accountinsight.Account{ID: subject.ID, AuthorizationMethod: subject.AuthorizationMethod,
		AccountVersion: subject.AccountVersion, Revision: subject.Revision, CanQuery: subject.CanQuery, Reason: subject.Reason}
}

func (c *AccountInsightController) listAccounts() ([]accountinsight.Account, error) {
	list, err := c.subjects.List()
	if err != nil {
		return nil, err
	}
	out := make([]accountinsight.Account, 0, len(list))
	for _, subject := range list {
		out = append(out, insightSubject(subject))
	}
	return out, nil
}

func (c *AccountInsightController) lookupAccount(id string) (accountinsight.Account, bool, error) {
	subject, ok, err := c.subjects.Lookup(id)
	return insightSubject(subject), ok, err
}
func (c *AccountInsightController) acquire(ctx context.Context, id string) (*accountinsight.Lease, error) {
	g, client, release, err := c.AcquireSavedQuery(ctx, id)
	if err != nil {
		return nil, err
	}
	return &accountinsight.Lease{Context: g.Context(), Identity: g.IdentityKey, AccountVersion: g.AccountVersion, AuthorizationRevision: g.AuthorizationRevision, Validate: g.Validate, Release: release, Query: func(ctx context.Context, opts protocol.InsightsOptions) protocol.InsightResult {
		if ctx.Err() != nil || g.Validate() != nil {
			return protocol.InsightResult{Errors: []protocol.InsightError{{Component: "query", Code: "query_superseded", Message: "账号或授权已改变，本次未发起查询"}}}
		}
		// Pure credentials have their own insight history. Never attach their
		// HTTP diagnostics to a same-email or same-raw-ID login account.
		var recorders map[string]*jobs.AccountRequestRecorder
		if g.InventoryLease == nil {
			recorders = beginInsightRequestObservations(c.manager, id)
		}
		result := client.Query(ctx, g.Credentials, opts)
		completeInsightRequestObservations(ctx, g.Validate, recorders, result)
		return result
	}}, nil
}

func beginInsightRequestObservations(manager *jobs.Manager, id string) map[string]*jobs.AccountRequestRecorder {
	recorders := make(map[string]*jobs.AccountRequestRecorder, 3)
	for _, source := range []string{"usage", "subscription", "resetCredits"} {
		recorders[source] = manager.BeginAccountRequest(id, source)
	}
	return recorders
}

func completeInsightRequestObservations(ctx context.Context, validate func() error, recorders map[string]*jobs.AccountRequestRecorder, result protocol.InsightResult) {
	if ctx.Err() != nil || validate() != nil {
		return
	}
	for _, source := range result.AttemptedComponents {
		recorder := recorders[source]
		if recorder == nil {
			continue
		}
		var observations []jobs.AccountRequestObservation
		canceled := false
		for _, failure := range result.Errors {
			if failure.Component != source {
				continue
			}
			switch failure.Code {
			case "canceled", "cancelled", "superseded", "query_superseded":
				canceled = true
			default:
				observations = append(observations, jobs.AccountRequestObservation{Status: "failed", HTTPStatus: failure.HTTPStatus, ErrorCode: failure.Code})
			}
		}
		if canceled {
			continue
		}
		if len(observations) == 0 {
			confirmed := source == "usage" && result.Usage != nil || source == "subscription" && result.Subscription != nil && result.Subscription.IdentityVerified || source == "resetCredits" && result.Usage != nil && result.Usage.ResetCredits != nil
			if !confirmed {
				continue
			}
			observations = []jobs.AccountRequestObservation{{Status: "success"}}
		}
		// Display persistence never changes the query outcome or starts a retry.
		_ = recorder.Complete(observations...)
	}
}

// A plan refresh does not go through the scheduled query runner. Bind its
// preflight account and grant to the reservation before issuing any request.
func (c *AccountInsightController) AcquireAccountSubscription(ctx context.Context, selected *jobs.Job) (*AccountInsightGrant, *protocol.InsightsClient, func(), error) {
	if selected == nil || !c.manager.MatchesAccountOperation(selected) {
		return nil, nil, nil, jobs.ErrAccountQuerySuperseded
	}
	subject, ok, err := c.subjects.Lookup(selected.ID)
	if err != nil || !ok || subject.AccountVersion != selected.AccountVersion() {
		return nil, nil, nil, jobs.ErrAccountQuerySuperseded
	}
	g, client, release, err := c.AcquireSavedQuery(ctx, selected.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	if g.AccountVersion != subject.AccountVersion || g.AuthorizationRevision != subject.Revision || !c.manager.MatchesAccountOperation(selected) {
		release()
		return nil, nil, nil, jobs.ErrAccountQuerySuperseded
	}
	return g, client, release, nil
}

// Both scheduled observations and an explicit plan refresh use the same
// committed grant, account lease, expiry checks and fixed proxy selection.
func (c *AccountInsightController) AcquireSavedQuery(ctx context.Context, id string) (*AccountInsightGrant, *protocol.InsightsClient, func(), error) {
	g, err := c.subjects.Acquire(ctx, id)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, nil, err
		}
		code, message := "authorization_unavailable", "当前已保存授权暂不可读取，请检查账号或恢复状态"
		switch {
		case errors.Is(err, ErrInsightAuthorizationExpired):
			code, message = "authorization_expired", "当前 access token 已过期，请先更新授权；查询不会自动登录"
		case errors.Is(err, ErrInsightGrantIdentity):
			code, message = "identity_mismatch", "保存的授权身份不一致，未发起查询"
		case errors.Is(err, ErrInsightProxyUnavailable):
			code, message = "proxy_unavailable", "账号代理配置暂不可读取，未改用直连"
		case errors.Is(err, ErrInsightRecoveryPending):
			code, message = "recovery_pending", "已有授权刷新结果待保存，请先完成恢复"
		case errors.Is(err, jobs.ErrTOTPRecoveryPending), errors.Is(err, jobs.ErrTOTPSetupVerificationPending), errors.Is(err, jobs.ErrTOTPRecoveryRequired):
			code, message = "recovery_pending", "账号安全操作尚未完成，未发起查询"
		case errors.Is(err, ErrInsightCredentialsUnavailable):
			code, message = "credentials_unavailable", "安全存储暂不可读取，无法确认账号状态，未发起查询"
		case errors.Is(err, jobs.ErrAccountQueryBusy):
			code, message = "account_busy", "账号操作进行中，查询暂缓"
		case errors.Is(err, jobs.ErrAccountQuerySuperseded):
			code, message = "query_superseded", "账号或授权已改变，本次未发起查询"
		case errors.Is(err, jobs.ErrAccountQueryLockUnavailable):
			code, message = "ownership_unavailable", "本机账号互斥保护不可用，未发起查询"
		}
		return nil, nil, nil, &accountinsight.QueryError{Code: code, Message: message}
	}
	fail := func(code, message string) (*AccountInsightGrant, *protocol.InsightsClient, func(), error) {
		g.Release()
		return nil, nil, nil, &accountinsight.QueryError{Code: code, Message: message}
	}
	doer, closeTransport, transportErr := openReadOnlyTransport(c.cfg, g, c.transportFactory)
	if transportErr != nil {
		message := "查询传输配置不可用"
		switch transportErr.Code {
		case readOnlyAuthorizationExpired:
			message = "当前 access token 已过期，请先刷新授权；查询不会自动登录"
		case readOnlyProxySelectionRequired:
			message = "请保存明确的账号代理后查询"
			if !g.ProxyOverride && c.cfg.ProxyURL == "" && len(c.cfg.ProxyURLs) > 0 {
				message = "原授权未保存明确代理，无法安全选择代理池中的出口"
			}
		case readOnlyTransportUnavailable:
			if !readOnlyUsesNative(c.cfg) {
				message = "所选 TLS 身份不可用，未替换配置"
			}
		}
		return fail(string(transportErr.Code), message)
	}
	client := &protocol.InsightsClient{Transport: doer}
	var once sync.Once
	return g, client, func() { once.Do(func() { closeTransport(); g.Release() }) }, nil
}
