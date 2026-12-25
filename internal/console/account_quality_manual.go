package console

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/modelprobe"
)

func (s *Server) accountQualityManualAPI(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method == http.MethodGet && path == "/manual" {
		query, parseErr := url.ParseQuery(r.URL.RawQuery)
		id := query.Get("id")
		version, revision := query.Get("accountVersion"), query.Get("authorizationRevision")
		// The first read establishes the grant for a selected row. Later
		// requests follow the original receipt even after a directory change.
		if parseErr != nil || !application.ValidObservationSubject(id) ||
			query.Has("requestId") && (query.Has("accountVersion") || !validObservationReceipt(id, query.Get("requestId"), revision, true)) ||
			!query.Has("requestId") && !validObservationRead(id, version, revision) {
			writeError(w, 400, "请选择手动检测账号")
			return
		}
		for key, values := range query {
			if len(values) != 1 || values[0] == "" || key != "id" && key != "requestId" && key != "authorizationRevision" && key != "accountVersion" {
				writeError(w, 400, "手动检测读取字段无效")
				return
			}
		}
		record, err := s.quality.ManualProbeForSelection(id, query.Get("requestId"), version, revision)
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
	fields := []string{"id", "requestId", "authorizationRevision"}
	if path == "/manual" {
		fields = append(fields, "task", "options", "accountVersion")
	}
	if !decodeObservationJSON(w, r, &req, fields...) {
		return
	}
	if !application.ValidObservationSubject(req.ID) || !validObservationReceipt(req.ID, req.RequestID, req.AuthorizationRevision, true) {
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
	selected, optionsErr := accountquality.DecodeRunOptions(req.Options)
	if optionsErr != nil {
		writeError(w, 400, "请选择完整有效的单次模型与推理强度")
		return
	}
	var version string
	if req.AccountVersion != nil {
		version = *req.AccountVersion
	}
	if req.AccountVersion != nil && version == "" || !validObservationRead(req.ID, version, req.AuthorizationRevision) {
		writeError(w, 400, "手动检测账号或授权版本无效")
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
