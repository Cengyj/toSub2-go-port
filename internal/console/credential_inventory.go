package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/sub2api"
)

func (s *Server) initializeInventory() {
	s.initializeInventoryRepository()
	s.initializeInventoryWorkflow()
}

// Observation services load and reconcile their persisted histories during
// construction. The inventory must already exist then, even though its upload
// workflow depends on the quality controller constructed afterwards.
func (s *Server) initializeInventoryRepository() {
	protector, _ := s.monitorVault.(credentials.StateProtector)
	s.inventory = inventory.New(s.cfg.OutputRoot, protector)
}

func (s *Server) initializeInventoryWorkflow() {
	origin := s.cfg.ChatGPTBase
	if origin == "" {
		origin = "https://chatgpt.com"
	}
	deps := replenish.Dependencies{Connection: s.inventoryConnection, GuardAutomatic: s.guardInventoryMonitor,
		AccountSource: s.accountSourceHooks(),
		UnifiedPolicy: s.unifiedInventoryPolicy, UnifiedTarget: s.unifiedInventoryTarget,
		UnifiedOverview:  s.unifiedInventoryOverview,
		AutomaticAllowed: s.inventoryAutomaticAllowed, Origin: origin, Completed: func(run replenish.Run) {
			if s.logger != nil {
				s.logInventoryRun(run)
			}
		}, Guard: s.inventoryGuard, Quality: s.quality.InventoryUploadCheck, Refresh: s.quality.RefreshInventory}
	s.replenish, s.inventoryInitErr = replenish.New(s.cfg.OutputRoot, s.inventory, deps)
}

func (s *Server) logInventoryRun(run replenish.Run) {
	fields := []any{"operation", run.OperationID, "target", run.Target, "action", run.Action,
		"outcome", run.Code, "planned", run.Planned, "dispatched", run.Dispatched,
		"accepted", run.Accepted, "pending", run.Pending, "remaining", run.Remaining,
		"cleanup_dispatched", run.CleanupDispatched, "cleaned", run.Cleaned}
	if run.Trigger != "" {
		fields = append(fields, "trigger", run.Trigger)
	}
	if run.LocalCandidates != nil {
		fields = append(fields, "local_candidates", *run.LocalCandidates)
	}
	if len(run.CandidateSkips) > 0 {
		fields = append(fields, "candidate_skips", run.CandidateSkips)
	}
	if run.ReviewProgress != nil {
		fields = append(fields, slog.Group("review_progress", "attempt", run.ReviewProgress.Attempt,
			"count", run.ReviewProgress.Count, "interval_seconds", run.ReviewProgress.IntervalSeconds))
	}
	if !run.FinishedAt.IsZero() {
		fields = append(fields, "finished_at", run.FinishedAt)
	}
	if !run.NextInspectionAt.IsZero() {
		fields = append(fields, "next_inspection_at", run.NextInspectionAt)
	}
	if run.HTTPStatus > 0 {
		fields = append(fields, "http_status", run.HTTPStatus)
	}
	for _, phase := range []struct {
		name  string
		stage *replenish.RunStage
	}{{"cleanup", run.CleanupStage}, {"replenish", run.ReplenishStage}} {
		if phase.stage != nil {
			v := phase.stage
			fields = append(fields, slog.Group(phase.name, "outcome", v.Code, "planned", v.Planned,
				"dispatched", v.Dispatched, "accepted", v.Accepted, "cleaned", v.Cleaned,
				"pending", v.Pending, "remaining", v.Remaining, "http_status", v.HTTPStatus, "inspection", v.InspectionCode))
		}
	}
	if p := run.PolicySnapshot; p != nil {
		policyFields := []any{"source", p.SourceScope,
			"count_enabled", p.CountEnabled, "target_count", p.TargetCount,
			"quota_enabled", p.QuotaEnabled, "quota_threshold_percent", p.ThresholdPercent}
		if p.GroupIDs != nil {
			policyFields = append(policyFields, "group_ids", p.GroupIDs)
		}
		if p.PreUploadReview.Count > 0 {
			policyFields = append(policyFields, slog.Group("pre_upload_review", "enabled", p.PreUploadReview.Enabled,
				"count", p.PreUploadReview.Count, "interval_seconds", p.PreUploadReview.IntervalSeconds))
		}
		fields = append(fields, slog.Group("policy", policyFields...))
	}
	if run.InitialObservation != nil {
		fields = append(fields, inventoryObservationLog("initial_observation", run.InitialObservation))
	}
	if run.Observation != nil && run.Observation != run.InitialObservation {
		fields = append(fields, inventoryObservationLog("last_observation", run.Observation))
	}
	s.logger.Info("凭证库存操作已记录", fields...)
}

