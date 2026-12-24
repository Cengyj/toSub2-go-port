package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/sub2api"
)

func (s *Server) initializeAccountQuality() {
	controller, err := application.NewAccountQualityController(s.cfg, s.jobs, application.NewObservationSubjects(s.cfg, s.jobs, func() *inventory.Repository { return s.inventory }))
	if err != nil {
		s.jobs.SetAuthorizationSyncCheck(func(context.Context, string, map[string]any) error {
			return &sub2api.AuthorizationGateError{Reason: "settings"}
		})
		if s.logger != nil {
			s.logger.Warn("model quality storage unavailable; upload preflight cannot be confirmed")
		}
		return
	}
	s.quality = controller
	s.jobs.SetAuthorizationSyncCheck(controller.WorkflowUploadCheck)
}

func (s *Server) StartAccountQuality(ctx context.Context) {
	if s.quality != nil {
		s.quality.Service.Start(ctx)
		s.quality.StartManualProbes(ctx)
	}
}

// Moving an account and admitting either kind of probe are mutually
// exclusive. A slow HTTP response is not part of admission.
func (s *Server) admitQualityProbe(ctx context.Context, submit func() (any, error)) (any, error) {
	if s.trashActionGate != nil {
		select {
		case s.trashActionGate <- struct{}{}:
			defer func() { <-s.trashActionGate }()
		case <-ctx.Done():
			return nil, fmt.Errorf("等待账号回收操作结束超时，未提交检测: %w", ctx.Err())
		}
	}
	return submit()
}

func qualityAPIStatus(err error) int {
	switch {
	case errors.Is(err, accountquality.ErrConflict), errors.Is(err, accountquality.ErrDisabled), errors.Is(err, accountquality.ErrBusy), errors.Is(err, accountquality.ErrSuperseded):
		return http.StatusConflict
	case errors.Is(err, accountquality.ErrClosed), errors.Is(err, accountquality.ErrAccountsUnavailable), errors.Is(err, accountquality.ErrSettingsUnavailable), errors.Is(err, accountquality.ErrPersistence), errors.Is(err, accountquality.ErrPersistenceUncertain), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadRequest
	}
}

