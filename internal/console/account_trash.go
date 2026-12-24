package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/recyclebin"
)

func (s *Server) initializeRecycleBin() {
	s.trashActionGate = make(chan struct{}, 1)
	// Install resource hooks even if policy storage is unavailable. A damaged
	// settings file must never make a lower-level deletion skip private data.
	s.jobs.SetTrashPauseHook(func(ctx context.Context, selected []*jobs.Job) error {
		if err := s.pauseTrashQuality(ctx, selected); err != nil {
			return err
		}
		return s.pauseTrashSMS(ctx, selected)
	})
	s.jobs.SetTrashPurgeHook(func(ctx context.Context, entry *jobs.TrashEntry) error {
		if s.insights == nil {
			return jobs.ErrTrashInsightCleanup
		}
		ids := make([]string, 0, len(entry.Jobs))
		for _, j := range entry.Jobs {
			ids = append(ids, j.ID)
		}
		if err := s.insights.PurgeAccountIDs(ctx, ids); err != nil {
			if errors.Is(err, accountinsight.ErrCacheBusy) {
				return jobs.TrashCleanupFailure(jobs.ErrTrashBusy, err)
			}
			return jobs.TrashCleanupFailure(jobs.ErrTrashInsightCleanup, err)
		}
		if s.quality == nil || s.quality.Service == nil {
			return jobs.ErrTrashQualityCleanup
		}
		if err := s.quality.Service.PurgeAccountIDs(ctx, ids); err != nil {
			if errors.Is(err, accountquality.ErrCacheBusy) {
				return jobs.TrashCleanupFailure(jobs.ErrTrashBusy, err)
			}
			return jobs.TrashCleanupFailure(jobs.ErrTrashQualityCleanup, err)
		}
		if err := s.purgeTrashSMS(ctx, entry); err != nil {
			if errors.Is(err, errSMSTrashBusy) {
				return jobs.TrashCleanupFailure(jobs.ErrTrashBusy, err)
			}
			return jobs.TrashCleanupFailure(jobs.ErrTrashSMSCleanup, err)
		}
		return nil
	})
	service, err := recyclebin.New(s.cfg.OutputRoot, s.jobs)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("recycle bin storage unavailable; deletion disabled")
		}
		return
	}
	s.recycleBin = service
}

// The manager holds the same-email deletion fence while invoking this hook,
// without holding its mutex. Cancel every retained ID before moving anything,
// and keep ownership until an in-flight probe has actually returned. HTTP
// admission is separately fenced by trashActionGate throughout the move.
func (s *Server) pauseTrashQuality(parent context.Context, selected []*jobs.Job) error {
	if s.quality == nil || s.quality.Service == nil || len(selected) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	ids := make([]string, 0, len(selected))
	for _, job := range selected {
		ids = append(ids, job.ID)
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		for start := 0; start < len(ids); start += 1000 {
			end := min(start+1000, len(ids))
			if _, err := s.quality.Service.Cancel(ctx, ids[start:end]); err != nil {
				return errors.Join(errors.New("模型检测尚未退出，账号未移入回收站"), err)
			}
		}
		snapshots, _ := s.quality.Service.Snapshots(ids)
		busy := false
		for _, snapshot := range snapshots {
			if snapshot.State == "active" || snapshot.State == "queued" {
				busy = true
				break
			}
		}
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(errors.New("模型检测尚未退出，账号未移入回收站"), ctx.Err())
		case <-ticker.C:
		}
	}
}
func (s *Server) StartRecycleBin(ctx context.Context) {
	if s.recycleBin != nil {
		s.recycleBin.Start(ctx)
	}
}

// Only omission selects the legacy ID-only contract. In particular, null
// must not silently discard the identity check on a destructive request.
type trashAccountIdentities []jobs.TrashAccountIdentity

func (accounts *trashAccountIdentities) UnmarshalJSON(data []byte) error {
	var rows []accountIdentityRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		return err
	}
	if len(rows) == 0 || len(rows) > 1000 {
		return errors.New("账号确认范围无效")
	}
	*accounts = make(trashAccountIdentities, len(rows))
	for i, row := range rows {
		if row.CreatedAt == nil {
			return errors.New("缺少账号创建时间")
		}
		(*accounts)[i] = jobs.TrashAccountIdentity{ID: row.ID, Email: row.Email, CreatedAt: *row.CreatedAt}
	}
	return nil
}

