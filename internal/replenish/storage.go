package replenish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
)

func ValidID(s string) bool {
	if len(s) < 8 || len(s) > 96 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c != '_' && c != '-' && !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func validTarget(s string) bool { return s == "cpa" || s == "sub2api" }

// Delivery and advance journals historically accepted either hex case.
// Check the fixed length before decoding any untrusted metadata.
func validJournalDigest(value string) bool {
	var digest [sha256.Size]byte
	if len(value) != hex.EncodedLen(len(digest)) {
		return false
	}
	_, err := hex.Decode(digest[:], []byte(value))
	return err == nil
}

const maxMetadataSize = 32 << 20

func read(path string, v any) error {
	_, err := readWithInfo(path, v)
	return err
}

func readWithInfo(path string, v any) (os.FileInfo, error) {
	return readWithInfoOpen(path, v, os.Open)
}

func readWithInfoOpen(path string, v any, open func(string) (*os.File, error)) (os.FileInfo, error) {
	b, info, err := readMetadataFile(path, open)
	if err != nil {
		return nil, err
	}
	switch dst := v.(type) {
	case *storedObservation:
		err = decodeObservation(b, dst)
	case *inspectionIndex:
		err = decodeInspections(b, dst)
	default:
		err = authmaterial.DecodeMetadata(b, v)
	}
	if err != nil {
		return nil, ErrStorage
	}
	return info, nil
}

// Return only bytes read from the same verified private file handle.
func readMetadataFile(path string, open func(string) (*os.File, error)) ([]byte, os.FileInfo, error) {
	for attempt := 0; attempt < 3; attempt++ {
		info, e := os.Lstat(path)
		if errors.Is(e, os.ErrNotExist) {
			return nil, nil, os.ErrNotExist
		}
		if e != nil || !info.Mode().IsRegular() || info.Size() > maxMetadataSize {
			return nil, nil, ErrStorage
		}
		f, e := open(path)
		if e != nil {
			return nil, nil, ErrStorage
		}
		stat, e := f.Stat()
		if e != nil || !stat.Mode().IsRegular() || stat.Size() > maxMetadataSize || privatefile.Verify(f) != nil {
			f.Close()
			return nil, nil, ErrStorage
		}
		if !os.SameFile(info, stat) {
			// Atomic publication may replace the journal between Lstat and
			// Open. Recheck the path and its protections before accepting it.
			f.Close()
			continue
		}
		b, e := privatefile.ReadSized(f, stat.Size(), maxMetadataSize, nil)
		f.Close()
		if e != nil {
			return nil, nil, ErrStorage
		}
		return b, stat, nil
	}
	return nil, nil, ErrStorage
}

func commit(ctx context.Context, path string, v any) error {
	_, err := encodeAndCommit(ctx, path, v)
	return err
}

// The returned bytes are available only after this publication succeeds.
// A failed attempt must not keep its buffer alive across a retry.
func encodeAndCommit(ctx context.Context, path string, v any) ([]byte, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ErrWrite
	}
	switch value := v.(type) {
	case *storedObservation:
		if value == nil {
			return nil, ErrWrite
		}
		v = *value
	case *inspectionIndex:
		if value == nil {
			return nil, ErrWrite
		}
		v = *value
	}
	if obs, ok := v.(storedObservation); ok && len(obs.Summary.Records) > maxObservationRecords {
		return nil, ErrWrite
	}
	b, e := json.Marshal(v)
	if e == nil && len(b) > maxMetadataSize {
		switch value := v.(type) {
		case storedObservation:
			b, e = packMetadata(b, packedObservationSchema)
		case inspectionIndex:
			if len(value.Items) > maxPackedInspections {
				return nil, ErrWrite
			}
			b, e = packMetadata(b, packedInspectionSchema)
		}
	}
	if e != nil {
		return nil, ErrWrite
	}
	if err := commitEncoded(ctx, path, b); err != nil {
		return nil, err
	}
	return b, nil
}

func commitEncoded(ctx context.Context, path string, b []byte) error {
	if ctx != nil && ctx.Err() != nil || len(b) == 0 || len(b) > maxMetadataSize {
		return ErrWrite
	}
	if privatefile.EnsureDir(filepath.Dir(path)) != nil {
		return ErrWrite
	}
	return journalWriteError(privatefile.Write(ctx, path, b))
}

// The domain error controls the public receipt. Keep the publication marker
// for errors.Is without exporting file paths or the underlying OS message.
func journalWriteError(err error) error {
	if errors.Is(err, privatefile.ErrDurabilityUncertain) {
		return journalFailure(ErrStorage, err)
	}
	if err != nil {
		return ErrWrite
	}
	return nil
}

