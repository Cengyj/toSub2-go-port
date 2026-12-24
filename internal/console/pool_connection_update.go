package console

import (
	"context"
	"errors"
	"net/http"
	"sync"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/replenish"
)

const poolStorageRefusal = "号池任务记录或存储无法核实，本次未更改配置。请检查本地存储并重新读取巡检状态。"

// A failed journal read cannot be resolved by waiting for a worker to exit.
func poolUpdateBusy(err error) bool {
	return errors.Is(err, accountlock.ErrBusy) || errors.Is(err, errPoolMonitorBusy) ||
		errors.Is(err, errPoolPipelineBusy) || errors.Is(err, replenish.ErrBusy)
}

// No connection writer was admitted. Each refusal preserves the draft and
// the original revision, but the recovery action depends on the cause.
func poolConnectionRefusal(err error) (int, map[string]any) {
	if errors.Is(err, maintenance.ErrPaused) {
		return http.StatusServiceUnavailable, map[string]any{"code": "MAINTENANCE_ACTIVE", "outcome": "not_accepted", "uncertain": false, "error": maintenance.ErrPaused.Error()}
	}
	if !poolUpdateBusy(err) {
		return http.StatusServiceUnavailable, map[string]any{"code": "SETTINGS_UNAVAILABLE", "outcome": "failed", "uncertain": false, "error": poolStorageRefusal}
	}
	return http.StatusConflict, map[string]any{
		"code": "SETTINGS_BUSY", "outcome": "failed", "uncertain": false,
		"error": "号池操作正在执行或尚未结案，原服务配置未改变，请在操作结束后重试。",
	}
}

// Service connection updates share the same publication fence as policy
// saves. A process-local mutex alone cannot protect a peer's admitted job.
// The returned closure also holds poolMonitorMu, matching policy writers.
func (s *Server) holdPoolConnectionUpdate(ctx context.Context) (func(), error) {
	if s.poolMonitorGate.Load() == nil {
		return func() {}, nil
	}
	releaseWriter, err := s.holdPoolConnectionWriter()
	if err != nil {
		return nil, err
	}
	s.poolMonitorMu.Lock()
	releaseBase := func() { s.poolMonitorMu.Unlock(); releaseWriter() }
	if s.poolMonitorChecking {
		releaseBase()
		return nil, errPoolMonitorBusy
	}
	if err := s.poolPipelineSaveBarrier(ctx); err != nil {
		releaseBase()
		return nil, err
	}
	if s.replenish == nil {
		releaseBase()
		return nil, errMonitorInterlock
	}
	control, err := s.replenish.TryHoldControlUpdate(ctx)
	if err != nil {
		releaseBase()
		return nil, err
	}
	return sync.OnceFunc(func() { control(); releaseBase() }), nil
}

// A plaintext monitor migration happens before local controllers exist.
// It still must respect maintenance and every peer's admission lease.
func (s *Server) holdPoolConnectionWriter() (func(), error) {
	identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
	if err != nil {
		return nil, errMonitorInterlock
	}
	task, err := maintenance.AcquireTask(s.cfg.OutputRoot)
	if err != nil {
		return nil, err
	}
	lease, err := accountlock.Acquire("https://pool-monitor-interlock.invalid", identity)
	if err != nil {
		_ = task()
		return nil, err
	}
	return func() { _ = lease(); _ = task() }, nil
}