type trashActionRequest struct {
	IDs              []string               `json:"ids"`
	Accounts         trashAccountIdentities `json:"accounts"`
	ConfirmPermanent bool                   `json:"confirmPermanent"`
}

func (req *trashActionRequest) UnmarshalJSON(data []byte) error {
	type plain trashActionRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode((*plain)(req))
}

func (s *Server) accountTrashAPI(w http.ResponseWriter, r *http.Request) {
	if s.recycleBin == nil {
		writeError(w, http.StatusServiceUnavailable, "回收站存储不可用，删除已暂停；请检查本地存储后重启")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/account-trash")
	switch {
	case path == "" && r.Method == http.MethodGet:
		policy := s.recycleBin.Settings()
		entries := []map[string]any{}
		for _, entry := range s.jobs.ListTrash() {
			history := []map[string]any{}
			for _, j := range entry.Jobs {
				history = append(history, map[string]any{
					"id": j.ID, "status": j.Status, "operation": j.Operation, "operationStatus": j.OperationStatus,
					"lastOperationType": j.LastOperationType, "lastOperationAt": j.LastOperationAt,
					"createdAt": j.CreatedAt, "updatedAt": j.UpdatedAt, "hasLogs": len(j.Logs)+len(j.LogEntries) > 0,
				})
			}
			dto := map[string]any{"id": entry.ID, "email": entry.Email, "deletedAt": entry.DeletedAt, "state": entry.State, "recordCount": len(history), "jobs": history, "canRestore": entry.State == jobs.TrashStateTrashed}
			if entry.PurgeStartedAt != nil {
				dto["purgeStartedAt"] = entry.PurgeStartedAt
			}
			if entry.LastError != "" {
				dto["lastError"] = entry.LastError
			}
			if at := recyclebin.ExpiresAt(entry, policy.RetentionDays); at != nil {
				dto["expiresAt"] = at
			}
			entries = append(entries, dto)
		}
		writeJSON(w, 200, map[string]any{"entries": entries, "settings": policy, "status": s.recycleBin.Status()})
	case path == "/settings" && r.Method == http.MethodGet:
		writeJSON(w, 200, s.recycleBin.Settings())
	case path == "/settings" && r.Method == http.MethodPut:
		var req recyclebin.Settings
		if !decodeSettingsReplacement(w, r, &req) {
			return
		}
		value, err := s.recycleBin.Update(r.Context(), req)
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, recyclebin.ErrConflict) {
				code = http.StatusConflict
			}
			if errors.Is(err, recyclebin.ErrClosed) || errors.Is(err, recyclebin.ErrPersistence) || errors.Is(err, recyclebin.ErrUncertain) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				code = http.StatusServiceUnavailable
			}
			out := map[string]any{"settings": value, "error": err.Error(), "outcome": "failed"}
			if errors.Is(err, recyclebin.ErrUncertain) {
				out["uncertain"] = true
				out["outcome"] = "unknown"
			}
			writeJSON(w, code, out)
			return
		}
		writeJSON(w, 200, value)
	case (path == "/move" || path == "/restore" || path == "/purge") && r.Method == http.MethodPost:
		var req trashActionRequest
		if !decodeJSON(w, r, &req) {
			return
		}
		if len(req.IDs) == 0 || len(req.IDs) > 1000 {
			writeError(w, 400, "请选择 1–1000 个账号")
			return
		}
		if req.Accounts != nil {
			if path != "/move" {
				writeError(w, 400, "恢复或彻底删除须使用回收记录编号")
				return
			}
			s.moveAccountsToTrashChecked(w, r, req.IDs, req.Accounts)
			return
		}
		seen := map[string]bool{}
		ids := make([]string, 0, len(req.IDs))
		for _, id := range req.IDs {
			if strings.TrimSpace(id) == "" {
				writeError(w, 400, "账号标识不能为空")
				return
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if path == "/move" {
			s.moveAccountsToTrash(w, r, ids)
			return
		}
		if path == "/purge" && !req.ConfirmPermanent {
			writeError(w, 400, "彻底删除必须明确确认，无法撤销")
			return
		}
		key := "restored"
		var result jobs.TrashActionResult
		var err error
		if !s.runTrashAction(w, r, func(ctx context.Context) {
			if path == "/restore" {
				result, err = s.jobs.RestoreTrashWithResult(ctx, ids)
				if len(result.AffectedIDs) > 0 {
					s.resumeTrashSMS(result.AffectedIDs)
				}
			} else {
				key = "purged"
				result, err = s.jobs.PurgeTrashWithResult(ctx, ids)
			}
		}) {
			return
		}
		if err == jobs.ErrTrashNotFound {
			writeError(w, 404, "回收记录已变化，请刷新后核对")
			return
		}
		s.writeTrashOutcome(w, key, result.Count, result.AffectedIDs, err, result.PurgePending)
	case strings.HasSuffix(path, "/logs") && r.Method == http.MethodGet:
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/logs")
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["jobId"]) != 1 || len(query["before"]) > 1 {
			writeError(w, http.StatusBadRequest, "请选择一条回收历史和一个日志分页位置")
			return
		}
		entry, ok := s.jobs.GetTrash(id)
		if !ok {
			writeError(w, 404, "回收记录不存在")
			return
		}
		jobID := query.Get("jobId")
		for _, j := range entry.Jobs {
			if j.ID == jobID {
				s.sendRetainedLogs(w, r, j, id, query.Get("before"))
				return
			}
		}
		writeError(w, 404, "历史记录不属于该回收账号")
	default:
		writeError(w, 404, "unknown recycle bin route")
	}
}

