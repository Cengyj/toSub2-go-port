package console

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
)

// poolPipeline is the only automatic pool coordinator. Its leader lease is
// short-lived; durable phase and child intents retain ownership while waiting
// for login input, worker cleanup or an uncertain remote receipt.
type poolPipeline struct {
	root, dataRoot, identity string
	deps                     poolPipelineDependencies
	mu                       sync.Mutex
	history                  poolHistoryCache
	knownOwner               poolMaintenanceOwner
	// Only the leader accesses this observation. Restart, adoption or a
	// different cycle loses it and leaves every skipped ID protected.
	absenceCycle     string
	absence          *inventoryremote.Sub2AbsenceGuard
	journalSeen      atomic.Bool
	manualPending    atomic.Bool
	schedulePending  atomic.Pointer[poolMaintenanceOwner]
	journalProof     os.FileInfo
	syncJournal      func(string) error
	status           poolPipelineStatus
	selectedTarget   string
	active           int
	started, closed  bool
	schedulerContext context.Context
	schedulerCancel  context.CancelFunc
	schedulerDone    chan struct{}
	life             context.Context
	stop             context.CancelFunc
	wake             chan struct{}
	drained          chan struct{}
	now              func() time.Time
	persist          func(context.Context, string, []byte) error
}

func newPoolPipeline(root string, deps poolPipelineDependencies) (*poolPipeline, error) {
	if root == "" || deps.Configuration == nil || deps.Guard == nil || deps.PlanRepairs == nil || deps.DispatchRepair == nil ||
		deps.ChildState == nil || deps.Schedule == nil || deps.StartMaintenance == nil || deps.ResumeMaintenance == nil {
		return nil, errPoolPipelineStorage
	}
	identity, err := accountlock.DirectoryIdentity(root)
	if err != nil {
		return nil, errPoolPipelineStorage
	}
	p := &poolPipeline{dataRoot: root, root: filepath.Join(root, "pool-pipeline-v1"), identity: identity, deps: deps, now: time.Now, persist: privatefile.Write, syncJournal: privatefile.SyncDirectory, wake: make(chan struct{}, 1)}
	if privatefile.EnsureDir(p.root) != nil || privatefile.EnsureDir(filepath.Join(p.root, "cycles")) != nil {
		return nil, errPoolPipelineStorage
	}
	p.life, p.stop = context.WithCancel(context.Background())
	document, err := p.readDocument(context.Background())
	if err == nil && !p.journalSeen.Load() {
		// A missing journal on first use is expected. Existing archives
		// prove there was a journal, even after a process restart.
		if names, listErr := p.historyNames(); listErr != nil || len(names) != 0 {
			p.journalSeen.Store(true)
			err = errPoolPipelineStorage
		}
	}
	p.publish(document, err)
	// A malformed journal pauses automation but does not remove the visible
	// component or discard the operator's existing settings.
	return p, nil
}

func (p *poolPipeline) leader() (func() error, error) {
	release, err := accountlock.Acquire("https://pool-pipeline-leader.invalid", p.identity)
	if errors.Is(err, accountlock.ErrBusy) {
		return nil, errPoolPipelineBusy
	}
	if err != nil {
		return nil, errPoolPipelineStorage
	}
	return release, nil
}

func (p *poolPipeline) Start(parent context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	for parent.Err() == nil {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return
		}
		if p.started {
			// StartMonitor and StartInventory share this owner. A second
			// live parent cannot replace it; a canceled owner must finish
			// all cleanup before a replacement can acquire the single loop.
			if p.schedulerContext.Err() == nil {
				p.mu.Unlock()
				return
			}
			done := p.schedulerDone
			p.mu.Unlock()
			select {
			case <-done:
				continue
			case <-parent.Done():
				return
			}
		}
		ctx, cancel := context.WithCancel(parent)
		done := make(chan struct{})
		p.started, p.schedulerContext, p.schedulerCancel, p.schedulerDone = true, ctx, cancel, done
		// The initial pass reads the latest settings. Only already-queued
		// wakeups are stale; wakeups received during that pass stay pending.
		select {
		case <-p.wake:
		default:
		}
		p.mu.Unlock()
		go p.schedule(ctx, cancel, done)
		return
	}
}

