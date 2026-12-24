package console

import (
	"errors"
	"net/http"
	"strings"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
)

func (s *Server) initializeMaintenance() {
	s.maintenance = maintenance.New(s.cfg.OutputRoot)
	s.applyMaintenance()
}
func (s *Server) applyMaintenance() {
	paused := s.maintenance.Status().Enabled
	s.jobs.SetAdmissionPaused(paused)
	if s.replenish != nil {
		s.replenish.Pause(paused)
	}
	if s.insights != nil {
		s.insights.PauseAutomatic(paused)
	}
	if s.recycleBin != nil {
		s.recycleBin.PauseAutomatic(paused)
	}
}

func admitConsoleRequest(w http.ResponseWriter, enter func() (func(), error)) func() {
	release, err := enter()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "code": "MAINTENANCE_ACTIVE", "outcome": "not_accepted"})
		return nil
	}
	return release
}

// Requests that can admit work are fenced before it starts. Inputs
// and cancellation complete existing operations; they cannot start new ones.
// POST queries/options still take a lease because they may contact providers.
func maintenanceAdmissionRequired(r *http.Request) bool {
	if r.Method == http.MethodOptions {
		return false
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		// The model catalogue is the only GET console endpoint which may
		// contact an upstream. Local status/download reads remain available.
		return r.URL.Path == "/api/account-quality/models"
	}
	if r.Method == http.MethodPost {
		if r.URL.Path == "/api/account-directory/query" {
			return false // local read, including while maintenance keeps admission closed
		}
		if r.URL.Path == "/api/jobs/cancel-all" {
			return false
		}
		if strings.HasPrefix(r.URL.Path, "/api/jobs/") && (strings.HasSuffix(r.URL.Path, "/input") || strings.HasSuffix(r.URL.Path, "/cancel")) {
			return false
		}
		if strings.HasSuffix(r.URL.Path, "/cancel") && (strings.HasPrefix(r.URL.Path, "/api/account-insights/") || strings.HasPrefix(r.URL.Path, "/api/account-quality/")) {
			return false
		}
	}
	return true
}

type maintenanceStatus struct {
	maintenance.Status
	Jobs             jobs.ActivitySnapshot `json:"jobs"`
	Insights         int                   `json:"insights"`
	Probes           int                   `json:"probes"`
	SMS              int                   `json:"sms"`
	RecycleRunning   bool                  `json:"recycleRunning"`
	Inventory        int                   `json:"inventory"`
	Pipeline         int                   `json:"pipeline"`
	Drained          bool                  `json:"drained"`
	DrainUnavailable bool                  `json:"drainUnavailable,omitempty"`
}

func (s *Server) maintenanceStatus() maintenanceStatus {
	state := maintenanceStatus{Status: s.maintenance.Status(), Jobs: s.jobs.ActivitySnapshot()}
	if s.insights != nil {
		q, a := s.insights.Activity()
		state.Insights = q + a
	}
	if s.quality != nil {
		state.Probes = s.quality.Activity()
	}
	if s.recycleBin != nil {
		state.RecycleRunning = s.recycleBin.Status().Running
	}
	s.smsMu.Lock()
	state.SMS = len(s.smsAcquiring) + len(s.smsCompleting)
	for _, lease := range s.smsLeases {
		if lease.cancel != nil {
			state.SMS++
		}
	}
	s.smsMu.Unlock()
	if s.replenish != nil {
		state.Inventory = s.replenish.Activity()
	}
	if s.poolPipeline != nil {
		state.Pipeline = s.poolPipeline.Activity()
	}
	// A busy CLI is normal work in progress. Failure to inspect the lease
	// leaves only the drain unconfirmed, not a previously saved policy.
	drained, err := s.maintenance.HoldDrained(state.locallyIdle())
	state.Drained, state.DrainUnavailable = drained, err != nil
	return state
}

// A request still active at the start of sampling can enqueue work after
// its destination was checked. HoldDrained also checks for late requests.
func (s *maintenanceStatus) locallyIdle() bool {
	return s.ActiveRequests == 0 && s.Inventory == 0 && s.Pipeline == 0 && s.Jobs.AdmissionPaused && s.Jobs.Drained &&
		s.Insights == 0 && s.Probes == 0 && s.SMS == 0 && !s.RecycleRunning
}

func (s *Server) maintenanceAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.maintenanceMu.Lock()
		state := s.maintenanceStatus()
		s.maintenanceMu.Unlock()
		writeJSON(w, http.StatusOK, state)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var req struct {
		Enabled  *bool  `json:"enabled"`
		Revision *int64 `json:"revision"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil || req.Revision == nil {
		writeError(w, http.StatusBadRequest, "维护操作需要启用状态和当前版本")
		return
	}
	s.maintenanceMu.Lock()
	err := s.maintenance.Change(r.Context(), *req.Enabled, *req.Revision)
	s.applyMaintenance()
	state := s.maintenanceStatus()
	s.maintenanceMu.Unlock()
	if err != nil {
		status, code, outcome := http.StatusServiceUnavailable, "MAINTENANCE_UNAVAILABLE", "failed"
		if errors.Is(err, maintenance.ErrConflict) {
			status, code = http.StatusConflict, "MAINTENANCE_CONFLICT"
		}
		if errors.Is(err, maintenance.ErrUncertain) {
			code, outcome = "MAINTENANCE_UNCERTAIN", "unknown"
		}
		writeJSON(w, status, map[string]any{"error": err.Error(), "code": code, "outcome": outcome, "maintenance": state})
		return
	}
	writeJSON(w, http.StatusOK, state)
}
