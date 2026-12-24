package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/sub2api"
)

func (s *Server) initializeIntegrationSettings() {
	protector, _ := s.monitorVault.(credentials.StateProtector)
	s.integrationSettings = settings.New(s.cfg.OutputRoot, protector)
}

// These are explicit private settings reads/writes. They do not apply monitor
// policy or contact providers. The existing use cases still validate and apply
// the submitted configuration, and report that outcome independently.
func (s *Server) integrationSettingsAPI(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/integration-settings/"), "/")
	if len(parts) > 2 || len(parts) == 2 && parts[1] != "confirm" {
		writeError(w, http.StatusNotFound, "unknown integration settings route")
		return
	}
	scope := settings.Scope(parts[0])
	confirm := len(parts) == 2
	var status int
	var receipt any
	switch {
	case !confirm && r.Method == http.MethodGet:
		snapshot, err := s.integrationSettings.Load(r.Context(), scope)
		status, receipt = s.integrationSettingsReceipt(scope, snapshot, false, err)
	case !confirm && r.Method == http.MethodPut, confirm && r.Method == http.MethodPost:
		var req struct {
			Revision *int64          `json:"revision"`
			Config   json.RawMessage `json:"config"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.Revision == nil {
			writeIntegrationSettingsError(w, settings.ErrInvalid)
			return
		}
		status, receipt = s.updateIntegrationSettings(r.Context(), scope, *req.Revision, req.Config, confirm)
	default:
		w.Header().Set("Allow", "GET, PUT")
		if confirm {
			w.Header().Set("Allow", "POST")
		}
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, status, receipt)
}

func (s *Server) updateIntegrationSettings(ctx context.Context, scope settings.Scope, revision int64, config json.RawMessage, confirm bool) (int, any) {
	if scope == settings.Sub2API && s.poolMonitorGate.Load() != nil {
		release, err := s.holdPoolConnectionUpdate(ctx)
		if err != nil {
			return poolConnectionRefusal(err)
		}
		defer release()
	}
	var snapshot settings.Snapshot
	var err error
	if confirm {
		snapshot, err = s.integrationSettings.Confirm(ctx, scope, revision)
	} else {
		switch scope {
		case settings.Mail:
			_, err = settings.ParseMailRequest(config)
		case settings.Proxy:
			_, err = storedProxyURL(config)
		case settings.Sub2API:
			var cfg struct {
				Key     string          `json:"adminApiKey"`
				BaseURL json.RawMessage `json:"baseUrl"`
			}
			if json.Unmarshal(config, &cfg) != nil || sub2api.ValidateScopedAdminKey(cfg.Key) != nil {
				return http.StatusBadRequest, map[string]any{"code": "SUB2API_SCOPED_KEY_REQUIRED", "error": sub2api.ErrScopedAdminKey.Error(), "uncertain": false}
			}
			// A legacy key-only document is still valid for storage. Once a
			// destination is specified, validate the same complete connection
			// that application and upload would consume, before replacing it.
			if cfg.BaseURL != nil {
				if _, _, parseErr := parseSavedUploadSettings(config); parseErr != nil {
					return integrationSettingsError(settings.ErrInvalid)
				}
			}
		}
		if err != nil {
			return http.StatusBadRequest, map[string]any{"error": err.Error()}
		}
		snapshot, err = s.integrationSettings.Save(ctx, scope, revision, config)
	}
	if scope == settings.Sub2API && s.jobs != nil && (err == nil || errors.Is(err, settings.ErrUncertain)) {
		// Only a new parent dispatch can bind execution to this generation.
		// Do not read the just-saved private settings while its lease is held.
		s.jobs.SetAutoRepairPolicy(jobs.AutoRepairPolicy{})
		s.jobs.InvalidateQueuedAutoRepairs()
	}
	// The receipt's applied flag describes this exact saved generation.
	return s.integrationSettingsReceipt(scope, snapshot, true, err)
}

func (s *Server) integrationSettingsReceipt(scope settings.Scope, snapshot settings.Snapshot, verified bool, err error) (int, any) {
	if err != nil {
		return integrationSettingsError(err)
	}
	// GET normally has verified=false. Publish separate, process-local
	// evidence when the document is readable but not available for use.
	var pending, repair bool
	if scope == settings.Sub2API && !verified {
		pending, repair = s.integrationSettings.Sub2Review(snapshot.Revision)
	}
	return http.StatusOK, struct {
		settings.Snapshot
		Persistence          string `json:"credentialPersistence"`
		Verified             bool   `json:"verified"`
		Applied              bool   `json:"applied"`
		VerificationRequired bool   `json:"verificationRequired,omitempty"`
		RepairRequired       bool   `json:"repairRequired,omitempty"`
	}{
		Snapshot: snapshot, Persistence: "plaintext", Verified: verified,
		Applied:              scope == settings.Mail || scope == settings.Sub2API && !pending && !repair && s.sub2SettingsApplied(snapshot),
		VerificationRequired: pending, RepairRequired: repair,
	}
}

func writeIntegrationSettingsError(w http.ResponseWriter, err error) {
	status, receipt := integrationSettingsError(err)
	writeJSON(w, status, receipt)
}

func integrationSettingsError(err error) (int, map[string]any) {
	status, code, message, outcome := http.StatusServiceUnavailable, "SETTINGS_UNAVAILABLE", settings.ErrUnavailable.Error(), "failed"
	switch {
	case errors.Is(err, settings.ErrInvalid):
		status, code, message = http.StatusBadRequest, "SETTINGS_INVALID", settings.ErrInvalid.Error()
	case errors.Is(err, settings.ErrBusy):
		status, code, message = http.StatusConflict, "SETTINGS_BUSY", settings.ErrBusy.Error()
	case errors.Is(err, settings.ErrConflict):
		status, code, message = http.StatusConflict, "SETTINGS_CONFLICT", settings.ErrConflict.Error()
	case errors.Is(err, settings.ErrUncertain):
		code, message, outcome = "SETTINGS_UNCERTAIN", settings.ErrUncertain.Error(), "unknown"
	}
	return status, map[string]any{"error": message, "code": code, "outcome": outcome, "uncertain": outcome == "unknown", "verified": false, "applied": false}
}
