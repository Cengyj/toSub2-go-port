package replenish

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
)

type AutomaticTarget struct {
	Target   string `json:"target"`
	Revision int64  `json:"revision"`
}

type storedAutomaticTarget struct {
	Schema int `json:"schema"`
	AutomaticTarget
}

var ErrAutomaticTargetUnreadable = errors.New("自动巡检目标不可读，请检查统一号池配置 pool-monitor.json 或历史 inventory-control-v1/automatic-target.json 的权限，必要时恢复完整备份")
var errAutomaticTargetChanged = fmt.Errorf("%w：自动巡检目标已切换", ErrPaused)

func automaticAction(action string) bool {
	return action == "auto-maintain" || action == "automatic" || action == "auto-cleanup"
}

func (a AutomaticTarget) allows(target string) bool {
	return a.Target == "" || a.Target == target
}

func (a AutomaticTarget) validUnified() bool {
	return a.Revision >= 0 && (validTarget(a.Target) || a.Target == "" && a.Revision == 0)
}

func (s *Service) AutomaticTarget() (AutomaticTarget, error) {
	s.targetMu.Lock()
	defer s.targetMu.Unlock()
	return s.readAutomaticTarget()
}

// Caller holds targetMu. Only a missing selection enables the pre-selection
// behavior of independently enabled policies. A malformed selection stops both.
func (s *Service) readAutomaticTarget() (AutomaticTarget, error) {
	if provider := s.deps.UnifiedTarget; provider != nil {
		selected, handled, err := provider()
		if err != nil {
			return AutomaticTarget{}, errors.Join(ErrAutomaticTargetUnreadable, err)
		}
		if handled {
			if !selected.validUnified() {
				return AutomaticTarget{}, ErrAutomaticTargetUnreadable
			}
			return selected, nil
		}
	}
	return s.readLegacyAutomaticTarget()
}

// Caller holds targetMu and has already established the legacy authority.
func (s *Service) readLegacyAutomaticTarget() (AutomaticTarget, error) {
	var stored storedAutomaticTarget
	info, err := readWithInfo(s.path("", "automatic-target"), &stored)
	if errors.Is(err, os.ErrNotExist) {
		return AutomaticTarget{}, nil
	}
	if err != nil || stored.Schema != 1 || !validTarget(stored.Target) || stored.Revision < 1 {
		return AutomaticTarget{}, ErrAutomaticTargetUnreadable
	}
	// A replacement can be visible before its writer confirmed directory
	// sync. Confirm each new inode once, including after a process restart.
	if s.confirmedTargetFile == nil || !os.SameFile(info, s.confirmedTargetFile) {
		if err := privatefile.SyncDirectory(s.root); err != nil {
			return AutomaticTarget{}, ErrStorage
		}
		s.confirmedTargetFile = info
	}
	return stored.AutomaticTarget, nil
}

func (s *Service) SelectAutomaticTarget(ctx context.Context, target string, revision int64) (AutomaticTarget, error) {
	if !validTarget(target) || revision < 0 {
		return AutomaticTarget{}, ErrPolicy
	}
	lease, err := maintenance.AcquireTask(s.dataRoot)
	if err != nil {
		return AutomaticTarget{}, ErrPaused
	}
	defer lease()
	unlock, err := s.waitForLock(ctx, "", "automatic-target")
	if err != nil {
		return AutomaticTarget{}, err
	}
	defer unlock()
	if s.isPaused() {
		return AutomaticTarget{}, ErrPaused
	}
	selection, err := s.saveAutomaticTarget(ctx, target, revision)
	if err != nil {
		return AutomaticTarget{}, err
	}
	// Publishing first stops the old round at its next admission check. A
	// successful PUT also waits out any write already past the transport
	// fence and its local receipt, even for a worker in another process.
	old := "sub2api"
	if target == "sub2api" {
		old = "cpa"
	}
	drained, err := s.waitForLock(ctx, old, "automatic-run")
	if err != nil {
		return selection, ErrStorage
	}
	defer drained()
	return selection, nil
}

func (s *Service) saveAutomaticTarget(ctx context.Context, target string, revision int64) (AutomaticTarget, error) {
	s.targetMu.Lock()
	defer s.targetMu.Unlock()
	if provider := s.deps.UnifiedTarget; provider != nil {
		_, handled, err := provider()
		if err != nil {
			return AutomaticTarget{}, errors.Join(ErrAutomaticTargetUnreadable, err)
		}
		if handled {
			return AutomaticTarget{}, ErrUnifiedControl
		}
	}
	prior, err := s.readAutomaticTarget()
	if err != nil {
		return AutomaticTarget{}, err
	}
	if prior.Target == target {
		return prior, nil
	}
	if prior.Revision != revision || revision == math.MaxInt64 {
		return AutomaticTarget{}, ErrRevision
	}
	next := AutomaticTarget{Target: target, Revision: revision + 1}
	err = commit(ctx, s.path("", "automatic-target"), storedAutomaticTarget{1, next})
	if err != nil && !errors.Is(err, ErrStorage) {
		return AutomaticTarget{}, err
	}
	for _, cancel := range s.automaticReads {
		cancel()
	}
	if err != nil {
		return AutomaticTarget{}, err
	}
	saved, err := s.readAutomaticTarget()
	if err != nil || saved != next {
		return AutomaticTarget{}, ErrStorage
	}
	return saved, nil
}

func (s *Service) waitForLock(ctx context.Context, target, kind string) (func() error, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		release, err := s.lock(target, kind)
		if !errors.Is(err, ErrBusy) {
			return release, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (a AutomaticTarget) check(r *Run) error {
	if !a.allows(r.Target) || a.Revision != r.AutomaticTargetRevision {
		return errAutomaticTargetChanged
	}
	return nil
}

// Each automatic round has a cancelable context for observation, preflight and
// probes. Local commits, refresh responses and accepted mutations use the round's
// original deadline. Manual operations use their original context throughout.
type automaticReadKey struct{}

func inspectionContext(ctx context.Context) context.Context {
	if readCtx, ok := ctx.Value(automaticReadKey{}).(context.Context); ok {
		return readCtx
	}
	return ctx
}

func (s *Service) beginAutomaticRound(ctx context.Context, target string) (context.Context, AutomaticTarget, func(), error) {
	s.targetMu.Lock()
	defer s.targetMu.Unlock()
	selected, err := s.readAutomaticTarget()
	if err != nil {
		return nil, AutomaticTarget{}, nil, err
	}
	if !selected.allows(target) {
		return nil, AutomaticTarget{}, nil, errAutomaticTargetChanged
	}
	readCtx, cancel := context.WithCancelCause(ctx)
	s.automaticReads[target] = func() { cancel(errAutomaticTargetChanged) }
	reads := remote.WithDeliveryContext(readCtx, ctx)
	return context.WithValue(ctx, automaticReadKey{}, reads), selected, func() {
		s.targetMu.Lock()
		delete(s.automaticReads, target)
		s.targetMu.Unlock()
		cancel(nil)
	}, nil
}

func preflightError(ctx context.Context, err error) error {
	// Adapters can translate a canceled list read into an incomplete preflight.
	// Only a definitely unsent request may take the target-switch outcome.
	if errors.Is(err, remote.ErrUnsent) && (errors.Is(err, context.Canceled) || errors.Is(err, remote.ErrIncomplete)) &&
		errors.Is(context.Cause(ctx), errAutomaticTargetChanged) {
		return errors.Join(remote.ErrUnsent, errAutomaticTargetChanged)
	}
	return err
}
