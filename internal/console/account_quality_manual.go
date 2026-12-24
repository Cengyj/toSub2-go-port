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
		if parseErr != nil || !ok || len(ids) != 1 || len(query["id"]) != 1 || len(query["requestId"]) > 1 || len(query["authorizationRevision"]) > 1 || !qualityAuthorizationRevisionValid(query.Get("id"), query.Get("authorizationRevision")) {
			writeError(w, 400, "请选择手动检测账号")
			return
		}
		for key := range query {
			if key != "id" && key != "requestId" && key != "authorizationRevision" {
				writeError(w, 400, "手动检测读取字段无效")
				return
			}
		}
		record, err := s.quality.ManualProbeWithAuthorization(ids[0], query.Get("requestId"), query.Get("authorizationRevision"))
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
		AuthorizationRevision string          `json:"authorizationRevision"`
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
	}
	if !decodeQualityProbeJSON(w, r, &req, "id", "requestId", "task", "options", "authorizationRevision") {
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
		return s.quality.StartManualProbeWithAuthorization(r.Context(), req.ID, req.RequestID, req.Task, selected, req.AuthorizationRevision)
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
