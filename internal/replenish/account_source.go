package replenish

import (
	"context"
	"errors"
	"time"
)

// ErrAccountNotStarted is reserved for a definitive refusal before the
// first child intent. Prepare must also return an empty preparation.
// Neither a missing receipt on recovery nor an uncertain write qualifies.
var ErrAccountNotStarted = errors.New("账号准备未受理")

// ErrAccountAuthorizationUnconfirmed is a candidate-local refusal. A saved
// login flag alone does not establish that the current export is its result.
var ErrAccountAuthorizationUnconfirmed = errors.New("无法核实本次登录的新授权")

// Only Prepare may admit a login. Once its intent has been checkpointed a
// resumed run may Inspect the exact child or Confirm its local terminal
// receipt, never retry admission. None of these steps may upload.
type AccountSourceHooks struct {
	Available  func() bool
	Candidates func(context.Context, AccountSourceRequest) ([]AccountCandidate, error)
	Prepare    func(context.Context, AccountSourceRequest, AccountCandidate, string) (AccountPreparation, error)
	Inspect    func(context.Context, AccountSourceRequest, AccountPreparation) (AccountPreparation, error)
	Confirm    func(context.Context, AccountSourceRequest, AccountPreparation) (AccountPreparation, error)
	Inactive   func(context.Context, AccountSourceRequest, AccountPreparation) (bool, error)
	Acquire    func(context.Context, AccountSourceRequest, AccountPreparation) (*AccountGrantLease, error)
}

// Older configurations only replenish from inventory. Keep their existing
// receipts available to explicit local resolution even when admission is off.
func (s *Service) activeAccountSource() *AccountSourceHooks {
	hooks := s.deps.AccountSource
	if hooks != nil && hooks.Available != nil && !hooks.Available() {
		return nil
	}
	return hooks
}

type AccountSourceRequest struct {
	owners                  *uploadOwners
	tried                   map[string]bool
	Target                  string
	OperationID             string
	PolicyRevision          int64
	ConfigRevision          string
	AutomaticTargetRevision int64
	BaseURL                 string
	Limit                   int
}

// These are local, stable identifiers, not a remote workspace or a synthetic
// inventory item. Workspace identity is read from the committed grant.
type AccountCandidate struct {
	SourceID        string    `json:"sourceId"`
	AccountID       string    `json:"accountId"`
	JobID           string    `json:"jobId"`
	Email           string    `json:"email"`
	OperationAt     time.Time `json:"operationAt,omitzero"`
	AuthorizationID string    `json:"authorizationId,omitempty"`
}

type AccountPreparation struct {
	Candidate            AccountCandidate `json:"candidate"`
	ChildID              string           `json:"childId"`
	JobID                string           `json:"jobId"`
	OperationAt          time.Time        `json:"operationAt,omitzero"`
	Status               string           `json:"status"`
	Settled              bool             `json:"settled"`
	ExecutionDone        bool             `json:"executionDone,omitempty"`
	PersistenceConfirmed bool             `json:"persistenceConfirmed,omitempty"`
	AuthorizationSaved   bool             `json:"authorizationSaved"`
	AuthorizationID      string           `json:"authorizationId,omitempty"`
	NeedsReview          bool             `json:"needsReview,omitempty"`
	Code                 string           `json:"code,omitempty"`
}

func (p AccountPreparation) sameChild(other AccountPreparation) bool {
	return p.ChildID != "" && p.ChildID == other.ChildID && p.JobID != "" && p.JobID == p.Candidate.JobID &&
		p.JobID == other.JobID && p.Candidate == other.Candidate
}

func (p AccountPreparation) terminalReceipt() bool {
	if !p.Settled || !p.ExecutionDone || !p.PersistenceConfirmed {
		return false
	}
	// Older projections may omit the display status or use "completed".
	// A live or indeterminate status contradicts the terminal flags.
	switch p.Status {
	case "", "completed", "succeeded", "failed", "canceled", "skipped", "interrupted", "superseded", "not_admitted":
		return true
	}
	return false
}

// Acquire must own the real job's operation fence and the OS account lease
// until Release. Quality uses the established account quality service and
// returns its final admission check. BeforeSend starts the legacy transfer
// lease; Complete settles it without changing a confirmed remote outcome.
// Neither method may acquire the target lease, already owned by this run.
type AccountGrantLease struct {
	Account    map[string]any
	ExpiresAt  time.Time
	Validate   func() error
	Quality    func(context.Context, func() error) (func() error, error)
	BeforeSend func(context.Context) error
	Complete   func(context.Context, AccountDelivery) error
	Release    func()
}

// AccountDelivery contains only receipt metadata. It contains no tokens and
// never grants inventory ownership or cleanup authority.
type AccountDelivery struct {
	ParentOperationID string    `json:"parentOperationId"`
	PolicyRevision    int64     `json:"policyRevision"`
	ConfigRevision    string    `json:"configRevision"`
	SourceID          string    `json:"sourceId"`
	AccountID         string    `json:"accountId"`
	JobID             string    `json:"jobId"`
	OperationID       string    `json:"operationId"`
	Target            string    `json:"target"`
	Instance          string    `json:"instance"`
	RemoteID          string    `json:"remoteId,omitempty"`
	Marker            string    `json:"marker,omitempty"`
	Digest            string    `json:"digest,omitempty"`
	Email             string    `json:"email,omitempty"`
	UserID            string    `json:"userId,omitempty"`
	WorkspaceID       string    `json:"workspaceId,omitempty"`
	Outcome           string    `json:"outcome"`
	Code              string    `json:"code"`
	HTTPStatus        int       `json:"httpStatus,omitempty"`
	UploadedAt        time.Time `json:"uploadedAt,omitzero"`
	ConfirmedAt       time.Time `json:"confirmedAt,omitzero"`
	ConfirmedRemoteID string    `json:"confirmedRemoteId,omitempty"`
}

type AccountAttempt struct {
	AccountPreparation
	Delivery         AccountDelivery `json:"delivery"`
	ReadbackAt       time.Time       `json:"readbackAt,omitzero"`
	ReadbackCode     string          `json:"readbackCode,omitempty"`
	ReadbackRemoteID string          `json:"readbackRemoteId,omitempty"`
	TransferPending  bool            `json:"transferPending,omitempty"`
}