func qualityRequestIDs(raw []string) ([]string, bool) {
	if len(raw) > 1000 {
		return nil, false
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, id := range raw {
		if !application.ValidObservationSubject(id) {
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, true
}

func (s *Server) accountQualityAPI(w http.ResponseWriter, r *http.Request) {
	if s.quality == nil || s.quality.Service == nil {
		writeError(w, http.StatusServiceUnavailable, "模型检测存储不可用，上传前检查已暂停，请核实本地存储")
		return
	}
	service := s.quality.Service
	path := strings.TrimPrefix(r.URL.Path, "/api/account-quality")
	switch {
	case path == "/models":
		s.accountQualityModelsAPI(w, r)
	case path == "/manual" || path == "/manual/cancel":
		s.accountQualityManualAPI(w, r, path)
	case path == "/settings" && r.Method == http.MethodGet:
		settings, err := service.SettingsContext(r.Context())
		if err != nil {
			// A verified policy may still be blocked by the previous write.
			// Only this case supplies a revision for an explicit repair.
			canResave := errors.Is(err, accountquality.ErrPersistence) || errors.Is(err, accountquality.ErrPersistenceUncertain)
			writeJSON(w, qualityAPIStatus(err), map[string]any{"error": err.Error(), "settings": settings, "settingsAvailable": false, "canResave": canResave})
			return
		}
		writeJSON(w, http.StatusOK, settings)
	case path == "/settings" && r.Method == http.MethodPut:
		var raw json.RawMessage
		if !decodeJSON(w, r, &raw) {
			return
		}
		req, err := accountquality.DecodeSettingsJSON(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "检测设置必须完整且各字段只能明确填写一次，请重新读取后保存")
			return
		}
		settings, err := service.Update(r.Context(), req)
		if err != nil {
			out := map[string]any{"error": err.Error(), "settings": settings, "outcome": "failed"}
			if errors.Is(err, accountquality.ErrSettingsUnavailable) || errors.Is(err, accountquality.ErrPersistence) || errors.Is(err, accountquality.ErrPersistenceUncertain) {
				out["settingsAvailable"] = false
			}
			if errors.Is(err, accountquality.ErrPersistenceUncertain) {
				out["uncertain"] = true
				out["outcome"] = "unknown"
			}
			writeJSON(w, qualityAPIStatus(err), out)
			return
		}
		writeJSON(w, http.StatusOK, settings)
	case (path == "" || path == "/status") && r.Method == http.MethodGet:
		var raw []string
		if value := r.URL.Query().Get("ids"); value != "" {
			raw = strings.Split(value, ",")
		}
		ids, ok := qualityRequestIDs(raw)
		if !ok {
			writeError(w, http.StatusBadRequest, "检测账号标识不正确")
			return
		}
		if path == "/status" {
			writeJSON(w, http.StatusOK, s.quality.Status())
			return
		}
		snapshots, revision, err := s.quality.SnapshotsChecked(ids)
		if err != nil {
			writeJSON(w, qualityAPIStatus(err), map[string]any{"error": err.Error(), "snapshots": snapshots, "status": s.quality.Status(), "revision": revision})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"snapshots": snapshots, "status": s.quality.Status(), "revision": revision})
	case (path == "/refresh" || path == "/cancel") && r.Method == http.MethodPost:
		var req struct {
			IDs                    []string          `json:"ids"`
			All                    bool              `json:"all"`
			Options                json.RawMessage   `json:"options"`
			AccountVersions        map[string]string `json:"accountVersions"`
			AuthorizationRevisions json.RawMessage   `json:"authorizationRevisions"`
			CheckIDs               json.RawMessage   `json:"checkIds"`
		}
		if !decodeObservationJSON(w, r, &req, "ids", "all", "options", "authorizationRevisions", "accountVersions", "checkIds") {
			return
		}
		selected, optionsErr := accountquality.DecodeRunOptions(req.Options)
		if optionsErr != nil || path == "/cancel" && len(req.Options) != 0 || path == "/refresh" && len(req.CheckIDs) != 0 {
			writeError(w, 400, "请选择完整有效的单次模型与推理强度")
			return
		}
		ids, ok := qualityRequestIDs(req.IDs)
		if !ok || !validObservationScope(req.All, req.IDs, req.AuthorizationRevisions != nil || req.AccountVersions != nil) ||
			path == "/cancel" && (req.All || req.AccountVersions != nil) {
			writeError(w, http.StatusBadRequest, "请选择检测账号；全部检测不能同时指定账号")
			return
		}
		revisions, ok := qualityAuthorizationRevisions(req.AuthorizationRevisions, ids, req.All)
		if !ok || !validObservationAccounts(ids, req.AccountVersions, revisions) {
			writeError(w, http.StatusBadRequest, "凭证授权版本无效或缺失，请重新读取后操作")
			return
		}
		if path == "/cancel" {
			checkIDs, ok := qualityAuthorizationRevisions(req.CheckIDs, ids, false)
			if !ok {
				writeError(w, http.StatusBadRequest, "检测回执无效或缺失，请重新读取后取消")
				return
			}
			receipt, err := service.CancelWithAuthorizations(r.Context(), ids, revisions, checkIDs)
			if errors.Is(err, accountquality.ErrSuperseded) {
				writeJSON(w, http.StatusConflict, map[string]any{"error": "探针任务或授权已变化，未取消任何检测，请重新读取后核对", "code": "observation_changed", "outcome": "not_accepted"})
				return
			}
			if err != nil {
				writeError(w, qualityAPIStatus(err), err.Error())
				return
			}
			writeJSON(w, http.StatusOK, receipt)
			return
		}
		receipt, err := s.admitQualityProbe(r.Context(), func() (any, error) {
			return service.RefreshSelection(r.Context(), ids, req.All, selected, req.AccountVersions, revisions)
		})
		if err != nil {
			writeError(w, qualityAPIStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusAccepted, receipt)
	default:
		writeError(w, http.StatusNotFound, "unknown model quality route")
	}
}
