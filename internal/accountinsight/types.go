// Package accountinsight collects read-only observations independently of login jobs.
package accountinsight

import (
	"context"
	"errors"
	"time"
	"tosub2-go-port/internal/protocol"
)

var ErrDisabled = errors.New("账号查询设置尚未确认，请核对后重新保存")
var ErrConflict = errors.New("查询设置已被其他页面修改，请重新读取")
var ErrClosed = errors.New("账号查询服务尚未启动或已关闭")
var ErrPersistence = errors.New("查询设置未保存，请检查存储后重试")
var ErrPersistenceUncertain = errors.New("查询设置持久性未确认，本次已停止；请重新读取并明确保存")
var ErrAccountsUnavailable = errors.New("账号或凭证清单暂不可读取，历史查询结果已保留")
var ErrAuthorizationChanged = errors.New("账号或凭证授权已变化，请刷新并重新选择")
var ErrAutomaticAdmissionBusy = errors.New("自动查询正在等待其他自动任务结束")
var ErrAutomaticAdmissionDenied = errors.New("当前监控模式已暂停此自动查询")

type Settings struct {
	SchemaVersion       int      `json:"schemaVersion"`
	Revision            uint64   `json:"revision"`
	Enabled             bool     `json:"enabled"`
	Automatic           bool     `json:"automatic"`
	IntervalMinutes     int      `json:"intervalMinutes"`
	IncludeResetCredits bool     `json:"includeResetCredits"`
	ExcludedAccountIDs  []string `json:"excludedAccountIds"`
	PersistenceWarning  string   `json:"persistenceWarning,omitempty"`
}

func DefaultSettings() Settings {
	return Settings{SchemaVersion: 1, Automatic: true, IntervalMinutes: 15, ExcludedAccountIDs: []string{}}
}

type Account struct {
	ID, AuthorizationMethod, Revision string
	AccountVersion                    string
	CanQuery                          bool
	Reason                            string
}

// Lease retains the manager-owned reservation until the safe result commit.
// Identity is private and never included in public JSON or logs.
type Lease struct {
	Context               context.Context
	Identity              string
	AccountVersion        string
	AuthorizationRevision string
	Validate              func() error
	Release               func()
	Query                 func(context.Context, protocol.InsightsOptions) protocol.InsightResult
}
type Provider struct {
	// Accounts contains active accounts only. RetainedIDs additionally protects
	// recoverable accounts from orphan-cache cleanup; it never grants admission.
	Accounts func() []Account
	// ListAccounts takes precedence over Accounts. A failed inventory is not
	// an empty one and must never authorize orphan cleanup or query admission.
	ListAccounts    func() ([]Account, error)
	LookupAccount   func(string) (Account, bool, error)
	RetainedIDs     func() []string
	ListRetainedIDs func() ([]string, error)
	Acquire         func(context.Context, string) (*Lease, error)
	// AutomaticAllowed is a cheap, subject-specific veto. AcquireAutomatic
	// repeats durable admission and retains its lease through the result commit.
	// Explicit manual queries use neither hook.
	AutomaticAllowed func(string) bool
	AcquireAutomatic func(context.Context, string) (func(), error)
	Timezone         func() string
}
type Attempt struct {
	QueryID    string     `json:"queryId"`
	Status     string     `json:"status"`
	StartedAt  *time.Time `json:"startedAt,omitempty"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	ErrorCode  string     `json:"errorCode,omitempty"`
	Message    string     `json:"message,omitempty"`
}
type Snapshot struct {
	protocol.InsightResult
	ID                    string `json:"id"`
	AccountVersion        string `json:"accountVersion,omitempty"`
	AuthorizationMethod   string `json:"authorizationMethod"`
	AuthorizationRevision string `json:"authorizationRevision"`
	// FlightAuthorizationRevision identifies reserved work, which can belong to
	// an older grant than the current account projection.
	FlightAuthorizationRevision string     `json:"flightAuthorizationRevision,omitempty"`
	LastAttempt                 Attempt    `json:"lastAttempt"`
	LastSuccessAt               *time.Time `json:"lastSuccessAt,omitempty"`
	NextCheckAt                 *time.Time `json:"nextCheckAt,omitempty"`
	NextAllowedAt               *time.Time `json:"nextAllowedAt,omitempty"`
	// RefreshState is derived on read from live flights and current eligibility.
	// It is distinct from LastAttempt, which records an observation's outcome.
	RefreshState      string                    `json:"refreshState,omitempty"`
	CanQuery          bool                      `json:"canQuery"`
	UnavailableReason string                    `json:"unavailableReason,omitempty"`
	Automatic         bool                      `json:"automatic"`
	Persisted         bool                      `json:"persisted"`
	Stale             bool                      `json:"stale"`
	Revision          uint64                    `json:"revision"`
	Components        map[string]ComponentState `json:"components,omitempty"`
}
type ComponentState struct {
	NextAllowedAt       *time.Time             `json:"nextAllowedAt,omitempty"`
	ConsecutiveFailures int                    `json:"consecutiveFailures"`
	LastError           *protocol.InsightError `json:"lastError,omitempty"`
}
type storedSnapshot struct {
	SchemaVersion   int      `json:"schemaVersion"`
	AccountRevision string   `json:"accountRevision"`
	Snapshot        Snapshot `json:"snapshot"`
	BlockedCode     string   `json:"blockedCode,omitempty"`
	BlockedReason   string   `json:"blockedReason,omitempty"`
}
type Skip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}
type Receipt struct {
	QueryID  string   `json:"queryId"`
	Accepted []string `json:"accepted"`
	Merged   []string `json:"merged"`
	Skipped  []Skip   `json:"skipped"`
}
type Counts struct {
	Success   int `json:"success"`
	Partial   int `json:"partial"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
	Cancelled int `json:"cancelled"`
}

// RefreshAvailability describes new manual admission for one target scope.
// It does not change admission, automatic exclusions, or query cancellation.
// The five state counts partition Total. NextAllowedAt is the earliest target
// cooldown (not the automatic schedule), even if another target is eligible;
// RetryAfterSeconds rounds its remaining delay up to a whole second.
type RefreshAvailability struct {
	Total             int        `json:"total"`
	Eligible          int        `json:"eligible"`
	Queued            int        `json:"queued"`
	Active            int        `json:"active"`
	CoolingDown       int        `json:"coolingDown"`
	Unavailable       int        `json:"unavailable"`
	NextAllowedAt     *time.Time `json:"nextAllowedAt,omitempty"`
	RetryAfterSeconds int        `json:"retryAfterSeconds"`
}

// SelectionAccount binds a potentially off-page account to both its
// directory row and the grant used to compute selection availability.
type SelectionAccount struct {
	AccountVersion        string `json:"accountVersion"`
	AuthorizationRevision string `json:"authorizationRevision"`
}

type Status struct {
	Enabled           bool                        `json:"enabled"`
	Automatic         bool                        `json:"automatic"`
	Running           bool                        `json:"running"`
	Queued            int                         `json:"queued"`
	Active            int                         `json:"active"`
	NextCheckAt       *time.Time                  `json:"nextCheckAt,omitempty"`
	LastError         string                      `json:"lastError,omitempty"`
	Counts            Counts                      `json:"counts"`
	Revision          uint64                      `json:"revision"`
	Refresh           RefreshAvailability         `json:"refresh"`
	RefreshAvailable  bool                        `json:"refreshAvailable"`
	Selection         *RefreshAvailability        `json:"selection,omitempty"`
	SelectionAccounts map[string]SelectionAccount `json:"selectionAccounts,omitempty"`
}