// A failure while finishing an accepted operation is never a new rejection.
// Report that stage and preserve any confirmed replacement, without exposing
// the underlying path or misclassifying the failure of a later local retry.
func journalFailure(stage, cause error) error {
	if errors.Is(cause, privatefile.ErrDurabilityUncertain) {
		return errors.Join(stage, privatefile.ErrDurabilityUncertain)
	}
	return stage
}

// RunPolicy records the thresholds in force when the operation was admitted.
// The current policy cannot explain a historical run.
type RunPolicy struct {
	SourcePreference string          `json:"sourcePreference,omitempty"`
	GroupIDs         []int           `json:"groupIds,omitzero"` // saved groups; a non-nil empty list means ungrouped
	SourceScope      string          `json:"sourceScope"`
	CountEnabled     bool            `json:"countEnabled"`
	TargetCount      int             `json:"targetCount"`
	QuotaEnabled     bool            `json:"quotaEnabled"`
	AdvanceEnabled   bool            `json:"advanceEnabled"`
	LifetimeMinutes  int             `json:"lifetimeMinutes"`
	LeadMinutes      int             `json:"leadMinutes"`
	AdvancePercent   int             `json:"advancePercent"`
	ThresholdPercent int             `json:"thresholdPercent"`
	IntervalMinutes  int             `json:"intervalMinutes,omitempty"`
	RoundLimit       int             `json:"roundLimit"`
	TotalLimit       int             `json:"totalLimit"`
	CooldownMinutes  int             `json:"cooldownMinutes"`
	CleanupLimit     int             `json:"cleanupLimit"`
	CleanupEnabled   bool            `json:"cleanupEnabled"`
	CPACleanupMode   string          `json:"cpaCleanupMode,omitempty"`
	PreUploadReview  PreUploadReview `json:"preUploadReview,omitzero"`
}

// StockShortfall records the local inventory at the time this run looked for candidates.
type StockShortfall struct {
	Total   int `json:"total"`
	Pending int `json:"pending"`
	Paused  int `json:"paused"`
}

type Run struct {
	recoveredRotation       *ClaimRef       // read-only evidence, never copied into the original journal
	accountWaitIndexed      bool            // the first attempt may be withdrawn before admission
	accountExclusions       map[string]bool // non-nil once the candidate snapshot is loaded
	accountCandidates       []AccountCandidate
	AccountAttempts         []AccountAttempt      `json:"accountAttempts,omitempty"`
	AccountPlan             []AccountCandidate    `json:"accountPlan,omitempty"`
	RoundSaves              []RoundSave           `json:"roundSaves,omitempty"`
	QuotaCheckpoint         []RoundQuotaReading   `json:"quotaCheckpoint,omitzero"` // nil means no quota decision
	QuotaOmittedThrough     *time.Time            `json:"quotaOmittedThrough,omitempty"`
	CredentialAttempts      []string              `json:"credentialAttempts,omitempty"`
	savedThisRound          []inventory.Item      // confirmed creations to account for until they appear in a listing
	quotaBeforeSend         quotaBaseline         // latest readings used by consecutive confirmed quota saves
	pendingUploadHealth     map[string]string     // inventory ID to upload operation awaiting health in this observation
	Schema                  int                   `json:"schema"`
	OperationID             string                `json:"operationId"`
	Target                  string                `json:"target"`
	Action                  string                `json:"action"`
	RemoteID                string                `json:"remoteId,omitempty"`
	SelectedAt              time.Time             `json:"selectedAt,omitzero"`
	At                      time.Time             `json:"at"`
	FinishedAt              time.Time             `json:"finishedAt,omitzero"`
	Scheduled               bool                  `json:"scheduled,omitempty"`
	NextInspectionAt        time.Time             `json:"nextInspectionAt,omitzero"`
	PolicyRevision          int64                 `json:"policyRevision"`
	AutomaticTargetRevision int64                 `json:"automaticTargetRevision,omitempty"`
	PolicySnapshot          *RunPolicy            `json:"policySnapshot,omitempty"`
	ReviewProgress          *ReviewProgress       `json:"reviewProgress,omitempty"`
	ConfigRevision          string                `json:"configRevision"`
	Code                    string                `json:"code"`
	HTTPStatus              int                   `json:"httpStatus,omitempty"`
	InspectionCode          string                `json:"inspectionCode,omitempty"`
	StockShortfall          *StockShortfall       `json:"stockShortfall,omitempty"`
	LocalCandidates         *int                  `json:"localCandidates,omitempty"`
	CandidatePlan           []inventory.Selection `json:"candidatePlan,omitempty"`
	CandidateSkips          []UploadResult        `json:"candidateSkips,omitempty"`
	Planned                 int                   `json:"planned"`
	Dispatched              int                   `json:"dispatched"`
	Accepted                int                   `json:"accepted"`
	Pending                 int                   `json:"pending"`
	CleanupDispatched       int                   `json:"cleanupDispatched"`
	Cleaned                 int                   `json:"cleaned"`
	Remaining               int                   `json:"remaining"`
	Claims                  []ClaimRef            `json:"claims,omitempty"`
	Trigger                 string                `json:"trigger,omitempty"`
	InitialObservation      *Summary              `json:"initialObservation,omitempty"`
	Observation             *Summary              `json:"observation,omitempty"`
	Selections              []inventory.Selection `json:"selections,omitempty"`
	Results                 []UploadResult        `json:"results,omitempty"`
	UploadReadback          *UploadReadback       `json:"uploadReadback,omitempty"`
	CleanupResults          []CleanupResult       `json:"cleanupResults,omitempty"`
	CleanupStage            *RunStage             `json:"cleanupStage,omitempty"`
	ReplenishStage          *RunStage             `json:"replenishStage,omitempty"`
	ReceiptChecks           []ReceiptCheck        `json:"receiptChecks,omitempty"`
	AdvanceBatch            *AdvanceBatch         `json:"advanceBatch,omitempty"`
	AdvanceUploads          []AdvanceUpload       `json:"advanceUploads,omitempty"`
}

