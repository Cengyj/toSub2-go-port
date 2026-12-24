// Package inventory owns imported OAuth grants, their automatic-queue selection and
// local operation journal. It has no login, refresh or management HTTP client.
package inventory

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	MaxFileBytes  = 8 << 20
	MaxBatchBytes = 24 << 20
	MaxItemBytes  = 128 << 10
	MaxItems      = 2000
	MaxFiles      = 64
)

var (
	ErrInvalid         = errors.New("INVENTORY_INVALID")
	ErrNotFound        = errors.New("INVENTORY_NOT_FOUND")
	ErrEmpty           = errors.New("INVENTORY_EMPTY")
	ErrConflict        = errors.New("INVENTORY_CONFLICT")
	ErrUnavailable     = errors.New("INVENTORY_STORAGE_UNAVAILABLE")
	ErrDecrypt         = errors.New("INVENTORY_MATERIAL_UNREADABLE")
	ErrMaterialMissing = errors.New("INVENTORY_MATERIAL_MISSING")
	ErrUncertain       = errors.New("INVENTORY_COMMIT_UNCERTAIN")
	ErrRefreshUnsent   = errors.New("INVENTORY_REFRESH_UNSENT")
)

type File struct {
	Name string          `json:"name"`
	Data json.RawMessage `json:"data"`
}

type ImportResult struct {
	FileIndex int    `json:"fileIndex"`
	ItemIndex int    `json:"itemIndex"`
	ID        string `json:"id,omitempty"`
	Status    string `json:"status"`
	Code      string `json:"code"`
}

type Batch struct {
	ID        string         `json:"id"`
	Status    string         `json:"status"`
	CreatedAt time.Time      `json:"createdAt"`
	Results   []ImportResult `json:"results"`
}

type LocalActions struct {
	Upload             bool   `json:"upload"`
	RepeatUpload       bool   `json:"repeatUpload"`
	CurrentUnconfirmed bool   `json:"currentUnconfirmed,omitempty"`
	Download           bool   `json:"download"`
	Remove             bool   `json:"remove"`
	Activate           bool   `json:"activate"`
	Recover            bool   `json:"recover,omitempty"`
	RemoveReason       string `json:"removeReason,omitempty"`
}

type Item struct {
	Actions                   LocalActions    `json:"actions,omitzero"`
	ID                        string          `json:"id"`
	Email                     string          `json:"email"`
	UserID                    string          `json:"userId,omitempty"`
	Workspace                 string          `json:"workspace"`
	ClientID                  string          `json:"clientId"`
	Plan                      string          `json:"plan"`
	ManualExpiresAt           string          `json:"manualExpiresAt"`
	SubscriptionExpiresAt     string          `json:"subscriptionExpiresAt"`
	SubscriptionPlanCheckedAt time.Time       `json:"subscriptionPlanCheckedAt,omitzero"`
	SubscriptionPlanSource    string          `json:"subscriptionPlanSource"`
	SubscriptionPlanStale     bool            `json:"subscriptionPlanStale"`
	Source                    string          `json:"source"`
	BatchID                   string          `json:"batchId"`
	FileIndex                 int             `json:"fileIndex"`
	ItemIndex                 int             `json:"itemIndex"`
	State                     string          `json:"state"`
	Code                      string          `json:"code"`
	Compatible                []string        `json:"compatible"`
	ScopedReferences          bool            `json:"scopedReferences"`
	UseTargetSettings         bool            `json:"useTargetSettings"`
	OperationEvents           uint32          `json:"-"` // List projection only, never an admission revision.
	OperationID               string          `json:"operationId,omitempty"`
	Target                    string          `json:"target,omitempty"`
	Instance                  string          `json:"instance,omitempty"`
	RemoteID                  string          `json:"remoteId,omitempty"`
	Binding                   string          `json:"binding,omitempty"`
	CleanupOperationID        string          `json:"cleanupOperationId,omitempty"`
	CleanupConfigVersion      int64           `json:"cleanupConfigVersion,omitempty"`
	CleanupPolicyVersion      int64           `json:"cleanupPolicyVersion,omitempty"`
	Digest                    string          `json:"digest,omitempty"`
	Revision                  int64           `json:"revision"`
	Generation                int64           `json:"generation"`
	ConfigVersion             int64           `json:"configVersion,omitempty"`
	PolicyVersion             int64           `json:"policyVersion,omitempty"`
	ExpiresAt                 time.Time       `json:"expiresAt,omitzero"`
	ImportedAt                time.Time       `json:"importedAt"`
	UploadedAt                time.Time       `json:"uploadedAt,omitzero"`
	UploadTimeSource          string          `json:"uploadTimeSource,omitempty"`
	EnabledAt                 time.Time       `json:"enabledAt,omitzero"`
	LastClaimAt               time.Time       `json:"lastClaimAt,omitzero"`
	RemovalRequestedAt        time.Time       `json:"removalRequestedAt,omitzero"`
	RemovedAt                 time.Time       `json:"removedAt,omitzero"`
	History                   []Event         `json:"history,omitempty"`
	AutoInspection            *AutoInspection `json:"autoInspection,omitempty"`
}