func inventoryObservationLog(name string, o *replenish.Summary) slog.Attr {
	fields := []any{"at", o.At, "range_complete", o.Complete, "count_complete", o.CountComplete,
		"quota_complete", o.QuotaComplete, "reason", o.Reason}
	if o.CountBasis != "" {
		fields = append(fields, "count_basis", o.CountBasis)
	}
	if o.ObservedRecords != nil {
		fields = append(fields, "oauth_records_read", *o.ObservedRecords)
	}
	if o.EligibleRecords != nil {
		fields = append(fields, "eligible_oauth_records", *o.EligibleRecords)
	}
	if o.Complete {
		fields = append(fields, "confirmed_normal", o.Normal, "abnormal", o.Abnormal, "unknown", o.Unknown)
	}
	if o.QuotaComplete {
		fields = append(fields, "quota_percent", o.Percent, "quota_basis", o.QuotaBasis)
	}
	return slog.Group(name, fields...)
}

func (s *Server) StartInventory(ctx context.Context) {
	if s.poolPipeline != nil {
		s.poolPipeline.Start(ctx)
		return
	}
	if s.replenish != nil {
		s.replenish.Start(ctx)
	}
}
func (s *Server) inventoryGuard(ctx context.Context, i inventory.Item) error {
	busy, err := s.jobs.CheckInventoryAccount(ctx, i.Email)
	if busy {
		return replenish.ErrBusy
	}
	return err
}
func (s *Server) inventoryConnection(t string) replenish.Connection {
	var c replenish.Connection
	var stamp any
	var e error
	switch t {
	case "cpa":
		s.cpaMu.Lock()
		defer s.cpaMu.Unlock()
		c.BaseURL = s.cpa.BaseURL
		if !s.cpaConfiguredLocked() || s.cpaMonitor.uncertain || !s.cpa.persistent || !s.cpaConnectionConfirmedLocked(context.Background()) {
			return c
		}
		c.Adapter, e = remote.NewCPA(s.cpaConfigLocked())
		stamp = []any{t, c.BaseURL, s.cpa.Revision, s.cpa.CredentialRef}
	case "sub2api":
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		raw, err := s.integrationSettings.LoadOptional(ctx, settings.Sub2API)
		cancel()
		if err != nil {
			return replenish.Connection{Issue: "upload_settings_unreadable"}
		}
		var cfg sub2api.Config
		var opts sub2api.UploadOptions
		if raw != nil {
			cfg, opts, err = parseSavedUploadSettings(raw)
			if err != nil {
				return replenish.Connection{Issue: "upload_settings_invalid"}
			}
			stamp = []any{t, cfg.BaseURL, cfg.APIKey, opts}
		} else {
			// Older installations may only have the monitor's persisted connection.
			var saved sub2api.MonitorConfig
			var ok bool
			cfg, saved, ok = s.confirmedSub2Settings()
			if !ok {
				return replenish.Connection{BaseURL: cfg.BaseURL}
			}
			opts = monitorUploadOptions(saved)
			stamp = []any{t, cfg.BaseURL, saved.CredentialRef, opts}
		}
		c.BaseURL = cfg.BaseURL
		c.Adapter, e = remote.NewSub2API(cfg, opts)
		c.Sub2APIUpload = &opts
	default:
		return c
	}
	if e != nil {
		return c
	}
	canonical, err := application.InventoryInstance(t, c.BaseURL)
	if err != nil {
		return c
	}
	c.BaseURL = canonical
	b, _ := json.Marshal(stamp)
	sum := sha256.Sum256(b)
	c.Revision = hex.EncodeToString(sum[:])
	c.Version = replenish.Version(c.Revision)
	c.Configured = true
	return c
}