func (p *poolPipeline) schedule(ctx context.Context, cancel context.CancelFunc, done chan struct{}) {
	stop := context.AfterFunc(p.life, cancel)
	defer func() {
		stop()
		cancel()
		if p.deps.ResetLegacySchedule != nil {
			p.deps.ResetLegacySchedule()
		}
		p.mu.Lock()
		p.started, p.schedulerContext, p.schedulerCancel, p.schedulerDone = false, nil, nil, nil
		close(done)
		p.notifyDrainedLocked()
		p.mu.Unlock()
	}()
	if p.deps.ResetLegacySchedule != nil {
		p.deps.ResetLegacySchedule()
	}
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for ctx.Err() == nil {
		_ = p.Tick(ctx)
		delay := 5 * time.Second
		if p.deps.LegacyScheduleDelay != nil {
			// An expired deadline can survive paused/failed observation.
			// Never spin on that stale value: the regular poll remains the
			// bounded recovery path. V3 retains its persisted due semantics.
			if legacy := p.deps.LegacyScheduleDelay(); legacy > 0 && legacy < delay {
				delay = legacy
			}
		}
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-p.wake:
		}
	}
}

func (p *poolPipeline) SchedulerRunning() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started && p.schedulerContext.Err() == nil && !p.closed
}

// Stop cancels only the currently owned scheduler generation. Explicit checks
// keep their own lifetimes; Close permanently stops admission and waits for all.
func (p *poolPipeline) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	cancel, done := p.schedulerCancel, p.schedulerDone
	p.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *poolPipeline) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *poolPipeline) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	p.closed = true
	p.stop()
	if !p.started && p.active == 0 {
		p.mu.Unlock()
		return nil
	}
	if p.drained == nil {
		p.drained = make(chan struct{})
	}
	done := p.drained
	p.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// All Close callers wait for the same scheduler and operation cleanups. A
// caller timing out must not leave behind another goroutine waiting on them.
func (p *poolPipeline) notifyDrainedLocked() {
	if p.drained != nil && !p.started && p.active == 0 {
		close(p.drained)
		p.drained = nil
	}
}

func (p *poolPipeline) Activity() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active
}

// Called while the configuration writer owns its exclusive interlock. This
// method never calls Configuration or Guard, and never holds p.mu over I/O.
func (p *poolPipeline) SaveBarrier(ctx context.Context) error {
	return p.checkIdle(ctx, true)
}

// An explicit end of an independent wait must be able to resolve a
// recovery failure. It still cannot supersede a live parent.
func (p *poolPipeline) checkIdle(ctx context.Context, saving bool) error {
	release, err := p.leader()
	if err != nil {
		return err
	}
	defer release()
	document, err := p.readDocument(ctx)
	if err != nil {
		return err
	}
	if document.Current != nil || saving && p.recoveryPending() {
		return errPoolPipelineBusy
	}
	return nil
}

// Neither source belongs to the current cycle. The manual pass can run
// while the target is offline, without establishing the schedule's health.
func (p *poolPipeline) recoveryPending() bool {
	return p.manualPending.Load() || p.schedulePending.Load() != nil
}

// Only the leader may transfer an uncertain adoption to the verified
// parent. A different cycle or a successful manual pass cannot do it.
func (p *poolPipeline) confirmAdoption(c *poolPipelineCycle) {
	if pending := p.schedulePending.Load(); pending != nil && c != nil && *pending == c.owner() {
		p.schedulePending.Store(nil)
	}
}

func (d *poolPipelineDocument) needsAdoption(target string, previous poolPipelineMaintenance) bool {
	return previous.Found && !previous.Settled && !previous.waitEnded() && d.ReleasedOperations[target] != previous.OperationID
}

func (p *poolPipeline) Tick(parent context.Context) error {
	// A paused scheduler has no work to register, even on the first pass
	// after restoring a backup. The task lease inside tick still fences a
	// concurrent or externally requested pause before any reconciliation.
	if paused := p.deps.MaintenanceEnabled; paused != nil && paused() {
		return nil
	}
	return p.tick(parent, nil)
}

// A connection edit and a completed cycle both leave the policy revision
// unchanged. Bind an explicit check to all three observations from the page.
type poolCheckSnapshot struct {
	Revision         int64
	Target           string
	ConfigRevision   string
	RepairOnly       bool
	PipelineRevision uint64
}

func (p *poolPipeline) CheckNow(parent context.Context, expected poolCheckSnapshot) error {
	return p.tick(parent, &expected)
}