// AutoInspection is a read-only projection of a scheduled inventory inspection.
// Its clock tracks discovery by this service, which may follow the source data.
type AutoInspection struct {
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	ObservedAt    time.Time `json:"observedAt,omitzero"`
	LastProblemAt time.Time `json:"lastProblemAt,omitzero"`
}
type Event struct {
	// Import reservations keep their original ordinal after removal and reimport.
	BatchID              string    `json:"batchId,omitempty"`
	FileIndex            int       `json:"fileIndex,omitempty"`
	ItemIndex            int       `json:"itemIndex,omitempty"`
	UploadedAt           time.Time `json:"uploadedAt,omitzero"`
	UploadTimeSource     string    `json:"uploadTimeSource,omitempty"`
	At                   time.Time `json:"at"`
	State                string    `json:"state"`
	Code                 string    `json:"code"`
	OperationID          string    `json:"operationId,omitempty"`
	Target               string    `json:"target,omitempty"`
	Instance             string    `json:"instance,omitempty"`
	RemoteID             string    `json:"remoteId,omitempty"`
	Binding              string    `json:"binding,omitempty"`
	CleanupOperationID   string    `json:"cleanupOperationId,omitempty"`
	CleanupConfigVersion int64     `json:"cleanupConfigVersion,omitempty"`
	CleanupPolicyVersion int64     `json:"cleanupPolicyVersion,omitempty"`
	Digest               string    `json:"digest,omitempty"`
	Generation           int64     `json:"generation"`
	ConfigVersion        int64     `json:"configVersion,omitempty"`
	PolicyVersion        int64     `json:"policyVersion,omitempty"`
}
type Query struct {
	Search, State, Source, BatchID string
	Page, PageSize                 int
}
type Page struct {
	Items    []Item         `json:"items"`
	Total    int            `json:"total"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
	Counts   map[string]int `json:"counts"`
}
type Selection struct {
	ID                string `json:"id"`
	Revision          int64  `json:"revision"`
	UseTargetSettings bool   `json:"useTargetSettings"`
	// A separate legacy receipt can change the displayed state at the
	// same item revision. Older clients only supplied the revision.
	ExpectedState string `json:"expectedState,omitempty"`
}

func (s Selection) valid() bool {
	if !validID(s.ID) || s.Revision < 1 {
		return false
	}
	// Selections become part of the durable manual-upload journal.
	// Never copy arbitrary client text into it.
	switch s.ExpectedState {
	case "", "save_pending", "local_only", "needs_update", "refresh_unknown", "refresh_save_pending",
		"claimed", "refreshing", "dispatching", "deleting":
		return true
	}
	return manualClaimable(s.ExpectedState)
}

func (s Selection) matchesState(state string) bool {
	return s.ExpectedState == "" || s.ExpectedState == state
}

// ValidSelections validates the whole command before reserving any row.
func ValidSelections(selections []Selection) bool {
	if len(selections) == 0 || len(selections) > MaxItems {
		return false
	}
	seen := make(map[string]bool, len(selections))
	for _, s := range selections {
		if !s.valid() || seen[s.ID] {
			return false
		}
		seen[s.ID] = true
	}
	return true
}

type Change struct {
	ID       string `json:"id"`
	State    string `json:"state,omitempty"`
	Revision int64  `json:"revision,omitempty"`
	Code     string `json:"code"`
}
type Update struct {
	State, Code, RemoteID, Digest, Binding, CleanupOperationID string
	CleanupConfigVersion, CleanupPolicyVersion                 int64
}

// Material is private. It must never enter ordinary APIs, errors, or logs.
// Source and Container retain source-only fields. Current holds only the
// dispatch account and changes on a confirmed refresh of this generation.
type Material struct {
	Schema      int             `json:"schema"`
	ID          string          `json:"id"`
	Generation  int64           `json:"generation"`
	OperationID string          `json:"operationId"`
	Format      string          `json:"format"`
	Name        string          `json:"name,omitempty"`
	Source      json.RawMessage `json:"source"`
	Container   json.RawMessage `json:"container,omitempty"`
	Current     json.RawMessage `json:"current"`
}

func (m Material) Account() (map[string]any, error) {
	account, err := object(m.Current)
	if err != nil || m.Format != "sub2api" || len(m.Source) == 0 {
		return account, err
	}
	if _, known := account["load_factor"]; !known {
		// Early inventory versions kept the optional load factor only in the
		// protected original. Read just this option, never an older grant.
		var original struct {
			LoadFactor json.RawMessage `json:"load_factor"`
		}
		if err := json.Unmarshal(m.Source, &original); err != nil {
			return nil, ErrDecrypt
		}
		if number := json.Number(original.LoadFactor); validLoadFactor(number) {
			account["load_factor"] = number
		}
	}
	return account, nil
}

// Export returns a single native source record, including wrapper metadata
// when available. This is the original import, independent of later rotation.
func (m Material) Export() ([]byte, error) {
	if m.Format == "cpa" {
		return append([]byte(nil), m.Source...), nil
	}
	doc := map[string]json.RawMessage{}
	if len(m.Container) > 0 && json.Unmarshal(m.Container, &doc) != nil {
		return nil, ErrDecrypt
	}
	if len(doc) == 0 {
		doc["type"] = json.RawMessage(`"sub2api-data"`)
		doc["version"] = json.RawMessage("1")
	}
	accounts, err := json.Marshal([]json.RawMessage{m.Source})
	if err != nil {
		return nil, ErrDecrypt
	}
	doc["accounts"] = accounts
	return json.Marshal(doc)
}

var operationPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,95}$`)

// ValidItemID checks the canonical lowercase hexadecimal inventory key.
func ValidItemID(s string) bool { return validID(s) }

func validID(s string) bool {
	if len(s) != 64 {
		return false
	}
	// IDs are exactly 32 bytes encoded as lower-case ASCII hex.
	for n := range len(s) {
		c := s[n]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func hashParts(parts ...string) string {
	data, _ := json.Marshal(parts)
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// IdentityID binds a provider/client, person and workspace. An email fallback
// has a separate namespace from a known user. Independent remote evidence is
// required for capacity counting and destructive operations.
func IdentityID(client, user, workspace, email string) string {
	if user != "" {
		return hashParts("identity-v1", "openai", client, "user", user, workspace)
	}
	return hashParts("identity-v1", "openai", client, "email", strings.ToLower(strings.TrimSpace(email)), workspace)
}