type ReceiptCheck struct {
	ID                string    `json:"id"`
	OperationID       string    `json:"operationId"`
	RemoteID          string    `json:"remoteId,omitempty"`
	Email             string    `json:"email,omitempty"`
	State             string    `json:"state"`
	Code              string    `json:"code"`
	DeliveryOutcome   string    `json:"deliveryOutcome,omitempty"`
	ObservationState  string    `json:"observationState,omitempty"`
	ObservationReason string    `json:"observationReason,omitempty"`
	UpstreamStatus    int       `json:"upstreamStatus,omitempty"`
	HTTPStatus        int       `json:"httpStatus,omitempty"`
	ObservedAt        time.Time `json:"observedAt"`
}

// RunStage preserves a phase's result before the same automatic operation
// proceeds to the next phase. Stage results never borrow a later phase's HTTP
// status, delivery counters or inspection failure.
type RunStage struct {
	Code           string `json:"code"`
	Planned        int    `json:"planned"`
	Dispatched     int    `json:"dispatched"`
	Accepted       int    `json:"accepted"`
	Cleaned        int    `json:"cleaned"`
	Pending        int    `json:"pending"`
	Remaining      int    `json:"remaining"`
	HTTPStatus     int    `json:"httpStatus,omitempty"`
	InspectionCode string `json:"inspectionCode,omitempty"`
}

// Stage counters are always written, including for a disabled stage.
// Encoding/json leaves integers unchanged for absent and null fields.
func (s *RunStage) UnmarshalJSON(data []byte) error {
	type stage RunStage
	v := stage{Planned: -1, Dispatched: -1, Accepted: -1, Cleaned: -1, Pending: -1, Remaining: -1}
	if authmaterial.DecodeMetadata(data, &v) != nil || min(v.Planned, v.Dispatched, v.Accepted, v.Cleaned, v.Pending, v.Remaining) < 0 {
		return ErrStorage
	}
	*s = RunStage(v)
	return nil
}

// CleanupResult preserves each account's trigger and delivery outcome. It is
// independent of local material: a scoped remote account need not have been
// uploaded by this inventory. The policy's source filter governs selection.
type CleanupResult struct {
	RepairDecision   string    `json:"repairDecision,omitempty"` // eligibility at selection, never an acknowledgement
	OperationID      string    `json:"operationId,omitempty"`
	InventoryID      string    `json:"inventoryId,omitempty"`
	RemoteID         string    `json:"remoteId"`
	Email            string    `json:"email,omitempty"`
	AccountName      string    `json:"accountName,omitempty"`
	UpstreamStatus   int       `json:"upstreamStatus"`
	ObservedAt       time.Time `json:"observedAt"`
	Outcome          string    `json:"outcome"`
	Code             string    `json:"code"`
	VerificationCode string    `json:"verificationCode,omitempty"` // later local evidence for the original uncertain delivery
	HTTPStatus       int       `json:"httpStatus,omitempty"`
}

// UploadResult reports the last locally confirmed step for one selected item.
// Its operation ID is only set when this run starts processing the selection.
type UploadResult struct {
	Outcome     string `json:"outcome,omitempty"`
	RemoteID    string `json:"remoteId,omitempty"`
	HTTPStatus  int    `json:"httpStatus,omitempty"`
	ID          string `json:"id"`
	OperationID string `json:"operationId,omitempty"`
	State       string `json:"state"`
	Code        string `json:"code"`
}

