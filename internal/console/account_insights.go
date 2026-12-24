package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
)

func (s *Server) initializeAccountInsights() {
	s.insightController = application.NewAccountInsightController(s.cfg, s.jobs)
	s.insightController.SetInventoryProvider(func() *inventory.Repository { return s.inventory })
	provider := s.insightController.Provider(func() string {
		s.monitorMu.Lock()
		defer s.monitorMu.Unlock()
		return s.monitorConfig.OpenAIRequestTimezone
	})
	provider.AutomaticAllowed = s.observationAutomaticAllowed
	provider.AcquireAutomatic = s.guardAutomaticObservation
	service, err := accountinsight.New(s.cfg.OutputRoot, provider)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("account query storage unavailable")
		}
		return
	}
	s.insights = service
}
func (s *Server) StartAccountInsights(ctx context.Context) {
	if s.insights != nil {
		s.insights.Start(ctx)
	}
}
func (s *Server) accountInsightsAPI(w http.ResponseWriter, r *http.Request) {
	if s.insights == nil {
		writeError(w, http.StatusServiceUnavailable, "账号查询存储不可用")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/account-insights")
	switch {
	case path == "/settings" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.insights.Settings())
	case path == "/settings" && r.Method == http.MethodPut:
		var c accountinsight.Settings
		if !decodeSettingsReplacement(w, r, &c) {
			return
		}
		for _, id := range c.ExcludedAccountIDs {
			if !application.ValidObservationSubject(id) {
				writeError(w, http.StatusBadRequest, "查询排除列表包含无效标识")
				return
			}
		}
		settings, err := s.insights.Update(r.Context(), c)
		if err != nil {
			status := 400
			outcome := "failed"
			uncertain := errors.Is(err, accountinsight.ErrPersistenceUncertain)
			if errors.Is(err, accountinsight.ErrConflict) {
				status = 409
			}
			if uncertain || errors.Is(err, accountinsight.ErrPersistence) || errors.Is(err, accountinsight.ErrClosed) {
				status = 503
			}
			if uncertain {
				outcome = "unknown"
			}
			writeJSON(w, status, map[string]any{"error": err.Error(), "settings": settings, "uncertain": uncertain, "outcome": outcome})
			return
		}
		writeJSON(w, 200, settings)
	case path == "/status" && r.Method == http.MethodGet:
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			writeError(w, http.StatusBadRequest, "查询账号列表格式无效")
			return
		}
		values, selected := query["ids"]
		if !selected {
			status, err := s.insights.StatusWithError()
			if err != nil {
				writeInsightReadError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, status)
			return
		}
		if len(values) != 1 {
			writeError(w, http.StatusBadRequest, "查询账号列表只能指定一次")
			return
		}
		ids := strings.Split(values[0], ",")
		if len(ids) > 1000 {
			writeError(w, http.StatusBadRequest, "一次最多读取1000个账号的刷新状态")
			return
		}
		for _, id := range ids {
			if !application.ValidObservationSubject(id) {
				writeError(w, http.StatusBadRequest, "查询账号列表包含无效标识")
				return
			}
		}
		status, err := s.insights.StatusForSelectionWithError(ids)
		if err != nil {
			writeInsightReadError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, status)
	case path == "/refresh" && r.Method == http.MethodPost:
		var body struct {
			IDs                    []string          `json:"ids"`
			All                    bool              `json:"all"`
			AccountVersions        map[string]string `json:"accountVersions"`
			AuthorizationRevisions map[string]string `json:"authorizationRevisions"`
		}
		if !decodeObservationJSON(w, r, &body, "ids", "all", "authorizationRevisions", "accountVersions") {
			return
		}
		if !validObservationScope(body.All, body.IDs, body.AuthorizationRevisions != nil || body.AccountVersions != nil) {
			writeError(w, 400, "请选择查询账号，或单独使用全部账号")
			return
		}
		var receipt accountinsight.Receipt
		var err error
		if body.All {
			receipt, err = s.insights.RefreshAll()
		} else {
			if !validateInsightExpected(w, body.IDs, body.AuthorizationRevisions) {
				return
			}
			if !validObservationAccounts(body.IDs, body.AccountVersions, body.AuthorizationRevisions) {
				writeError(w, 400, "账号版本与所选记录不一致，请重新读取")
				return
			}
			receipt, err = s.insights.RefreshSelection(body.IDs, body.AccountVersions, body.AuthorizationRevisions)
		}
		if err != nil {
			status := 400
			if errors.Is(err, accountinsight.ErrDisabled) || errors.Is(err, accountinsight.ErrClosed) {
				status = 409
			}
			if errors.Is(err, accountinsight.ErrAuthorizationChanged) {
				writeInsightAuthorizationChanged(w, err)
				return
			}
			if errors.Is(err, accountinsight.ErrAccountsUnavailable) {
				writeInsightReadError(w, err)
				return
			}
			writeError(w, status, err.Error())
			return
		}
		writeJSON(w, 202, receipt)
	case strings.HasPrefix(path, "/queries/") && strings.HasSuffix(path, "/cancel") && r.Method == http.MethodPost:
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/queries/"), "/cancel")
		if !application.ValidObservationSubject(id) {
			writeError(w, 400, "invalid query identifier")
			return
		}
		// Older account clients sent an empty body or {}. An explicit field
		// must never be ignored or decoded as a missing condition.
		var body map[string]string
		if r.Body != nil && r.ContentLength != 0 && !decodeJSON(w, r, &body) {
			return
		}
		for key, value := range body {
			if value == "" || key != "authorizationRevision" && key != "queryId" ||
				key == "queryId" && !safePathID(value) || key == "authorizationRevision" && !qualityAuthorizationRevisionValid(id, value) {
				writeError(w, http.StatusBadRequest, "查询取消回执无效，请重新读取后核对")
				return
			}
		}
		revision, queryID := body["authorizationRevision"], body["queryId"]
		if _, credential := application.ParseCredentialSubject(id); credential && (!inventory.ValidItemID(revision) || queryID == "") {
			writeError(w, http.StatusBadRequest, "凭证查询取消需要原授权版本和查询编号")
			return
		}
		cancelled, err := s.insights.CancelExpected(id, revision, queryID)
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "查询任务或授权已变化，未取消，请重新读取后核对", "code": "authorization_changed", "outcome": "not_accepted"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"cancelled": cancelled})
	case path == "" && r.Method == http.MethodGet:
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["ids"]) > 1 {
			writeError(w, http.StatusBadRequest, "查询账号列表格式无效")
			return
		}
		var ids []string
		if query.Get("ids") != "" {
			ids = strings.Split(query.Get("ids"), ",")
		}
		if len(ids) > 100 {
			writeError(w, 400, "一次最多读取100个账号")
			return
		}
		for _, id := range ids {
			if !application.ValidObservationSubject(id) {
				writeError(w, http.StatusBadRequest, "查询账号列表包含无效标识")
				return
			}
		}
		out, revision, err := s.insights.SnapshotsWithError(ids)
		if err != nil {
			writeInsightReadError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"snapshots": out, "revision": revision})
	case strings.HasPrefix(path, "/") && len(path) > 1 && !strings.Contains(path[1:], "/") && r.Method == http.MethodGet:
		if !application.ValidObservationSubject(path[1:]) {
			writeError(w, http.StatusBadRequest, "查询账号标识无效")
			return
		}
		v, ok, err := s.insights.SnapshotWithError(path[1:])
		if err != nil {
			writeInsightReadError(w, err)
			return
		}
		if !ok {
			writeError(w, 404, "账号不存在")
			return
		}
		writeJSON(w, 200, v)
	default:
		writeError(w, 404, "unknown account query route")
	}
}

func validateInsightExpected(w http.ResponseWriter, ids []string, expected map[string]string) bool {
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !application.ValidObservationSubject(id) {
			writeError(w, http.StatusBadRequest, "查询账号列表包含无效标识")
			return false
		}
		selected[id] = true
		if _, credential := application.ParseCredentialSubject(id); credential && !inventory.ValidItemID(expected[id]) {
			writeError(w, http.StatusBadRequest, "凭证查询需要已核实的授权版本")
			return false
		}
	}
	for id, revision := range expected {
		if !selected[id] || revision == "" || len(revision) > 256 {
			writeError(w, http.StatusBadRequest, "查询授权版本与所选记录不一致")
			return false
		}
	}
	return true
}

func writeInsightReadError(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": accountinsight.ErrAccountsUnavailable.Error(), "code": "observation_subjects_unavailable", "outcome": "not_accepted"})
}

func writeInsightAuthorizationChanged(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusConflict, map[string]any{"error": accountinsight.ErrAuthorizationChanged.Error(), "code": "authorization_changed", "outcome": "not_accepted"})
}