// Every local mutation belongs to the same shutdown/activity lifecycle,
// including explicit resolution after the automatic scheduler is paused.
func (p *poolPipeline) begin(parent context.Context) (context.Context, func(), error) {
	if parent == nil {
		parent = context.Background()
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, nil, context.Canceled
	}
	p.active++
	p.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(p.life, cancel)
	finish := sync.OnceFunc(func() {
		stop()
		cancel()
		p.mu.Lock()
		p.active--
		p.notifyDrainedLocked()
		p.mu.Unlock()
	})
	return ctx, finish, nil
}

func (p *poolPipeline) tick(parent context.Context, requested *poolCheckSnapshot) (returned error) {
	ctx, finish, err := p.begin(parent)
	if err != nil {
		return err
	}
	defer finish()
	release, err := p.leader()
	if err != nil {
		return err
	}
	defer release()
	document, err := p.readDocument(ctx)
	if err != nil {
		p.publish(document, err)
		return err
	}
	p.confirmAdoption(document.Current)
	configuration, configErr := p.deps.Configuration(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if configErr != nil && (requested != nil || !errors.Is(configErr, errPoolMonitorInactive)) {
		// The policy may need an explicit repair. Its own admission check
		// must not turn a readable, idle journal into a permanent save veto.
		p.publish(document, errMonitorInterlock)
		return configErr
	}
	p.mu.Lock()
	p.selectedTarget = configuration.Target
	p.mu.Unlock()
	if requested != nil {
		// This is the first configuration read under the leader lease. A
		// publisher may have won the race since the HTTP handler's snapshot.
		if configuration.Version != 3 || configuration.Revision != requested.Revision || !configuration.Enabled ||
			configuration.Target != requested.Target || configuration.ConfigRevision != requested.ConfigRevision ||
			configuration.RepairOnly != requested.RepairOnly {
			return errPoolMonitorChanged
		}
		if p.recoveryPending() {
			return errPoolPipelineBusy
		}
		if document.Current != nil {
			p.publish(document, nil)
			return errPoolPipelineBusy
		}
		// A peer or the timer may already have completed a cycle since GET.
		// Publish its version so a subsequent explicit read can recover.
		if document.Revision != requested.PipelineRevision {
			p.publish(document, nil)
			return errPoolMonitorChanged
		}
	}
	// Reconciliation also writes journals. Maintenance must fence those local
	// publications as well as network admission, so a drained backup is stable.
	maintenanceRelease, err := maintenance.AcquireTask(p.dataRoot)
	if err != nil {
		if requested != nil {
			return errPoolPipelineBusy
		}
		return nil
	}
	defer maintenanceRelease()
	defer func() {
		if errors.Is(returned, errPoolRecovery) {
			// Even a canceled recovery has an unchanged, verified parent.
			// Preserve the original error for the caller and publish the veto.
			p.publish(document, nil)
			return
		}
		if requested == nil && (returned == nil || errors.Is(returned, errPoolMonitorInactive) || errors.Is(returned, errPoolLegacyCheck)) {
			p.manualPending.Store(false)
		}
		p.publish(document, returned)
	}()
	// Only a scheduler pass owns continuation of other accepted operations.
	if requested == nil && p.deps.ContinuePendingManual != nil {
		if err := p.deps.ContinuePendingManual(ctx); err != nil {
			p.manualPending.Store(true)
			return errors.Join(errPoolRecovery, err)
		}
	}
	// The original schedule is local. Recheck it even if a disconnected
	// or changed policy cannot adopt it. An idle result permits repair,
	// but another target's schedule cannot stand in for the original one.
	if pending := p.schedulePending.Load(); pending != nil && document.Current == nil &&
		(configErr != nil || configuration.Target != pending.Target || configuration.Version < 3 || !configuration.Enabled) {
		previous, err := p.deps.Schedule(ctx, pending.Target)
		if err != nil || document.needsAdoption(pending.Target, previous) {
			return errors.Join(configErr, errPoolRecovery, err)
		}
		p.schedulePending.Store(nil)
	}
	if configErr != nil {
		return configErr
	}
	if configuration.Version < 3 && document.Current == nil {
		if p.deps.LegacyTick != nil {
			if err := p.deps.LegacyTick(ctx); err != nil {
				return errors.Join(errPoolLegacyCheck, err)
			}
		}
		return nil
	}
	if document.Current != nil {
		if !samePipelineConfiguration(document.Current.Configuration, configuration) {
			if !document.Current.NeedsReview || document.Current.Code == "" {
				document.Current.NeedsReview = true
				if document.Current.Code == "" {
					document.Current.Code = "configuration_changed"
				}
				return p.saveDocument(ctx, &document)
			}
			return nil
		}
	}
	if !configuration.Enabled {
		return nil
	}
	if !configuration.valid() {
		return errPoolPipelineStorage
	}
	guard, err := p.deps.Guard(ctx, configuration)
	if errors.Is(err, accountlock.ErrBusy) || errors.Is(err, maintenance.ErrPaused) {
		return errPoolPipelineBusy
	}
	if err != nil {
		return err
	}
	defer guard()
	if document.Current != nil {
		if confirmed, err := p.reconcileCheckpoints(ctx, &document); err != nil || !confirmed {
			return err
		}
	} else if err := p.startOrAdopt(ctx, &document, configuration, requested != nil); err != nil || document.Current == nil {
		return err
	}
	return p.advance(ctx, &document)
}

// A schedule becomes idle only on a verified idle read or after its
// unfinished operation has a durable parent that blocks new admissions.
func (p *poolPipeline) startOrAdopt(ctx context.Context, d *poolPipelineDocument, cfg poolPipelineConfiguration, requested bool) error {
	previous, err := p.deps.Schedule(ctx, cfg.Target)
	if err != nil {
		// A canceled final proof may return a partial journal. Only its
		// requested target is known. Keep any earlier, verified handoff.
		if p.schedulePending.Load() == nil {
			p.schedulePending.Store(&poolMaintenanceOwner{Target: cfg.Target})
		}
		return errors.Join(errPoolRecovery, err)
	}
	unfinished := d.needsAdoption(cfg.Target, previous)
	if unfinished && !cfg.RepairOnly {
		owner := poolMaintenanceOwner{Target: cfg.Target, Operation: previous.OperationID}
		if err := p.checkScheduleOwnership(ctx, d.Last, owner); err != nil {
			p.schedulePending.Store(&owner)
			return errors.Join(errPoolRecovery, err)
		}
		cycle := p.newCycle(cfg)
		cycle.RepairBeforeCleanup = false // Adopt the original maintenance, without creating a repair.
		cycle.Phase, cycle.RepairsDone, cycle.Maintenance = "maintenance_wait", true, previous
		cycle.NeedsReview = previous.NeedsReview
		d.Current = cycle
		if err := p.saveDocument(ctx, d); err != nil {
			owner.Cycle = cycle.ID
			p.schedulePending.Store(&owner)
			return err
		}
		p.schedulePending.Store(nil)
		return nil
	}
	// A session-only observer can recover its own read failure without
	// taking ownership of old inventory. It cannot release a known handoff.
	if pending := p.schedulePending.Load(); pending != nil {
		if unfinished && pending.Operation != "" {
			return errPoolRecovery
		}
		p.schedulePending.Store(nil)
	}
	due := d.Next[cfg.Target]
	if previous.NextAt.After(due) {
		due = previous.NextAt
	}
	if !requested && p.now().Before(due) {
		d.Next[cfg.Target] = due
		return nil
	}
	d.Current = p.newCycle(cfg)
	return p.saveDocument(ctx, d)
}

func samePipelineConfiguration(a, b poolPipelineConfiguration) bool {
	return a.Version == b.Version && a.Revision == b.Revision && a.Target == b.Target && a.Enabled == b.Enabled &&
		a.ConfigRevision == b.ConfigRevision && a.RepairOnly == b.RepairOnly && a.Policy == b.Policy &&
		a.AutoReloginEnabled == b.AutoReloginEnabled && a.ReloginFirst == b.ReloginFirst &&
		a.ReloginCooldownMinutes == b.ReloginCooldownMinutes && slices.Equal(a.ExcludedPlanTypes, b.ExcludedPlanTypes)
}

func (p *poolPipeline) newCycle(configuration poolPipelineConfiguration) *poolPipelineCycle {
	cycle := &poolPipelineCycle{ID: poolPipelineID(), Configuration: configuration, StartedAt: p.now().UTC()}
	cycle.RepairBeforeCleanup = configuration.protectSub2Repairs()
	cycle.Phase = cycle.nextStage()
	return cycle
}
