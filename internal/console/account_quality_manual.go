package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/modelprobe"
)

func (s *Server) accountQualityManualAPI(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method == http.MethodGet && path == "/manual" {
		query, parseErr := url.ParseQuery(r.URL.RawQuery)
		ids, ok := qualityRequestIDs([]string{query.Get("id")})
		version, revision := query.Get("accountVersion"), query.Get("authorizationRevision")
		if parseErr != nil || !ok || len(ids) != 1 || !qualityAuthorizationRevisionValid(query.Get("id"), revision) ||
			query.Has("accountVersion") && (query.Has("requestId") || !validObservationAccountVersion(query.Get("id"), version)) {
			writeError(w, 400, "请选择手动检测账号")
			return
		}
		for key, values := range query {
			if len(values) != 1 || key != "id" && key != "requestId" && key != "authorizationRevision" && key != "accountVersion" {
				writeError(w, 400, "手动检测读取字段无效")
				return
			}
		}
		record, err := s.quality.ManualProbeForSelection(ids[0], query.Get("requestId"), version, revision)
		if err != nil {
			writeJSON(w, qualityAPIStatus(err), map[string]any{"error": err.Error(), "record": record})
			return
		}
		writeJSON(w, 200, record)
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, 405, "method not allowed")
		return
	}
	var req struct {
		ID                    string          `json:"id"`
		RequestID             string          `json:"requestId"`
		Task                  string          `json:"task,omitempty"`
		Options               json.RawMessage `json:"options"`
		AccountVersion        *string         `json:"accountVersion"`
		AuthorizationRevision string          `json:"authorizationRevision"`
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	}
	if !decodeObservationJSON(w, r, &req, "id", "requestId", "task", "options", "accountVersion", "authorizationRevision") {
		return
	}
	selected, optionsErr := accountquality.DecodeRunOptions(req.Options)
	if optionsErr != nil || path == "/manual/cancel" && len(req.Options) != 0 {
		writeError(w, 400, "请选择完整有效的单次模型与推理强度")
		return
	}
	ids, ok := qualityRequestIDs([]string{req.ID})
	if !ok || len(ids) != 1 || req.RequestID == "" || !qualityAuthorizationRevisionValid(req.ID, req.AuthorizationRevision) {
		writeError(w, 400, "手动检测账号或请求标识无效")
		return
	}
	var version string
	if req.AccountVersion != nil {
		version = *req.AccountVersion
		if path == "/manual/cancel" || req.AuthorizationRevision == "" || !validObservationAccountVersion(req.ID, version) {
			writeError(w, 400, "手动检测账号或授权版本无效")
			return
		}
	}
	if path == "/manual/cancel" {
		record, err := s.quality.CancelManualProbeWithAuthorization(r.Context(), req.ID, req.RequestID, req.AuthorizationRevision)
		if err != nil {
			writeError(w, qualityAPIStatus(err), err.Error())
			return
		}
		writeJSON(w, 200, record)
		return
	}
	if req.Task != modelprobe.PelicanTask {
		writeError(w, 400, "请选择鹈鹕骑自行车题目")
		return
	}
	record, err := s.admitQualityProbe(r.Context(), func() (any, error) {
		return s.quality.StartManualProbeForSelection(r.Context(), req.ID, req.RequestID, req.Task, selected, version, req.AuthorizationRevision)
	})
	if err != nil {
		status := qualityAPIStatus(err)
		var gate *accountquality.GateError
		if errors.As(err, &gate) && (gate.Code == "cooldown" || gate.Code == "busy") {
			status = 409
		}
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, record)
}
