package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"tosub2-go-port/internal/jobs"
)

// Import commits each row independently. A later failure must keep the receipt
// for earlier commits visible; these counts never imply authorization started.
type batchImportResult struct {
	OK          bool                 `json:"ok"`
	Outcome     string               `json:"outcome"`
	Selected    int                  `json:"selected"`
	Completed   int                  `json:"completed"`
	Created     int                  `json:"created"`
	Updated     int                  `json:"updated"`
	Failed      int                  `json:"failed"`
	Unknown     int                  `json:"unknown"`
	Unprocessed int                  `json:"unprocessed"`
	Uncertain   bool                 `json:"uncertain"`
	StoppedAt   int                  `json:"stoppedAt,omitempty"`
	Jobs        []map[string]any     `json:"jobs"`
	Error       string               `json:"error,omitempty"`
	Warnings    []batchImportWarning `json:"warnings,omitempty"`
}

type batchImportWarning struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

func writeBatchImportResult(w http.ResponseWriter, selected, created, updated int, imported []map[string]any, err error) {
	result := batchImportResult{OK: err == nil, Outcome: "completed", Selected: selected, Completed: len(imported), Created: created, Updated: updated, Jobs: imported}
	for _, job := range imported {
		if warning, _ := job["credentialWarning"].(string); warning != "" {
			id, _ := job["id"].(string)
			result.Warnings = append(result.Warnings, batchImportWarning{ID: id, Message: warning})
		}
	}
	status := http.StatusCreated
	if err != nil {
		status = http.StatusConflict
		result.StoppedAt = result.Completed + 1
		result.Unprocessed = selected - result.StoppedAt
		result.Failed = 1
		result.Outcome = "failed"
		reason := "导入失败，请检查账号标识、凭据或存储后重试"
		switch {
		case errors.Is(err, jobs.ErrAdmissionUncertain):
			result.Failed, result.Unknown, result.Uncertain = 0, 1, true
			result.Outcome = "unknown"
			reason = "保存结果待核实，可能已写入磁盘；请先核对账号与存储状态，避免直接重试"
		case errors.Is(err, jobs.ErrAdmissionPersistence):
			reason = "保存失败，请检查数据目录后重试"
		case errors.Is(err, jobs.ErrTOTPRecoveryPending), errors.Is(err, jobs.ErrTOTPRecoveryRequired):
			reason = "2FA 尚未完成；有有效激活证据时请完成本地保存，其他情况需人工处理"
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			reason = "导入已中断，请核对已保存账号后重试"
		}
		if result.Completed > 0 {
			result.Outcome = "partial"
		}
		result.Error = fmt.Sprintf("已保存 %d 条（新增 %d 条，更新 %d 条）；第 %d 条%s；尚未处理 %d 条", result.Completed, created, updated, result.StoppedAt, reason, result.Unprocessed)
		if len(result.Warnings) > 0 {
			result.Error += fmt.Sprintf("；其中 %d 条存在凭据存储提醒，账号记录已保存不代表私有资料已可靠保存", len(result.Warnings))
		}
	}
	writeJSON(w, status, result)
}

type batchSubmissionFailure struct {
	ID        string `json:"id"`
	Error     string `json:"error"`
	Uncertain bool   `json:"uncertain,omitempty"`
}

// These counts describe submission, never completion of authorization or 2FA.
type batchSubmissionResult struct {
	OK        bool                     `json:"ok"`
	Outcome   string                   `json:"outcome"`
	Selected  int                      `json:"selected"`
	Queued    int                      `json:"queued"`
	Started   int                      `json:"started"` // Retained for existing console clients.
	Skipped   int                      `json:"skipped"`
	Failed    int                      `json:"failed"`
	Unknown   int                      `json:"unknown"`
	Uncertain bool                     `json:"uncertain"`
	Deleted   int                      `json:"deleted"` // Historical non-delete response alias.
	Jobs      []map[string]any         `json:"jobs"`
	Failures  []batchSubmissionFailure `json:"failures"`
	Error     string                   `json:"error,omitempty"`
}

func batchSubmissionMessage(err error) string {
	switch {
	case errors.Is(err, jobs.ErrAccountActionChanged):
		return jobs.ErrAccountActionChanged.Error()
	case errors.Is(err, jobs.ErrAdmissionUncertain):
		return "本地保存结果待核实；当前进程未启动新操作，重启也不会自动执行旧排队，请先核实记录，避免重复提交"
	case errors.Is(err, jobs.ErrTOTPRecoveryPending), errors.Is(err, jobs.ErrTOTPRecoveryRequired):
		return "2FA 尚未完成；有有效激活证据时请完成本地保存，其他情况需人工处理"
	case errors.Is(err, context.Canceled):
		return "请求已取消，任务未提交"
	case errors.Is(err, context.DeadlineExceeded):
		return "提交等待超时，请刷新账号状态后重试"
	default:
		// Storage errors can contain private paths or values. Do not expose
		// arbitrary backend error text through the bulk response.
		return "任务提交失败，请刷新账号状态并检查凭据或存储后重试"
	}
}

func writeBatchSubmissionResult(w http.ResponseWriter, selected, skipped int, queued []map[string]any, failures []batchSubmissionFailure) {
	result := batchSubmissionResult{OK: len(failures) == 0 && len(queued) > 0, Outcome: "queued", Selected: selected, Queued: len(queued), Started: len(queued), Skipped: skipped, Failed: len(failures), Deleted: len(queued), Jobs: queued, Failures: failures}
	for _, failure := range failures {
		if failure.Uncertain {
			result.Unknown++
			result.Failed--
		}
	}
	result.Uncertain = result.Unknown > 0
	status := http.StatusOK
	if len(failures) > 0 {
		result.Outcome = "partial"
	}
	if len(queued) == 0 {
		status = http.StatusConflict
		result.Outcome, result.Error = "skipped", "选中的任务当前均无法执行该操作"
		if len(failures) > 0 {
			result.Outcome, result.Error = "failed", "未能提交所选任务，请查看失败项并刷新状态后重试"
		}
		if result.Uncertain {
			result.Outcome, result.Error = "unknown", "部分任务提交结果待核实，请先检查任务状态，避免重复提交"
		}
	}
	writeJSON(w, status, result)
}