// Return the applied legacy monitor connection and its durable key reference.
func (s *Server) confirmedSub2Settings() (sub2api.Config, sub2api.MonitorConfig, bool) {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	cfg := s.monitorConfig
	if s.monitor == nil || s.monitorUncertain || !s.monitorKeyPersistent || cfg.APIKey == "" || cfg.BaseURL == "" {
		return cfg, sub2api.MonitorConfig{}, false
	}
	saved := s.monitor.Configuration()
	confirmed := saved.CredentialRef != "" && saved.CredentialRef == s.inventorySub2Ref &&
		cfg.BaseURL == saved.BaseURL && slices.Equal(cfg.GroupIDs, saved.GroupIDs) && s.sub2ConnectionMatchesLocked(saved)
	return cfg, saved, confirmed
}

func monitorUploadOptions(saved sub2api.MonitorConfig) sub2api.UploadOptions {
	if saved.InventoryUploadOptions != nil {
		opts := *saved.InventoryUploadOptions
		opts.GroupIDs = saved.GroupIDs
		opts.OpenAIRequestTimezone = saved.OpenAIRequestTimezone
		return opts
	}
	return sub2api.UploadOptions{GroupIDs: saved.GroupIDs, CodexFingerprintMode: saved.CodexFingerprintMode, OpenAIRequestTimezone: saved.OpenAIRequestTimezone}
}

func parseSavedUploadSettings(raw json.RawMessage) (sub2api.Config, sub2api.UploadOptions, error) {
	var doc map[string]any
	// Preserve the original numbers through validation. A fractional ID
	// close to an integer must not acquire that group's or proxy's scope.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil {
		return sub2api.Config{}, sub2api.UploadOptions{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return sub2api.Config{}, sub2api.UploadOptions{}, settings.ErrInvalid
	}
	return sub2api.ParseUploadSettings(doc)
}

func (s *Server) sub2SettingsApplied(snapshot settings.Snapshot) bool {
	active, saved, ok := s.confirmedSub2Settings()
	if !ok || snapshot.Revision == 0 {
		return false
	}
	cfg, opts, err := parseSavedUploadSettings(snapshot.Config)
	return err == nil && sameSub2Settings(cfg, opts, active, monitorUploadOptions(saved))
}

// Compare effective options using the same omissions as their disk format.
// Nil and empty lists agree, while an explicit priority of zero stays distinct.
func sameSub2Settings(cfg sub2api.Config, opts sub2api.UploadOptions, active sub2api.Config, applied sub2api.UploadOptions) bool {
	if cfg.BaseURL != active.BaseURL || cfg.APIKey != active.APIKey {
		return false
	}
	want, _ := json.Marshal(opts)
	got, _ := json.Marshal(applied)
	return bytes.Equal(want, got)
}