func (s *Server) moveAccountsToTrash(w http.ResponseWriter, r *http.Request, ids []string) {
	s.moveAccountsToTrashChecked(w, r, ids, nil)
}

func (s *Server) moveAccountsToTrashChecked(w http.ResponseWriter, r *http.Request, ids []string, accounts trashAccountIdentities) {
	if s.recycleBin == nil {
		writeError(w, 503, "回收站存储不可用，未删除任何账号")
		return
	}
	var move jobs.TrashMoveResult
	var affected []string
	var err error
	if !s.runTrashAction(w, r, func(ctx context.Context) {
		if accounts == nil {
			// Keep the historical missing-ID response for ID-only clients.
			for _, id := range ids {
				if _, ok := s.jobs.Get(id); !ok {
					err = jobs.ErrTrashNotFound
					return
				}
			}
		}
		move, err = s.jobs.TrashAccountsChecked(ctx, ids, accounts)
		// Only the manager knows which histories passed the pause hook. Release
		// their SMS gates after the attempt, including post-pause failures.
		if len(move.TargetIDs) > 0 {
			defer s.resumeTrashSMS(move.TargetIDs)
		}
		if move.Moved > 0 {
			affected = move.TargetIDs
			if s.insights != nil {
				for _, id := range affected {
					s.insights.Cancel(id)
				}
			}
		}
	}) {
		return
	}
	if err == jobs.ErrTrashNotFound {
		writeError(w, 404, "账号状态已变化，请刷新后核对")
		return
	}
	s.writeTrashOutcome(w, "moved", move.Moved, affected, err)
}

// Serialize only explicit console recycle actions and SMS fence release.
// The operation captures its own result before a slow response can block
// admission. Background cleanup retains the jobs-level account gate.
func (s *Server) runTrashAction(w http.ResponseWriter, r *http.Request, operation func(context.Context)) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	select {
	case s.trashActionGate <- struct{}{}:
		if ctx.Err() == nil {
			defer func() { <-s.trashActionGate }()
			operation(ctx)
			return true
		}
		<-s.trashActionGate
	case <-ctx.Done():
	}
	writeJSON(w, 503, map[string]any{"outcome": "failed", "error": "等待回收站操作结束超时，本次请求尚未执行"})
	return false
}

