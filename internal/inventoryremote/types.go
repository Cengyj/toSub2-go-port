// Package inventoryremote talks only to the administrator's configured target.
// Its public observations contain no credential material or remote messages.
package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const (
	Normal   = "normal"
	Rejected = "authorization_rejected"
	Invalid  = "irrecoverable"
	Disabled = "disabled"
	Limited  = "quota_or_rate_limited"
	Failed   = "query_failed"
	Stale    = "stale"
	Conflict = "identity_conflict"
	Unknown  = "unknown"
)

var (
	ErrScopedIdentity   = errors.New("受限接口隐藏现有 OAuth 身份，无法核实重复授权")
	ErrManagementLocked = errors.New("目标管理端已锁定，请在目标控制台核实管理准入")
	ErrManagementDenied = errors.New("目标管理密钥被拒绝，自动操作已暂停")
	ErrIncomplete       = errors.New("目标列表、分页或范围无法完整核实")
	ErrConflict         = errors.New("远端已有相同或无法区分的身份，请核对绑定")
	ErrIncompatible     = errors.New("派发材料或目标映射不兼容")
	ErrNotOwned         = errors.New("当前身份、清理范围或失效证据不符合删除条件")
	ErrUnsent           = errors.New("远端修改尚未发送")
	ErrRejected         = errors.New("目标拒绝修改")
	ErrOutcomeUnknown   = errors.New("远端修改结果待核实")
)

// RemainingBP is meaningful only when Status is known. A zero is a measured
// empty window. Missing, failed, stale and unsupported remain distinct.
type Window struct {
	Status      string    `json:"status"`
	RemainingBP int       `json:"remainingBP,omitempty"`
	Source      string    `json:"source,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt,omitzero"`
	ValidUntil  time.Time `json:"validUntil,omitzero"`
}

// Preserve a measured zero on the wire without supplying a percentage for a
// failed or missing observation.
func (w Window) MarshalJSON() ([]byte, error) {
	type metadata Window
	var bp *int
	if w.Status == "known" || (w.Status == "stale" && !w.ValidUntil.IsZero()) {
		bp = &w.RemainingBP
	}
	return json.Marshal(struct {
		metadata
		RemainingBP *int `json:"remainingBP,omitempty"`
	}{metadata(w), bp})
}

type Record struct {
	RemoteID       string           `json:"remoteId"`
	InScope        bool             `json:"inScope"`
	Account        *AccountSettings `json:"account,omitempty"`
	Email          string           `json:"email,omitempty"`
	UserID         string           `json:"userId,omitempty"`
	AccountID      string           `json:"accountId,omitempty"`
	QuotaID        string           `json:"quotaId,omitempty"`
	Generation     string           `json:"generation,omitempty"`
	Plan           string           `json:"plan,omitempty"`
	State          string           `json:"state"`
	Reason         string           `json:"reason"`
	UpstreamStatus int              `json:"upstreamStatus,omitempty"`
	Short          Window           `json:"short"`
	Week           Window           `json:"week"`
	Source         string           `json:"source"`
	ObservedAt     time.Time        `json:"observedAt"`
	// Binding is the inventory upload's unguessable operation marker.
	Binding       string    `json:"binding,omitempty"`
	ProjectMarker string    `json:"-"`
	CleanupProof  string    `json:"cleanupProof,omitempty"`
	ProofAt       time.Time `json:"proofAt,omitzero"`
}

// AccountSettings describes the account row provided by the target manager.
// Operators can edit the name and scheduling settings independently of the grant.
type AccountSettings struct {
	Name        string  `json:"name,omitempty"`
	GroupIDs    []int64 `json:"groupIds"`
	Status      string  `json:"status,omitempty"`
	Schedulable *bool   `json:"schedulable,omitempty"`
	Concurrency *int64  `json:"concurrency,omitempty"`
	Priority    *int64  `json:"priority,omitempty"`
	LoadFactor  *int64  `json:"loadFactor,omitempty"`
}

type Observation struct {
	ObservedAt time.Time `json:"observedAt"`
	Complete   bool      `json:"complete"`
	// Scoped Sub2API responses cannot distinguish an existing OAuth grant
	// from a new candidate when any OAuth resource is already present.
	IdentitiesRedacted bool `json:"identitiesRedacted,omitempty"`
	// Include all eligible visible records in duplicate checks, even outside
	// the selected group. Only InScope records enter the policy totals.
	Records []Record `json:"records"`
}

type projectSourcesKey struct{}

// WithProjectSources requests additional identity evidence for account-management uploads.
func WithProjectSources(ctx context.Context) context.Context {
	return context.WithValue(ctx, projectSourcesKey{}, true)
}

type Dispatch struct {
	Digest    string `json:"digest"`
	Binding   string `json:"binding"`
	RemoteID  string `json:"remoteId,omitempty"` // known in advance for CPA
	Email     string `json:"email"`
	UserID    string `json:"userId"`
	AccountID string `json:"accountId"`
	body      []byte
}

type Adapter interface {
	Observe(ctx context.Context) (Observation, error)
	Prepare(account map[string]any, operationID string) (Dispatch, error)
	Create(ctx context.Context, dispatch Dispatch) (string, error)
	Delete(ctx context.Context, record Record) error
}
