package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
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
	protector, _ := s.monitorVault.(credentials.StateProtector)
	s.inventory = inventory.New(s.cfg.OutputRoot, protector)
	origin := s.cfg.ChatGPTBase
	if origin == "" {
		origin = "https://chatgpt.com"
	}
	deps := replenish.Dependencies{Connection: s.inventoryConnection, Origin: origin, Completed: func(run replenish.Run) {
		if s.logger != nil {
			s.logInventoryRun(run)
		}
	}, Guard: s.inventoryGuard, Quality: s.quality.InventoryUploadCheck, Refresh: s.quality.RefreshInventory}
	s.replenish, _ = replenish.New(s.cfg.OutputRoot, s.inventory, deps)
}

func (s *Server) logInventoryRun(run replenish.Run) {
	fields := []any{"operation", run.OperationID, "target", run.Target, "action", run.Action,
		"outcome", run.Code, "planned", run.Planned, "dispatched", run.Dispatched,
		"accepted", run.Accepted, "pending", run.Pending, "remaining", run.Remaining,
		"cleanup_dispatched", run.CleanupDispatched, "cleaned", run.Cleaned}
	if run.Trigger != "" {
		fields = append(fields, "trigger", run.Trigger)
	}
	if p := run.PolicySnapshot; p != nil {
		policyFields := []any{"source", p.SourceScope,
			"count_enabled", p.CountEnabled, "target_count", p.TargetCount,
			"quota_enabled", p.QuotaEnabled, "quota_threshold_percent", p.ThresholdPercent}
		if p.GroupIDs != nil {
			policyFields = append(policyFields, "group_ids", p.GroupIDs)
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
	if o.ObservedRecords != nil {
		fields = append(fields, "oauth_records_read", *o.ObservedRecords)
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
	if s.replenish != nil {
		s.replenish.Start(ctx)
	}
}
func (s *Server) inventoryGuard(ctx context.Context, i inventory.Item) error {
	if e := s.jobs.CheckTOTPExportEmailContext(ctx, i.Email); e != nil {
		return e
	}
	if j, ok := s.jobs.FindByEmail(i.Email); ok {
		if j.Status == "queued" || s.jobs.ActiveAccountOperation(j.ID) {
			return replenish.ErrBusy
		}
		if e := s.jobs.CheckRefreshRecovery(i.Email); e != nil {
			return e
		}
	}
	return nil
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
		if !s.cpaConfiguredLocked() || s.cpaMonitor.uncertain || !s.cpa.persistent {
			return c
		}
		c.Adapter, e = remote.NewCPA(s.cpaConfigLocked())
		stamp = []any{t, c.BaseURL, s.cpa.Revision, s.cpa.CredentialRef}
	case "sub2api":
		cfg, saved, ok := s.confirmedSub2Settings()
		c.BaseURL = cfg.BaseURL
		if !ok {
			return c
		}
		opts := monitorUploadOptions(saved)
		if issue := s.inventoryUploadSettingsIssue(cfg, opts); issue != "" {
			return replenish.Connection{Issue: issue}
		}
		c.Adapter, e = remote.NewSub2API(cfg, opts)
		if e == nil {
			c.Sub2APIUpload = &opts
		}
		stamp = []any{t, c.BaseURL, saved.CredentialRef, opts}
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

// Return the monitor's applied connection and options together, including its
// durable key reference. Settings status and inventory dispatch use the same view.
func (s *Server) confirmedSub2Settings() (sub2api.Config, sub2api.MonitorConfig, bool) {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	cfg := s.monitorConfig
	if s.monitor == nil || s.monitorUncertain || !s.monitorKeyPersistent || cfg.APIKey == "" || cfg.BaseURL == "" {
		return cfg, sub2api.MonitorConfig{}, false
	}
	saved := s.monitor.Configuration()
	return cfg, saved, saved.CredentialRef != "" && saved.CredentialRef == s.inventorySub2Ref
}

func monitorUploadOptions(saved sub2api.MonitorConfig) sub2api.UploadOptions {
	if saved.InventoryUploadOptions != nil {
		opts := *saved.InventoryUploadOptions
		opts.GroupIDs = saved.GroupIDs
		return opts
	}
	return sub2api.UploadOptions{GroupIDs: saved.GroupIDs, CodexFingerprintMode: saved.CodexFingerprintMode, OpenAIRequestTimezone: saved.OpenAIRequestTimezone}
}

func (s *Server) sub2SettingsApplied(snapshot settings.Snapshot) bool {
	active, saved, ok := s.confirmedSub2Settings()
	if !ok || snapshot.Revision == 0 {
		return false
	}
	var doc map[string]any
	if json.Unmarshal(snapshot.Config, &doc) != nil {
		return false
	}
	cfg, opts, err := sub2api.ParseUploadSettings(doc)
	return err == nil && uploadSettingsDigest(cfg, opts) == uploadSettingsDigest(active, monitorUploadOptions(saved))
}

type savedUploadBinding struct {
	file   os.FileInfo
	digest [sha256.Size]byte
}

func uploadSettingsDigest(cfg sub2api.Config, options sub2api.UploadOptions) [sha256.Size]byte {
	data, _ := json.Marshal([]any{cfg.BaseURL, cfg.APIKey, options})
	return sha256.Sum256(data)
}

func sameSavedUploadFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// A browser saves its protected document before applying it to the monitor.
// Recheck this binding at admission and before dispatch, including after a
// restart or an atomic settings replacement by another local process.
func (s *Server) inventoryUploadSettingsIssue(active sub2api.Config, options sub2api.UploadOptions) string {
	repo := s.integrationSettings
	if repo == nil {
		return ""
	}
	info, err := repo.FileInfo(settings.Sub2API)
	if errors.Is(err, os.ErrNotExist) {
		return "" // Installations with only the confirmed monitor configuration.
	}
	if err != nil {
		return "upload_settings_unreadable"
	}
	binding := s.inventorySub2Binding.Load()
	if binding == nil || !sameSavedUploadFile(info, binding.file) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		snapshot, err := repo.Load(ctx, settings.Sub2API)
		if err != nil || snapshot.Revision < 1 {
			return "upload_settings_unreadable"
		}
		var doc map[string]any
		if json.Unmarshal(snapshot.Config, &doc) != nil {
			return "upload_settings_unreadable"
		}
		cfg, opts, err := sub2api.ParseUploadSettings(doc)
		if err != nil {
			return "upload_settings_invalid"
		}
		current, err := repo.FileInfo(settings.Sub2API)
		if err != nil || !sameSavedUploadFile(info, current) {
			return "upload_settings_changed"
		}
		binding = &savedUploadBinding{file: current, digest: uploadSettingsDigest(cfg, opts)}
		s.inventorySub2Binding.Store(binding)
	}
	if binding.digest != uploadSettingsDigest(active, options) {
		return "upload_settings_changed"
	}
	return ""
}

func inventoryError(w http.ResponseWriter, e error) {
	status, code, msg := 503, "inventory_unavailable", "库存服务暂不可用，请核对本地存储"
	switch {
	case errors.Is(e, replenish.ErrQuotaBasis):
		status, code, msg = 409, "quota_basis_changed", "额度规则已更新为直接相加，请重新加载控制台后保存策略"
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
	case errors.Is(e, inventory.ErrMaterialMissing):
		code, msg = "material_missing", "受保护的材料文件缺失"
	case errors.Is(e, inventory.ErrDecrypt):
		code, msg = "material_unreadable", "材料解密或读回校验失败"
	case errors.Is(e, inventory.ErrUncertain), errors.Is(e, replenish.ErrStorage):
		code, msg = "commit_unconfirmed", "本地记录未能确认，请读取操作记录核实"
	}
	writeJSON(w, status, map[string]any{"error": msg, "code": code, "uncertain": code == "commit_unconfirmed"})
}
func inventoryPage(r *http.Request) (int, int, bool) {
	parse := func(k string, d int) (int, error) {
		v := r.URL.Query().Get(k)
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
	parts := strings.Split(path, "/")
	ctx := r.Context()
	var result any
	var e error
	q := r.URL.Query()
	switch {
	case path == "imports" && r.Method == http.MethodPost:
		s.importInventory(w, r)
		return
	case len(parts) == 2 && parts[0] == "imports" && r.Method == http.MethodGet:
		result, e = s.inventory.Batch(ctx, parts[1])
	case path == "items" && r.Method == http.MethodGet:
		p, size, ok := inventoryPage(r)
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
		result = page
	case len(parts) == 2 && parts[0] == "items" && r.Method == http.MethodGet:
		item, err := s.inventory.Get(ctx, parts[1])
		if err != nil {
			inventoryError(w, err)
			return
		}
		items := []inventory.Item{item}
		e = s.replenish.AnnotateAutoInspections(ctx, items)
		result = items[0]
	case len(parts) == 3 && parts[0] == "items" && parts[2] == "download" && r.Method == http.MethodGet:
		i, err := s.inventory.Get(ctx, parts[1])
		if err != nil {
			inventoryError(w, err)
			return
		}
		switch i.State {
		case "pending", "paused", "available", "needs_update":
		default:
			inventoryError(w, inventory.ErrConflict)
			return
		}
		m, err := s.inventory.Material(ctx, i.ID, i.Generation)
		if err != nil {
			inventoryError(w, err)
			return
		}
		b, err := m.Export()
		if err != nil {
			inventoryError(w, err)
			return
		}
		checked, err := s.inventory.Get(ctx, i.ID)
		if err != nil || checked.Revision != i.Revision {
			inventoryError(w, inventory.ErrConflict)
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"inventory-source-%s.json\"", i.ID[:12]))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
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
	case path == "runs" && r.Method == http.MethodGet:
		page, size, ok := inventoryPage(r)
		if !ok {
			inventoryError(w, inventory.ErrInvalid)
			return
		}
		rows, total, err := s.replenish.Runs(q.Get("target"), q.Get("operationId"), page, size)
		e = err
		result = map[string]any{"items": rows, "total": total}
	case len(parts) >= 2 && parts[0] == "targets" && (parts[1] == "cpa" || parts[1] == "sub2api"):
		t := parts[1]
		switch {
		case len(parts) == 2 && r.Method == http.MethodGet:
			result, e = s.replenish.Status(t)
		case len(parts) == 3 && parts[2] == "policy" && r.Method == http.MethodPut:
			var p replenish.Policy
			if !decodeJSON(w, r, &p) {
				return
			}
			result, e = s.replenish.Save(ctx, t, p)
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
			case "observe", "preview", "execute", "cleanup-preview", "cleanup":
			default:
				writeError(w, 404, "unknown inventory action")
				return
			}
			var a struct {
				PolicyRevision *int64 `json:"policyRevision"`
				ConfigRevision string `json:"configRevision"`
				OperationID    string `json:"operationId"`
			}
			if !decodeJSON(w, r, &a) {
				return
			}
			if a.PolicyRevision == nil {
				inventoryError(w, inventory.ErrInvalid)
				return
			}
			result, e = s.replenish.Act(ctx, t, parts[2], a.OperationID, *a.PolicyRevision, a.ConfigRevision)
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
	writeJSON(w, 200, result)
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
