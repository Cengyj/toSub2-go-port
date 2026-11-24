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
	ErrScopeUnconfirmed    = errors.New("目标密钥的可见范围无法覆盖全实例，请核对管理权限")
	ErrScopedDispatchScope = errors.New("已核实所选号池，派发前仍需核实 Sub2API 实例的账号范围")
	ErrScopedOpsRequired   = errors.New("核实 Sub2API 账号范围需要 ops.read 权限和已启用的实时监控")
	ErrScopedIdentity      = errors.New("受限接口隐藏现有 OAuth 身份，无法核实重复授权")
	ErrManagementLocked    = errors.New("目标管理端已锁定，请在目标控制台核实管理准入")
	ErrManagementDenied    = errors.New("目标管理密钥被拒绝，自动操作已暂停")
	ErrIncomplete          = errors.New("目标列表、分页或范围无法完整核实")
	ErrGroupUnsupported    = errors.New("此目标不支持分组范围")
	ErrConflict            = errors.New("远端已有相同或无法区分的身份，请核对绑定")
	ErrIncompatible        = errors.New("派发材料或目标映射不兼容")
	ErrNotOwned            = errors.New("当前身份、清理范围或失效证据不符合删除条件")
	ErrUnsent              = errors.New("远端修改尚未发送")
	ErrRejected            = errors.New("目标拒绝修改")
	ErrOutcomeUnknown      = errors.New("远端修改结果待核实")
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
	RemoteID       string    `json:"remoteId"`
	InScope        bool      `json:"inScope"`
	Email          string    `json:"email,omitempty"`
	UserID         string    `json:"userId,omitempty"`
	AccountID      string    `json:"accountId,omitempty"`
	QuotaID        string    `json:"quotaId,omitempty"`
	Generation     string    `json:"generation,omitempty"`
	Plan           string    `json:"plan,omitempty"`
	State          string    `json:"state"`
	Reason         string    `json:"reason"`
	UpstreamStatus int       `json:"upstreamStatus,omitempty"`
	Short          Window    `json:"short"`
	Week           Window    `json:"week"`
	Source         string    `json:"source"`
	ObservedAt     time.Time `json:"observedAt"`
	// Binding is the inventory upload's unguessable operation marker.
	Binding       string    `json:"binding,omitempty"`
	ProjectMarker string    `json:"-"`
	CleanupProof  string    `json:"cleanupProof,omitempty"`
	ProofAt       time.Time `json:"proofAt,omitzero"`
}

type Observation struct {
	ObservedAt    time.Time      `json:"observedAt"`
	Complete      bool           `json:"complete"`
	ScopeMismatch *ScopeMismatch `json:"scopeMismatch,omitempty"`
	// Scoped Sub2API responses cannot distinguish an existing OAuth grant
	// from a new candidate when any OAuth resource is already present.
	IdentitiesRedacted bool `json:"identitiesRedacted,omitempty"`
	// All eligible remote records, including outside the selected group, so
	// duplicate prevention covers the whole instance. Only InScope enters totals.
	Records []Record `json:"records"`
}

// ScopeMismatch contains only counts from validated lists. A group mismatch
// compares OAuth membership after the OpenAI account IDs have been matched.
type ScopeMismatch struct {
	GroupID      int64 `json:"groupId,omitempty"`
	Visible      int   `json:"visible"`
	Realtime     int   `json:"realtime"`
	RealtimeOnly int   `json:"realtimeOnly"`
	VisibleOnly  int   `json:"visibleOnly"`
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
	groupID   int64
}

type Adapter interface {
	Observe(ctx context.Context, groupID int64) (Observation, error)
	Prepare(account map[string]any, operationID string, groupID int64) (Dispatch, error)
	Create(ctx context.Context, dispatch Dispatch) (string, error)
	Delete(ctx context.Context, record Record) error
}