// UploadReadback records the independent check after a lost create response.
// Results retains the original transport outcome for the same claim.
type UploadReadback struct {
	ClaimRef
	CheckedAt  time.Time `json:"checkedAt,omitzero"`
	Code       string    `json:"code"`
	RemoteID   string    `json:"remoteId,omitempty"`
	HTTPStatus int       `json:"httpStatus,omitempty"`
}

func (s *Service) runDir(t string) string      { return filepath.Join(s.root, t, "runs") }
func (s *Service) runPath(t, id string) string { return filepath.Join(s.runDir(t), id+".json") }
func (s *Service) loadRun(target, id string) (Run, error) {
	var r Run
	_, _, err := s.readJournal(target, id, &r)
	return r, err
}

// Keep the verified journal bytes only when the caller needs to compare
// them with the separately published last.json.
func (s *Service) readJournal(target, id string, r *Run) ([]byte, os.FileInfo, error) {
	data, info, err := readMetadataFile(s.runPath(target, id), os.Open)
	if err != nil {
		return nil, nil, err
	}
	if err := decodeJournal(data, target, id, r); err != nil {
		return nil, nil, err
	}
	return data, info, nil
}

func decodeJournal(data []byte, target, id string, r *Run) error {
	// Require explicit counters even when the operation selected no work.
	// Check totals against individual evidence only after final publication.
	*r = Run{Planned: -1, Dispatched: -1, Accepted: -1, Pending: -1, CleanupDispatched: -1, Cleaned: -1, Remaining: -1}
	if authmaterial.DecodeMetadata(data, r) != nil || r.Schema != 1 || r.OperationID != id || r.Target != target ||
		min(r.Planned, r.Dispatched, r.Accepted, r.Pending, r.CleanupDispatched, r.Cleaned, r.Remaining) < 0 {
		return ErrStorage
	}
	return nil
}

func (s *Service) readRun(target, id string) (Run, error) {
	return s.readRunContext(context.Background(), target, id)
}

func (s *Service) readRunContext(ctx context.Context, target, id string) (Run, error) {
	r, err := s.loadRun(target, id)
	if err != nil || r.Code != "started" {
		return r, err
	}
	return s.resolveStarted(ctx, r)
}

func (s *Service) resolveStarted(ctx context.Context, r Run) (Run, error) {
	return s.resolveStartedChecked(ctx, r, nil)
}

// A history page may depend on fields of the original journal that the
// interruption projection replaces. Check a fresh raw record under the lease.
func (s *Service) resolveStartedChecked(ctx context.Context, r Run, accept func(*Run) bool) (Run, error) {
	r, release, err := s.rereadUnfinished(ctx, r)
	if err != nil {
		return Run{}, err
	}
	if release == nil {
		if r.Action == "manual-upload" {
			return s.runningManualUpload(ctx, r), nil
		}
		return runningMaintenance(r), nil
	}
	defer release()
	if accept != nil && !accept(&r) {
		return Run{}, errRunRetry
	}
	if r.Code == "started" {
		if err := s.projectInterruptedPreparations(ctx, &r); err != nil {
			return Run{}, err
		}
		r = s.interruptedContext(ctx, r)
	}
	return r, nil
}

// A nil release on success means a writer is active. Otherwise the caller
// holds a shared lease on a freshly checked journal until projection ends.
func (s *Service) rereadUnfinished(ctx context.Context, r Run) (Run, func() error, error) {
	if err := ctx.Err(); err != nil {
		return Run{}, nil, err
	}
	release, err := s.readOperationLease(r.Target, r.OperationID)
	if errors.Is(err, ErrBusy) {
		return r, nil, nil
	}
	if err != nil {
		return Run{}, nil, ErrStorage
	}
	current, err := s.loadRun(r.Target, r.OperationID)
	if err != nil {
		_ = release()
		return Run{}, nil, err
	}
	return current, release, nil
}

// ReceiptChecks mention another operation but never own its ID. Lookup
// and the optional candidate filter must use the same source fields.
func (r *Run) uploadOperationIDs(yield func(string) bool) {
	for _, attempt := range r.AccountAttempts {
		if !yield(attempt.ChildID) {
			return
		}
	}
	for _, claim := range r.Claims {
		if !yield(claim.OperationID) {
			return
		}
	}
	for _, row := range r.Results {
		if !yield(row.OperationID) {
			return
		}
	}
}

func (r *Run) ownsUploadOperation(id string) bool {
	for candidate := range r.uploadOperationIDs {
		if candidate == id {
			return true
		}
	}
	return false
}

// ClaimRef links each per-item journal to the policy run that admitted it.
type ClaimRef struct {
	ID          string `json:"id"`
	OperationID string `json:"operationId"`
	Generation  int64  `json:"generation"`
}

func (c ClaimRef) valid() bool {
	return c.Generation >= 1 && inventory.ValidItemID(c.ID) && ValidID(c.OperationID)
}
