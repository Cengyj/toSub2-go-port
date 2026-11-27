package replenish

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
)

var operationName = regexp.MustCompile("^[A-Za-z0-9_-]{8,96}$")

func ValidID(s string) bool     { return operationName.MatchString(s) }
func validTarget(s string) bool { return s == "cpa" || s == "sub2api" }

const maxMetadataSize = 32 << 20

func read(path string, v any) error {
	_, err := readWithInfo(path, v)
	return err
}

func readWithInfo(path string, v any) (os.FileInfo, error) {
	info, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if e != nil || !info.Mode().IsRegular() || info.Size() > maxMetadataSize {
		return nil, ErrStorage
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, ErrStorage
	}
	defer f.Close()
	stat, e := f.Stat()
	if e != nil || !os.SameFile(info, stat) || privatefile.Verify(f) != nil {
		return nil, ErrStorage
	}
	b, e := io.ReadAll(io.LimitReader(f, maxMetadataSize+1))
	if e != nil || len(b) > maxMetadataSize || authmaterial.ValidateUnambiguousJSON(b) != nil || json.Unmarshal(b, v) != nil {
		return nil, ErrStorage
	}
	return stat, nil
}
func commit(ctx context.Context, path string, v any) error {
	b, e := json.Marshal(v)
	if e != nil || len(b) > maxMetadataSize {
		return ErrStorage
	}
	if privatefile.EnsureDir(filepath.Dir(path)) != nil {
		return ErrWrite
	}
	if err := privatefile.Write(ctx, path, b); err != nil {
		if errors.Is(err, privatefile.ErrDurabilityUncertain) {
			return ErrStorage
		}
		return ErrWrite
	}
	return nil
}

// RunPolicy records the thresholds in force when the operation was admitted.
// Old run files omit it. The current policy cannot explain a historical run.
type RunPolicy struct {
	GroupID          *int64 `json:"groupId,omitempty"` // pre-service-group history; zero meant all
	GroupIDs         []int  `json:"groupIds,omitzero"` // saved groups; a non-nil empty list means ungrouped
	SourceScope      string `json:"sourceScope"`
	CountEnabled     bool   `json:"countEnabled"`
	TargetCount      int    `json:"targetCount"`
	QuotaEnabled     bool   `json:"quotaEnabled"`
	ThresholdPercent int    `json:"thresholdPercent"`
	RoundLimit       int    `json:"roundLimit"`
	TotalLimit       int    `json:"totalLimit"`
	CooldownMinutes  int    `json:"cooldownMinutes"`
	CleanupLimit     int    `json:"cleanupLimit"`
}

// StockShortfall records the local inventory at the time this run looked for candidates.
type StockShortfall struct {
	Total   int `json:"total"`
	Pending int `json:"pending"`
	Paused  int `json:"paused"`
}

type Run struct {
	Schema             int                   `json:"schema"`
	OperationID        string                `json:"operationId"`
	Target             string                `json:"target"`
	Action             string                `json:"action"`
	RemoteID           string                `json:"remoteId,omitempty"`
	SelectedAt         time.Time             `json:"selectedAt,omitzero"`
	At                 time.Time             `json:"at"`
	FinishedAt         time.Time             `json:"finishedAt,omitzero"`
	PolicyRevision     int64                 `json:"policyRevision"`
	PolicySnapshot     *RunPolicy            `json:"policySnapshot,omitempty"`
	ConfigRevision     string                `json:"configRevision"`
	Code               string                `json:"code"`
	HTTPStatus         int                   `json:"httpStatus,omitempty"`
	InspectionCode     string                `json:"inspectionCode,omitempty"`
	StockShortfall     *StockShortfall       `json:"stockShortfall,omitempty"`
	Planned            int                   `json:"planned"`
	Dispatched         int                   `json:"dispatched"`
	Accepted           int                   `json:"accepted"`
	Pending            int                   `json:"pending"`
	CleanupDispatched  int                   `json:"cleanupDispatched"`
	Cleaned            int                   `json:"cleaned"`
	Remaining          int                   `json:"remaining"`
	Claims             []ClaimRef            `json:"claims,omitempty"`
	Trigger            string                `json:"trigger,omitempty"`
	InitialObservation *Summary              `json:"initialObservation,omitempty"`
	Observation        *Summary              `json:"observation,omitempty"`
	Selections         []inventory.Selection `json:"selections,omitempty"`
	Results            []UploadResult        `json:"results,omitempty"`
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

func (s *Service) runDir(t string) string      { return filepath.Join(s.root, t, "runs") }
func (s *Service) runPath(t, id string) string { return filepath.Join(s.runDir(t), id+".json") }
func (s *Service) readRun(target, id string) (Run, error) {
	load := func() (Run, error) {
		var r Run
		err := read(s.runPath(target, id), &r)
		if err == nil && (r.Schema != 1 || r.OperationID != id || r.Target != target) {
			err = ErrStorage
		}
		return r, err
	}
	r, err := load()
	if err != nil || r.Code != "started" {
		return r, err
	}
	unlock, err := s.lock(target, "operation/"+id)
	if errors.Is(err, ErrBusy) {
		return r, nil
	}
	if err != nil {
		return Run{}, err
	}
	defer unlock()
	// A writer may have finished between the first read and the lock.
	r, err = load()
	if err == nil && r.Code == "started" {
		r = s.interrupted(r)
	}
	return r, err
}

func (s *Service) Runs(t, id string, page, size int) ([]Run, int, error) {
	rows := []Run{}
	if page < 1 || size < 1 || size > 100 || page > 1000000 || t != "" && !validTarget(t) || id != "" && !ValidID(id) {
		return nil, 0, ErrPolicy
	}
	for _, name := range []string{"cpa", "sub2api"} {
		if t != "" && t != name {
			continue
		}
		if id != "" {
			r, e := s.readRun(name, id)
			if e == nil {
				rows = append(rows, r)
			} else if !errors.Is(e, os.ErrNotExist) {
				return nil, 0, e
			}
			continue
		}
		entries, e := os.ReadDir(s.runDir(name))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, 0, ErrStorage
		}
		for _, entry := range entries {
			base := strings.TrimSuffix(entry.Name(), ".json")
			if base == entry.Name() || !ValidID(base) {
				continue
			}
			r, err := s.readRun(name, base)
			if err != nil {
				return nil, 0, ErrStorage
			}
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].At.After(rows[j].At) })
	start := min((page-1)*size, len(rows))
	return rows[start:min(start+size, len(rows))], len(rows), nil
}

// ClaimRef links each per-item journal to the policy run that admitted it.
type ClaimRef struct {
	ID          string `json:"id"`
	OperationID string `json:"operationId"`
	Generation  int64  `json:"generation"`
}