func inventoryError(w http.ResponseWriter, e error) {
	status, code, msg := 503, "inventory_unavailable", "库存服务暂不可用，请核对本地存储"
	out := map[string]any{}
	switch {
	case errors.Is(e, replenish.ErrUnifiedControl):
		status, code, msg = 409, "unified_control", replenish.ErrUnifiedControl.Error()
	case errors.Is(e, replenish.ErrAutomaticTargetUnreadable):
		code, msg = "automatic_target_unreadable", replenish.ErrAutomaticTargetUnreadable.Error()
		out["outcome"] = "not_accepted"
	case errors.Is(e, replenish.ErrPolicyUnreadable):
		// Policy save and run admission both read this target's policy before
		// committing. Failures after admission belong to the operation journal.
		code, msg = "policy_unreadable", replenish.ErrPolicyUnreadable.Error()
		out["outcome"] = "not_accepted"
	case errors.Is(e, replenish.ErrQuotaBasis):
		status, code, msg = 409, "quota_basis_changed", "额度规则已更新为直接相加，请重新加载控制台后保存策略"
	case errors.Is(e, replenish.ErrAdvanceVersion):
		status, code, msg = 409, "advance_version_changed", replenish.ErrAdvanceVersion.Error()
		out["outcome"] = "not_accepted"
	case errors.Is(e, replenish.ErrAdvancePolicy):
		status, code, msg = 400, "advance_policy_invalid", replenish.ErrAdvancePolicy.Error()
		out["outcome"] = "not_accepted"
	case errors.Is(e, replenish.ErrPreUploadReview):
		status, code, msg = 400, "pre_upload_review_invalid", replenish.ErrPreUploadReview.Error()
		out["outcome"] = "not_accepted"
	case errors.Is(e, inventory.ErrInvalid), errors.Is(e, replenish.ErrPolicy):
		status, code, msg = 400, "invalid", "数据、策略或范围无效"
	case errors.Is(e, inventory.ErrNotFound):
		status, code, msg = 404, "not_found", "没有找到此库存或操作"
	case errors.Is(e, replenish.ErrRevision), errors.Is(e, inventory.ErrConflict):
		status, code, msg = 409, "revision_changed", "记录或配置已变化，请重新读取"
	case errors.Is(e, replenish.ErrBusy):
		status, code, msg = 409, "busy", "该目标已有操作正在进行"
	case errors.Is(e, replenish.ErrConnection):
		status, code, msg = 409, "connection_required", "请先在服务配置中确认并保存目标连接"
	case errors.Is(e, replenish.ErrPaused):
		status, code, msg = 409, "paused", "维护、关闭或策略已暂停新操作"
	case errors.Is(e, replenish.ErrWrite):
		code, msg = "write_failed", "写入未提交，已停止操作"
		out["outcome"] = "not_accepted"
	case errors.Is(e, replenish.ErrRunIndex):
		code, msg = "run_index_unconfirmed", replenish.ErrRunIndex.Error()
		out["outcome"] = "accepted"
	case errors.Is(e, inventory.ErrMaterialMissing):
		code, msg = "material_missing", "本地材料文件缺失"
	case errors.Is(e, inventory.ErrDecrypt):
		code, msg = "material_unreadable", "材料读取或校验失败"
	case errors.Is(e, inventory.ErrUncertain), errors.Is(e, replenish.ErrStorage):
		code, msg = "commit_unconfirmed", "本地记录未能确认，请读取操作记录核实"
	}
	out["error"], out["code"], out["uncertain"] = msg, code, code == "commit_unconfirmed" || code == "run_index_unconfirmed"
	writeJSON(w, status, out)
}
func inventoryPage(q url.Values) (int, int, bool) {
	parse := func(k string, d int) (int, error) {
		v := q.Get(k)
		if v == "" {
			return d, nil
		}
		return strconv.Atoi(v)
	}
	p, e := parse("page", 1)
	size, se := parse("pageSize", 25)
	return p, size, e == nil && se == nil && p > 0 && p <= 1000000 && size >= 1 && size <= 100
}
func (s *Server) inventoryAPI(w http.ResponseWriter, r *http.Request) {
	if s.replenish == nil || s.inventory == nil {
		inventoryError(w, inventory.ErrUnavailable)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/inventory/")
	// These commands require readable local material before starting any item or
	// batch commit. Do not infer this outcome from ErrUnavailable later: a
	// storage read can also fail after a write has already been committed.
	if r.Method == http.MethodPost && (path == "imports" || path == "activation") && !s.inventory.Available() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "凭证本地存储不可用，本次操作未受理；请检查目录权限和存储空间后重试",
			"code":  "storage_unavailable", "outcome": "not_accepted", "uncertain": false,
		})
		return
	}
	if path == "runs" && r.Method == http.MethodGet {
		sendRunHistory(w, r, s.readInventoryHistory)
		return
	}
	if path == "run-summary" {
		s.monitorHistory(w, r)
		return
	}
	if path == "item-states" && r.Method == http.MethodGet {
		s.inventoryItemStates(w, r)
		return
	}
	parts := strings.Split(path, "/")
	ctx := r.Context()
	var result any
	var e error
	q := r.URL.Query()
	switch {
	case path == "automatic-target" && r.Method == http.MethodGet:
		view := s.monitorSafety(ctx)
		if e = view.Inventory.SelectionError; e == nil {
			result = struct {
				*replenish.AutomaticTarget
				PauseReason string `json:"pauseReason,omitempty"`
			}{view.Inventory.Selection, view.Reason}
		}
	case path == "automatic-target" && r.Method == http.MethodPut:
		if s.poolMonitorGate.Load() != nil {
			writeError(w, http.StatusConflict, "策略入口已统一，请在号池监控选择模式和目标后保存并应用")
			return
		}
		var request struct {
			Target   *string `json:"target"`
			Revision *int64  `json:"revision"`
		}
		if !decodeJSON(w, r, &request) {
			return
		}
		if request.Target == nil || request.Revision == nil || *request.Revision < 0 {
			inventoryError(w, inventory.ErrInvalid)
			return
		}
		result, e = s.replenish.SelectAutomaticTarget(ctx, *request.Target, *request.Revision)
	case path == "imports" && r.Method == http.MethodPost:
		s.importInventory(w, r)
		return
	case len(parts) == 2 && parts[0] == "imports" && r.Method == http.MethodGet:
		result, e = s.inventory.Batch(ctx, parts[1])
	case path == "items" && r.Method == http.MethodGet:
		p, size, ok := inventoryPage(q)
		if !ok {
			inventoryError(w, inventory.ErrInvalid)
			return
		}
		page, err := s.inventory.List(ctx, inventory.Query{Search: q.Get("q"), State: q.Get("state"), Source: q.Get("source"), BatchID: q.Get("batchId"), Page: p, PageSize: size})
		if err != nil {
			inventoryError(w, err)
			return
		}
		e = s.replenish.AnnotateAutoInspections(ctx, page.Items)
		items := make([]publicCredential, 0, len(page.Items))
		for _, item := range page.Items {
			items = append(items, s.publicCredential(item))
		}
		result = struct {
			inventory.Page
			Items []publicCredential `json:"items"`
		}{Page: page, Items: items}
	case len(parts) == 2 && parts[0] == "items" && r.Method == http.MethodGet:
		item, err := s.inventory.Get(ctx, parts[1])
		if err != nil {
			inventoryError(w, err)
			return
		}
		items := []inventory.Item{item}
		e = s.replenish.AnnotateAutoInspections(ctx, items)
		result = s.publicCredential(items[0])
	case len(parts) == 3 && parts[0] == "items" && parts[2] == "refresh-subscription" && r.Method == http.MethodPost:
		s.refreshInventorySubscription(w, r, parts[1])
		return
	case len(parts) == 3 && parts[0] == "items" && parts[2] == "expiration" && r.Method == http.MethodPost:
		s.setInventoryExpiry(w, r, parts[1])
		return
	case len(parts) == 3 && parts[0] == "items" && parts[2] == "download" && r.Method == http.MethodGet:
		s.downloadInventoryCredential(w, r, parts[1])
		return
	case len(parts) == 3 && parts[0] == "items" && parts[2] == "recover" && r.Method == http.MethodPost:
		var request struct {
			Revision int64 `json:"revision"`
		}
		if !decodeJSON(w, r, &request) {
			return
		}
		i, err := s.inventory.Get(ctx, parts[1])
		if err != nil {
			inventoryError(w, err)
			return
		}
		if i.Revision != request.Revision {
			inventoryError(w, inventory.ErrConflict)
			return
		}
		result, e = s.replenish.Recover(ctx, i)
	case path == "activation" && r.Method == http.MethodPost:
		var input struct {
			IDs     []inventory.Selection `json:"ids"`
			Enabled *bool                 `json:"enabled"`
		}
		if !decodeJSON(w, r, &input) {
			return
		}
		if input.Enabled == nil || len(input.IDs) == 0 || len(input.IDs) > inventory.MaxItems {
			inventoryError(w, inventory.ErrInvalid)
			return
		}
		changes, err := s.inventory.Activate(ctx, input.IDs, *input.Enabled)
		e = err
		result = map[string]any{"results": changes}
	case path == "removal" && r.Method == http.MethodPost:
		var input struct {
			IDs []inventory.Selection `json:"ids"`
		}
		if !decodeJSON(w, r, &input) {
			return
		}
		changes, err := s.inventory.Remove(ctx, input.IDs)
		e = err
		result = map[string]any{"results": changes}
	case len(parts) >= 2 && parts[0] == "targets" && (parts[1] == "cpa" || parts[1] == "sub2api"):
		t := parts[1]
		switch {
		case len(parts) == 2 && r.Method == http.MethodGet:
			if q.Get("view") == "manual" {
				result, e = s.replenish.ManualTargetContext(ctx, t)
			} else if r.Header.Get("X-Inventory-Validate") == "1" {
				body, sum, err := s.replenish.StatusJSON(ctx, t, inventoryValidator(r))
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					inventoryError(w, err)
					return
				}
				sendInventoryView(w, r, body, sum)
				return
			} else {
				result, e = s.replenish.StatusContext(ctx, t)
			}
			if ctx.Err() != nil {
				return
			}
		case len(parts) == 3 && parts[2] == "policy" && r.Method == http.MethodPut:
			if s.poolMonitorGate.Load() != nil {
				writeError(w, http.StatusConflict, "策略入口已统一，请在号池监控选择目标后保存并应用")
				return
			}
			var p inventoryPolicyRequest
			if !decodeJSON(w, r, &p) {
				return
			}
			result, e = s.replenish.Save(ctx, t, replenish.Policy(p))
		case len(parts) == 3 && parts[2] == "manual-upload" && r.Method == http.MethodPost:
			var request struct {
				OperationID    string                `json:"operationId"`
				PolicyRevision *int64                `json:"policyRevision"`
				ConfigRevision string                `json:"configRevision"`
				IDs            []inventory.Selection `json:"ids"`
			}
			if !decodeJSON(w, r, &request) {
				return
			}
			if request.PolicyRevision == nil || request.ConfigRevision == "" {
				inventoryError(w, inventory.ErrInvalid)
				return
			}
			result, e = s.replenish.ManualUpload(ctx, t, request.OperationID, *request.PolicyRevision, request.ConfigRevision, request.IDs)
		case len(parts) == 3 && r.Method == http.MethodPost:
			switch parts[2] {
			case "observe", "preview", "execute", "cleanup-preview", "cleanup", "finish-waiting":
			case "delete-account":
				if t != "sub2api" {
					writeError(w, 404, "unknown inventory action")
					return
				}
			default:
				writeError(w, 404, "unknown inventory action")
				return
			}
			var a struct {
				ExpectedAction string    `json:"expectedAction"`
				PolicyRevision *int64    `json:"policyRevision"`
				ConfigRevision string    `json:"configRevision"`
				OperationID    string    `json:"operationId"`
				RemoteID       string    `json:"remoteId"`
				ObservedAt     time.Time `json:"observedAt"`
			}
			if !decodeJSON(w, r, &a) {
				return
			}
			if a.PolicyRevision == nil {
				inventoryError(w, inventory.ErrInvalid)
				return
			}
			if parts[2] == "finish-waiting" {
				result, e = s.finishIndependentPoolWait(ctx, t, a.OperationID, *a.PolicyRevision, a.ConfigRevision, a.ExpectedAction)
			} else if parts[2] == "delete-account" {
				result, e = s.replenish.DeleteSub2Account(ctx, a.OperationID, *a.PolicyRevision, a.ConfigRevision, a.RemoteID, a.ObservedAt)
			} else {
				result, e = s.replenish.Act(ctx, t, parts[2], a.OperationID, *a.PolicyRevision, a.ConfigRevision)
			}
		default:
			writeError(w, 404, "unknown inventory route")
			return
		}
	default:
		writeError(w, 404, "unknown inventory route")
		return
	}
	if e != nil {
		inventoryError(w, e)
		return
	}
	if r.Method == http.MethodGet {
		writeInventoryView(w, r, result)
		return
	}
	writeJSON(w, 200, result)
}

