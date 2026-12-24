package jobs

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrAutomaticAdmissionBusy denotes a temporary, unsent admission conflict,
// such as the unified policy writer holding its exclusive operation lease.
// Unlike a policy veto, this must not discard an otherwise valid queued job.
var ErrAutomaticAdmissionBusy = errors.New("自动任务准入正在切换，请等待当前提交结束")

// A policy veto is an admission outcome, not merely a request to recheck the
// policy. Another publication may enable the policy before run classifies the
// attempt, but this attempt still has not acquired an operation lease.
var errAutomaticAdmissionDenied = errors.New("自动任务准入被已保存策略拒绝")

// PauseAutomaticRepairs protects a short policy publication. It prevents new
// automatic attempts, including attempts selected just before the pause, from
// interpreting intermediate policy as a permanent veto. Manual work and
// runners that already hold their operation lease are unaffected. The caller
// restores or publishes the final policy before releasing its pause.
func (m *Manager) PauseAutomaticRepairs() func() {
	m.mu.Lock()
	if m.autoRepairPauses == 0 {
		m.autoRepairResume = make(chan struct{})
	}
	m.autoRepairPauses++
	m.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			m.mu.Lock()
			m.autoRepairPauses--
			if m.autoRepairPauses == 0 {
				close(m.autoRepairResume)
				m.autoRepairResume = nil
			}
			m.mu.Unlock()
			m.wakeScheduler()
		})
	}
}

func (m *Manager) acquireAutomaticRepairGuard(ctx context.Context, job *Job) (func(), error) {
	target := "sub2api"
	if isCPAAutomaticRepair(job) {
		target = "cpa"
	}
	var retry *time.Timer
	retryDelay := 25 * time.Millisecond
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.mu.Lock()
		resume, guard := m.autoRepairResume, m.autoRepairGuard
		// A completed switch may already forbid this queued intent. Let run
		// use the normal skip classification without waiting for another
		// engine's long operation lease. During publication, only wait.
		forbidden := resume == nil && m.autoRepairSkipReasonLocked(m.jobs[job.ID]) != ""
		m.mu.Unlock()
		if resume != nil {
			select {
			case <-resume:
				retryDelay = 25 * time.Millisecond
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if forbidden {
			return nil, errAutomaticAdmissionDenied
		}
		if guard == nil {
			return nil, nil
		}
		// Disk checks and cross-process leases must never run under m.mu.
		release, err := guard(ctx, target)
		if !errors.Is(err, ErrAutomaticAdmissionBusy) {
			return release, err
		}
		if release != nil {
			release()
		}
		if retry == nil {
			retry = time.NewTimer(retryDelay)
		} else {
			retry.Reset(retryDelay)
		}
		// A peer may hold the lease for a long round. Bound retry I/O while
		// keeping local publication wakeups immediate through the channel.
		retryDelay = min(2*retryDelay, 250*time.Millisecond)
		select {
		case <-retry.C:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}