func (s *Server) writeTrashOutcome(w http.ResponseWriter, key string, count int, ids []string, err error, pending ...bool) {
	if ids == nil {
		ids = []string{}
	}
	sort.Strings(ids)
	out := map[string]any{key: count, "affectedIds": ids, "outcome": "completed"}
	// Keep the old delete-batch receipt usable by already-open console pages.
	if key == "moved" {
		out["deleted"] = count
	}
	if err == nil {
		writeJSON(w, 200, out)
		return
	}
	code := http.StatusConflict
	out["outcome"] = "failed"
	if count > 0 || len(ids) > 0 {
		out["outcome"] = "partial"
	}
	message := "回收站操作未完成，数据仍有保留；请刷新核对状态后处理"
	// A selection can include both an earlier tombstone and a restorable
	// group whose lease was refused before this request could commit.
	const pendingHint = "仅已开始永久清理的记录不可恢复，请按列表逐项核对"
	if key == "purged" && len(pending) > 0 && pending[0] {
		out["outcome"] = "partial"
		out["purgePending"] = true
		message = "所选记录中有清理未完成项。" + pendingHint
	}
	switch {
	case errors.Is(err, jobs.ErrCancellationPersistence):
		code = 503
		out["outcome"] = "unknown"
		out["uncertain"] = true
		message = jobs.ErrCancellationPersistence.Error()
	case errors.Is(err, jobs.ErrTrashUncertain):
		code = 503
		out["outcome"] = "unknown"
		out["uncertain"] = true
		message = jobs.ErrTrashUncertain.Error()
	case errors.Is(err, jobs.ErrTrashPersistence):
		code = 503
		message = jobs.ErrTrashPersistence.Error()
	case errors.Is(err, jobs.ErrTrashPurging):
		message = jobs.ErrTrashPurging.Error()
	case errors.Is(err, jobs.ErrTrashAccountScope):
		code = http.StatusBadRequest
		message = jobs.ErrTrashAccountScope.Error()
	case errors.Is(err, jobs.ErrTrashAccountChanged):
		message = jobs.ErrTrashAccountChanged.Error()
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		code = 503
		out["outcome"] = "unknown"
		message = "操作响应已中断，请刷新核对；不要自动重复提交"
	default:
		if stage := jobs.TrashCleanupStage(err); stage != nil {
			message = stage.Error()
			if out["purgePending"] == true {
				message += "。" + pendingHint
			}
		}
	}
	out["error"] = message
	writeJSON(w, code, out)
}

func (s *Server) sendRetainedLogs(w http.ResponseWriter, r *http.Request, j *jobs.Job, archiveID, before string) {
	w.Header().Set("Cache-Control", "no-store")
	const changed = "日志所属账号或回收记录已变化，请刷新列表后重新打开"
	recordVersion := ""
	if archiveID == "" {
		recordVersion = j.AccountRecordVersion()
	}
	if versions := r.Header.Values("X-Account-Record-Version"); len(versions) != 0 {
		if archiveID != "" || len(versions) != 1 || !validAccountRevision(versions[0]) {
			writeError(w, http.StatusBadRequest, "日志所属账号版本无效")
			return
		}
		if versions[0] != recordVersion {
			writeError(w, http.StatusConflict, changed)
			return
		}
	}
	read := s.jobs.ReadLogPage
	if archiveID != "" {
		read = s.jobs.ReadTrashLogPage
	}
	page, err := read(r.Context(), j, before)
	// Ownership may change during unlocked archive I/O. Recheck the exact
	// record (and original group), allowing live progress on the same job.
	var matches bool
	if archiveID != "" {
		matches = s.jobs.MatchesTrashJob(archiveID, j)
	} else if current, found := s.jobs.QueryAccount(j.ID); found {
		matches = j.MatchesAccountIdentity(current.ID, current.Email, current.CreatedAt)
	}
	if !matches {
		writeError(w, http.StatusConflict, changed)
		return
	}
	if err != nil {
		writeError(w, 503, "完整日志暂不可读取，历史文件仍保留；请检查本地存储后重试")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		jobs.LogPage
		AccountRecordVersion string `json:"accountRecordVersion,omitempty"`
		ArchiveID            string `json:"archiveId,omitempty"`
	}{LogPage: page, AccountRecordVersion: recordVersion, ArchiveID: archiveID})
}