// Conditional polling is explicitly requested by an already open view.
// The complete, freshly checked representation covers time-dependent fields,
// inspection annotations and independent receipts at the same item revision.
// No response contents are retained by the server.
func writeInventoryView(w http.ResponseWriter, r *http.Request, result any) {
	if r.Header.Get("X-Inventory-Validate") != "1" {
		writeJSON(w, http.StatusOK, result)
		return
	}
	body, err := json.Marshal(result)
	if err != nil {
		inventoryError(w, inventory.ErrUnavailable)
		return
	}
	sendInventoryView(w, r, body, sha256.Sum256(body))
}

func inventoryValidator(r *http.Request) (sum [sha256.Size]byte) {
	tags := r.Header.Values("If-None-Match")
	if len(tags) != 1 || len(tags[0]) != 2*sha256.Size+2 {
		return sum
	}
	tag := tags[0]
	if tag[0] != '"' || tag[len(tag)-1] != '"' || strings.ToLower(tag) != tag {
		return sum
	}
	if _, err := hex.Decode(sum[:], []byte(tag[1:len(tag)-1])); err != nil {
		return [sha256.Size]byte{}
	}
	return sum
}

func sendInventoryView(w http.ResponseWriter, r *http.Request, body []byte, digest [sha256.Size]byte) {
	if r.Context().Err() != nil {
		return
	}
	tag := `"` + hex.EncodeToString(digest[:]) + `"`
	w.Header().Set("ETag", tag)
	if supplied := r.Header.Values("If-None-Match"); len(supplied) == 1 && supplied[0] == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if _, err := w.Write(body); err == nil {
		_, _ = w.Write([]byte{'\n'})
	}
}

