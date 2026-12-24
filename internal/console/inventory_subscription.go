package console

import (
	"context"
	"errors"
	"net/http"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

func (s *Server) refreshInventorySubscription(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	var request struct {
		Revision   *int64 `json:"revision"`
		Generation *int64 `json:"generation"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Revision == nil || request.Generation == nil || *request.Revision < 1 || *request.Generation < 1 {
		s.inventoryMetadataError(w, id, inventory.ErrInvalid)
		return
	}
	if s.insightController == nil || s.inventory == nil {
		s.inventoryMetadataError(w, id, inventory.ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	grant, client, release, err := s.insightController.AcquireSavedQuery(ctx, "credential:"+id)
	if err != nil {
		s.inventoryMetadataError(w, id, err)
		return
	}
	defer release()
	if grant.InventoryLease == nil {
		s.inventoryMetadataError(w, id, inventory.ErrConflict)
		return
	}
	current := grant.InventoryLease.Item()
	if current.Revision != *request.Revision || current.Generation != *request.Generation {
		s.inventoryMetadataError(w, id, inventory.ErrConflict)
		return
	}
	s.monitorMu.Lock()
	timezone := s.monitorConfig.OpenAIRequestTimezone
	s.monitorMu.Unlock()
	updated, result, err := application.RefreshInventorySubscription(ctx, grant, client, protocol.InsightsOptions{Timezone: timezone})
	if err != nil {
		s.inventoryMetadataError(w, id, err)
		return
	}
	if result.Errors == nil {
		result.Errors = []protocol.InsightError{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": s.publicCredential(updated), "subscription": result.Subscription, "warnings": result.Errors})
}

// Keep public failures closed and never return protected material or raw
// provider errors. Unknown local durability requires readback, not a retry.
func (s *Server) inventoryMetadataError(w http.ResponseWriter, id string, err error) {
	status := http.StatusServiceUnavailable
	result := map[string]any{"error": "凭证信息未能可靠保存，请重新读取并核实", "code": "metadata_persistence_failed", "outcome": "failed"}
	var acquisition *accountinsight.QueryError
	var query *application.SubscriptionRefreshError
	switch {
	case errors.Is(err, inventory.ErrUncertain):
		result["error"], result["code"], result["outcome"], result["uncertain"] = "凭证信息已写入，但持久保存结果待核实；请重新读取后核对", "persistence_uncertain", "unknown", true
		if s.inventory != nil {
			if current, readErr := s.inventory.GetState(context.Background(), id); readErr == nil {
				result["item"] = s.publicCredential(current)
			}
		}
	case errors.Is(err, inventory.ErrInvalid):
		status = http.StatusBadRequest
		result["error"], result["code"], result["outcome"] = "需要有效的凭证版本、授权代际及输入值", "invalid_metadata_request", "not_accepted"
	case errors.Is(err, inventory.ErrNotFound):
		status = http.StatusNotFound
		result["error"], result["code"] = "凭证不存在或已删除", "credential_not_found"
	case errors.Is(err, inventory.ErrConflict), errors.Is(err, jobs.ErrAccountQuerySuperseded):
		status = http.StatusConflict
		result["error"], result["code"] = "凭证状态或版本已变化，请重新读取后再操作", "query_superseded"
	case errors.As(err, &acquisition):
		status = http.StatusConflict
		result["error"], result["code"] = acquisition.Message, acquisition.Code
	case errors.As(err, &query):
		status = http.StatusBadGateway
		result["error"], result["code"] = query.Error()+"；已保留上次套餐，未重新登录", query.Failure.Code
		result["httpStatus"], result["retryAfter"] = query.Failure.HTTPStatus, query.Failure.RetryAfter
	case errors.Is(err, application.ErrSubscriptionAuthorizationExpired), errors.Is(err, application.ErrInsightGrantUnavailable):
		status = http.StatusConflict
		result["error"], result["code"] = "已保存授权不可用或已过期，本次未查询套餐，也未重新登录", "authorization_unavailable"
	case errors.Is(err, context.Canceled):
		status = http.StatusRequestTimeout
		result["error"], result["code"], result["outcome"] = "操作已取消，请重新读取凭证信息核实", "query_canceled", "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		status = http.StatusGatewayTimeout
		result["error"], result["code"] = "操作超时，请重新读取凭证信息核实", "query_timeout"
	}
	writeJSON(w, status, result)
}