func (s *Server) importInventory(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, inventory.MaxBatchBytes+(1<<20))
	mr, e := r.MultipartReader()
	if e != nil {
		inventoryError(w, inventory.ErrInvalid)
		return
	}
	id := ""
	var files []inventory.File
	size := 0
	for {
		part, e := mr.NextPart()
		if e == io.EOF {
			break
		}
		if e != nil {
			inventoryError(w, inventory.ErrInvalid)
			return
		}
		switch part.FormName() {
		case "operationId":
			b, e := io.ReadAll(io.LimitReader(part, 97))
			if e != nil || id != "" || !replenish.ValidID(string(b)) {
				inventoryError(w, inventory.ErrInvalid)
				return
			}
			id = string(b)
		case "files":
			if len(files) >= inventory.MaxFiles || part.FileName() == "" {
				inventoryError(w, inventory.ErrInvalid)
				return
			}
			b, e := io.ReadAll(io.LimitReader(part, inventory.MaxFileBytes+1))
			size += len(b)
			if e != nil || len(b) > inventory.MaxFileBytes || size > inventory.MaxBatchBytes {
				inventoryError(w, inventory.ErrInvalid)
				return
			}
			files = append(files, inventory.File{Name: part.FileName(), Data: b})
		default:
			inventoryError(w, inventory.ErrInvalid)
			return
		}
		part.Close()
	}
	if len(files) == 0 || id == "" {
		inventoryError(w, inventory.ErrInvalid)
		return
	}
	batch, e := s.inventory.Import(r.Context(), id, files)
	if e != nil {
		inventoryError(w, e)
		return
	}
	writeJSON(w, 200, batch)
}
