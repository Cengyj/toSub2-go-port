package replenish

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/sub2api"
)

type Connection struct {
	Configured    bool                   `json:"configured"`
	BaseURL       string                 `json:"baseUrl"`
	Revision      string                 `json:"revision"`
	Version       int64                  `json:"-"`
	Adapter       remote.Adapter         `json:"-"`
	Sub2APIUpload *sub2api.UploadOptions `json:"sub2apiUpload,omitempty"`
	Issue         string                 `json:"issue,omitempty"`
}
type Dependencies struct {
	AccountSource *AccountSourceHooks
	Connection    func(string) Connection
	// Unified providers return normalized, durably confirmed configuration.
	// A false handled result preserves the standalone legacy file readers.
	// Providers must not call back into Service while its locks are held.
	UnifiedPolicy func(string) (Policy, bool, error)
	UnifiedTarget func() (AutomaticTarget, bool, error)
	// An overview confirms one complete snapshot once. Individual execution
	// readers retain their own fresh checks through UnifiedPolicy/UnifiedTarget.
	UnifiedOverview func() (AutomaticTarget, map[string]Policy, bool, error)
	// A cheap veto before scheduler file reads; true still requires the
	// ordinary durable policy checks and GuardAutomatic admission lease.
	AutomaticAllowed func(string) bool
	// A veto only. Held through durable completion of a new automatic round.
	GuardAutomatic func(context.Context, string) (func(), error)
	Guard          func(context.Context, inventory.Item) error
	Quality        func(context.Context, inventory.Item, map[string]any, func() error, func(string) error) (func() error, error)
	Refresh        func(context.Context, inventory.Item, map[string]any) (protocol.TokenSet, error)
	Completed      func(Run)
	Origin         string
}
type Service struct {
	root, dataRoot          string
	repo                    *inventory.Repository
	deps                    Dependencies
	mu                      sync.Mutex
	closed, started, paused bool
	drained                 chan struct{} // shared across repeated Close calls
	life                    context.Context
	stop                    context.CancelFunc
	wg                      sync.WaitGroup
	active                  map[string]string
	targetMu                sync.Mutex
	automaticReads          map[string]context.CancelFunc
	confirmedTargetFile     os.FileInfo
	historyWalk             [len(historyTargets)]chan struct{}
	history                 map[string]*runIndex                     // immutable per target, published under mu
	statusProofs            [len(historyTargets)]statusProof         // immutable, published under mu
	confirmedRuns           [len(historyTargets)]privatefile.Version // last synced completion per target, under mu
	inspections             sync.Map                                 // target to immutable, file-versioned inspection index
}

func New(root string, r *inventory.Repository, d Dependencies) (*Service, error) {
	if root == "" {
		return nil, ErrStorage
	}
	s := &Service{root: filepath.Join(root, "inventory-control-v1"), dataRoot: root, repo: r, deps: d, active: map[string]string{}, automaticReads: map[string]context.CancelFunc{}}
	if err := privatefile.EnsureDir(s.root); err != nil {
		return nil, err
	}
	// A full scan needs the same cancellable reader gates even when
	// the filesystem cannot provide reusable journal versions.
	for i := range s.historyWalk {
		s.historyWalk[i] = make(chan struct{}, 1)
	}
	s.life, s.stop = context.WithCancel(context.Background())
	return s, nil
}
func newID() string                           { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func (s *Service) path(t, name string) string { return filepath.Join(s.root, t, name+".json") }
func (s *Service) lock(t, kind string) (func() error, error) {
	if t == "sub2api" && kind == "run" && s.repo != nil {
		release, err := s.repo.LockSub2Target()
		if errors.Is(err, inventory.ErrConflict) {
			return nil, ErrBusy
		}
		return release, err
	}
	return s.controlLease(t, kind, accountlock.Acquire)
}

// Only a writer should make another journal reader report an active run.
func (s *Service) readOperationLease(t, id string) (func() error, error) {
	return s.controlLease(t, "operation/"+id, accountlock.AcquireShared)
}

func (s *Service) controlLease(t, kind string, acquire func(string, string) (func() error, error)) (func() error, error) {
	id, e := accountlock.DirectoryIdentity(s.root)
	if e != nil {
		return nil, ErrStorage
	}
	release, e := acquire("https://inventory-control.invalid", id+"/"+t+"/"+kind)
	if errors.Is(e, accountlock.ErrBusy) {
		return nil, ErrBusy
	}
	return release, e
}

type storedPolicy struct {
	Schema int
	Policy Policy
}

func (s *Service) policy(t string) (Policy, error) {
	p, _, err := s.readPolicy(t)
	return p, err
}

func (s *Service) readPolicy(t string) (Policy, int, error) {
	if !validTarget(t) {
		return Policy{}, 0, ErrPolicy
	}
	if provider := s.deps.UnifiedPolicy; provider != nil {
		p, handled, err := provider(t)
		if err != nil {
			return Policy{}, 0, errors.Join(ErrPolicyUnreadable, err)
		}
		if handled {
			if err := ValidateUnifiedPolicy(t, p); err != nil {
				return Policy{}, 0, err
			}
			p.SourcePreference = sourcePreference(p.SourcePreference)
			return p, 7, nil
		}
	}
	return s.readLegacyPolicy(t)
}

func (s *Service) readLegacyPolicy(t string) (Policy, int, error) {
	// All persisted schema versions include these fields. A missing file
	// denotes defaults, but a missing or null switch in an existing file
	// cannot establish that the other monitor is safe to run.
	var disk struct {
		Schema int
		Policy struct {
			Policy
			Revision       *int64 `json:"revision"`
			Enabled        *bool  `json:"enabled"`
			CleanupEnabled *bool  `json:"cleanupEnabled"`
			RefreshEnabled *bool  `json:"refreshEnabled"`
		}
	}
	e := read(s.path(t, "policy"), &disk)
	if errors.Is(e, os.ErrNotExist) {
		p := DefaultPolicy()
		if t == "cpa" {
			p.CPACleanupMode = CPACleanupTerminal
		}
		return p, 0, nil
	}
	fields := disk.Policy
	if e != nil || fields.Revision == nil || fields.Enabled == nil || fields.CleanupEnabled == nil || fields.RefreshEnabled == nil {
		return Policy{}, 0, ErrPolicyUnreadable
	}
	envelope := storedPolicy{Schema: disk.Schema, Policy: fields.Policy}
	envelope.Policy.Revision, envelope.Policy.Enabled = *fields.Revision, *fields.Enabled
	envelope.Policy.CleanupEnabled, envelope.Policy.RefreshEnabled = *fields.CleanupEnabled, *fields.RefreshEnabled
	envelope.Policy.SourceScope = sourceScope(envelope.Policy.SourceScope)
	envelope.Policy.SourcePreference = sourcePreference(envelope.Policy.SourcePreference)
	if envelope.Schema < 7 {
		if envelope.Policy.PreUploadReview.Enabled {
			return Policy{}, 0, ErrPolicyUnreadable
		}
		if envelope.Policy.PreUploadReview == (PreUploadReview{}) {
			envelope.Policy.PreUploadReview = defaultPreUploadReview()
		}
	}
	if t == "cpa" && envelope.Schema < 6 && envelope.Policy.CPACleanupMode == "" {
		envelope.Policy.CPACleanupMode = CPACleanupTerminal
	}
	if envelope.Schema < 6 && envelope.Policy.CPACleanupMode == CPACleanupUpstream {
		return Policy{}, 0, ErrPolicyUnreadable
	}
	if envelope.Schema >= 1 && envelope.Schema <= 4 && envelope.Policy.AdvanceVersion == 0 {
		// Legacy files have no advance settings. Reading supplies defaults in
		// memory only; neither their bytes nor policy revision are changed.
		if envelope.Policy.AdvanceEnabled || envelope.Policy.LifetimeMinutes != 0 || envelope.Policy.LeadMinutes != 0 || envelope.Policy.AdvancePercent != 0 {
			return Policy{}, 0, ErrPolicyUnreadable
		}
		envelope.Policy.AdvanceVersion, envelope.Policy.AdvancePercent = 1, 50
	}
	if !envelope.Policy.valid(t) {
		return Policy{}, 0, ErrPolicyUnreadable
	}
	if envelope.Schema < 5 && envelope.Policy.AdvanceEnabled {
		return Policy{}, 0, ErrPolicyUnreadable
	}
	switch envelope.Schema {
	case 1:
		// Keep the same trigger until the user edits this policy. Reads never
		// rewrite the policy or its revision, even across multiple restarts.
		if envelope.Policy.SourceScope != SourceAll || envelope.Policy.QuotaBasis != "" || envelope.Policy.ThresholdPercent > legacyMaxThreshold {
			return Policy{}, 0, ErrPolicyUnreadable
		}
		envelope.Policy.ThresholdPercent *= envelope.Policy.TargetCount
		envelope.Policy.QuotaBasis = sumQuotaBasis
	case 2:
		if envelope.Policy.SourceScope != SourceAll || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, 0, ErrPolicyUnreadable
		}
	case 3:
		if envelope.Policy.SourceScope != SourceProject || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, 0, ErrPolicyUnreadable
		}
	case 4:
		if t != "sub2api" || envelope.Policy.GroupID != 0 || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, 0, ErrPolicyUnreadable
		}
	case 5:
		if envelope.Policy.GroupID != 0 || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, 0, ErrPolicyUnreadable
		}
	case 6:
		if t != "cpa" || envelope.Policy.CPACleanupMode == "" || envelope.Policy.GroupID != 0 || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, 0, ErrPolicyUnreadable
		}
	case 7:
		if t == "cpa" && envelope.Policy.CPACleanupMode == "" || envelope.Policy.GroupID != 0 || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, 0, ErrPolicyUnreadable
		}
	default:
		return Policy{}, 0, ErrPolicyUnreadable
	}
	// Current Sub2API groups come from the bound service configuration.
	// Preserve old on-disk evidence until the next explicit policy save.
	envelope.Policy.GroupID = 0
	return envelope.Policy, envelope.Schema, nil
}

// ExportPolicy reads the effective normalized policy without changing legacy
// documents, revisions or independent switches. The controller can migrate both
// targets into one atomic configuration publication.
func (s *Service) ExportPolicy(target string) (Policy, error) { return s.policy(target) }

// TryHoldControlUpdate prevents a configuration publication from superseding
// an admitted manual or automatic operation. It uses the same process-shared
// target leases as run, takes them without waiting in CPA/Sub2API order, and
// never changes or cancels an existing operation. Callers hold the returned
// release through durable publication; failure releases every acquired lease.
func (s *Service) TryHoldControlUpdate(ctx context.Context) (func(), error) {
	release, err := s.TryHoldControlResolution(ctx)
	if err != nil {
		return nil, err
	}
	indexed, err := s.indexedAccountRuns(ctx)
	if err != nil {
		release()
		return nil, err
	}
	var confirmedTarget string
	for i := range indexed {
		// The index also spans the interval between worker exit and
		// durable publication of the final delivery / transfer outcome.
		if indexed[i].FinishedAt.IsZero() {
			release()
			return nil, ErrBusy
		}
		// A crash can leave a visible completion before the directory
		// flush. Both target leases are held, so one flush covers all
		// completed entries in this target's group.
		if target := indexed[i].Target; target != confirmedTarget {
			if err := confirmReceiptDirectory(s.runDir(target)); err != nil {
				release()
				return nil, err
			}
			confirmedTarget = target
		}
	}
	return release, nil
}

// TryHoldControlResolution holds live target leases without interpreting durable
// waits. Only explicit receipt resolution may use this narrower barrier.
func (s *Service) TryHoldControlResolution(ctx context.Context) (func(), error) {
	var held [2]func() error
	release := sync.OnceFunc(func() {
		for i := len(held) - 1; i >= 0; i-- {
			if held[i] != nil {
				_ = held[i]()
			}
		}
	})
	for i, target := range [...]string{"cpa", "sub2api"} {
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		var err error
		held[i], err = s.lock(target, "run")
		if err != nil {
			release()
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// PreparePolicy validates an edit against the effective saved revision and the
// current connection, but does not publish it. The caller must hold its unified
// configuration writer lock through preparation and durable publication.
func (s *Service) PreparePolicy(ctx context.Context, target string, p Policy) (Policy, error) {
	p, _, err := s.preparePolicy(ctx, target, p, true)
	return p, err
}

// PreparePausedPolicy lets a unified editor pause the master switch when
// the connection is unavailable, without erasing any independent setting.
// The full policy and both revisions must still match. Saving a standalone
// policy or enabling automation continues to require a usable connection.
func (s *Service) PreparePausedPolicy(ctx context.Context, target string, p Policy) (Policy, error) {
	p, _, err := s.preparePolicy(ctx, target, p, false)
	return p, err
}

func (s *Service) Save(ctx context.Context, t string, p Policy) (Policy, error) {
	if !validTarget(t) {
		return Policy{}, ErrPolicy
	}
	unlock, err := s.lock(t, "policy")
	if err != nil {
		return Policy{}, err
	}
	defer unlock()
	if provider := s.deps.UnifiedPolicy; provider != nil {
		_, handled, err := provider(t)
		if err != nil {
			return Policy{}, errors.Join(ErrPolicyUnreadable, err)
		}
		if handled {
			return Policy{}, ErrUnifiedControl
		}
	}
	p, schema, err := s.preparePolicy(ctx, t, p, true)
	if err != nil {
		return Policy{}, err
	}
	return p, commit(ctx, s.path(t, "policy"), storedPolicy{Schema: schema, Policy: p})
}

func (s *Service) preparePolicy(ctx context.Context, t string, p Policy, requireConnection bool) (Policy, int, error) {
	if err := ctx.Err(); err != nil {
		return Policy{}, 0, err
	}
	if p.QuotaBasis != sumQuotaBasis {
		return Policy{}, 0, ErrQuotaBasis
	}
	missingScope := p.SourceScope == ""
	p.SourceScope = sourceScope(p.SourceScope)
	if !validTarget(t) || p.GroupID != 0 {
		return Policy{}, 0, ErrPolicy
	}
	if p.AdvanceVersion < 0 || p.AdvanceVersion > 1 {
		return Policy{}, 0, ErrAdvanceVersion
	}
	old, oldSchema, e := s.readPolicy(t)
	if e != nil {
		return Policy{}, 0, e
	}
	if p.SourcePreference == "" {
		p.SourcePreference = old.SourcePreference
	}
	p.SourcePreference = sourcePreference(p.SourcePreference)
	if old.Revision != p.Revision || p.Revision == math.MaxInt64 {
		return Policy{}, 0, ErrRevision
	}
	if p.PreUploadReview == (PreUploadReview{}) {
		p.PreUploadReview = old.PreUploadReview
	}
	if !p.PreUploadReview.valid(p.RoundLimit) {
		return Policy{}, 0, errors.Join(ErrPolicy, ErrPreUploadReview)
	}
	// A client predating the scope selector must preserve the saved choice.
	if missingScope {
		p.SourceScope = old.SourceScope
	}
	// Older clients have no CPA mode selector. Only an explicit selection
	// changes the operator's saved cleanup rule.
	if t == "cpa" && p.CPACleanupMode == "" {
		p.CPACleanupMode = old.CPACleanupMode
	}
	// A client predating this condition cannot clear it by omitting its
	// fields, including when it edits an advance-only enabled policy.
	if p.AdvanceVersion == 0 {
		p.AdvanceVersion = 1
		p.AdvanceEnabled, p.LifetimeMinutes = old.AdvanceEnabled, old.LifetimeMinutes
		p.LeadMinutes, p.AdvancePercent = old.LeadMinutes, old.AdvancePercent
	}
	if !p.advanceValid() {
		return Policy{}, 0, errors.Join(ErrPolicy, ErrAdvancePolicy)
	}
	if !p.valid(t) {
		return Policy{}, 0, ErrPolicy
	}
	c := s.deps.Connection(t)
	if p.ConfigRevision != c.Revision {
		return Policy{}, 0, ErrRevision
	}
	if requireConnection && (p.Enabled || p.CleanupEnabled) && !c.Configured {
		return Policy{}, 0, ErrConnection
	}
	p.Revision++
	p.ConfigRevision = c.Revision
	schema := 2
	if t == "sub2api" {
		// Older clients cannot execute a saved service-group policy correctly.
		schema = 4
	} else if p.SourceScope == SourceProject {
		// Older binaries must reject a policy they would otherwise run unscoped.
		schema = 3
	}
	if p.AdvanceEnabled || oldSchema == 5 {
		// Once used, batch evidence survives disabling the condition. Older
		// binaries must stop rather than silently forget that protection.
		schema = 5
	}
	if p.CPACleanupMode == CPACleanupUpstream || oldSchema == 6 {
		schema = 6
	}
	if p.PreUploadReview.Enabled || oldSchema == 7 {
		// Earlier binaries cannot enforce the pre-upload wait.
		schema = 7
	}
	return p, schema, ctx.Err()
}

func (s *Service) Pause(v bool)  { s.mu.Lock(); s.paused = v; s.mu.Unlock() }
func (s *Service) Activity() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.active) }

func (s *Service) isPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed || s.paused
}

func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.drained == nil {
		s.closed = true
		s.history = nil
		s.stop()
		s.drained = make(chan struct{})
		go func() { s.wg.Wait(); close(s.drained) }()
	}
	done := s.drained
	s.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *Service) Start(parent context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closed {
		return
	}
	s.started = true
	for _, t := range []string{"cpa", "sub2api"} {
		s.wg.Go(func() { s.loop(parent, t) })
	}
}
func (s *Service) loop(parent context.Context, t string) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(s.life, cancel)
	defer stop()
	defer cancel()
	var schedule targetSchedule
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for ctx.Err() == nil {
		s.runScheduled(ctx, t, &schedule)
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

type targetSchedule struct {
	due time.Time
}

func (s *Service) runScheduled(ctx context.Context, target string, schedule *targetSchedule) {
	if time.Now().Before(schedule.due) {
		return
	}
	run, err := s.ScheduledStep(ctx, target)
	if err == nil || errors.Is(err, ErrRunIndex) {
		schedule.due = run.NextInspectionAt
	}
}

// ScheduledStep performs one legacy due check without starting another loop.
func (s *Service) ScheduledStep(ctx context.Context, target string) (Run, error) {
	if ctx.Err() != nil || s.isPaused() {
		return Run{}, ErrPaused
	}
	if allowed := s.deps.AutomaticAllowed; allowed != nil && !allowed(target) {
		return Run{}, ErrPaused
	}
	selected, err := s.AutomaticTarget()
	if err != nil {
		return Run{}, err
	}
	if !selected.allows(target) {
		return Run{}, ErrPaused
	}
	p, err := s.policy(target)
	if err != nil {
		return Run{}, err
	}
	if !p.Enabled && !p.CleanupEnabled {
		return Run{}, ErrPaused
	}
	// Legacy timing needs the original deadline and any live account
	// checkpoint. No parent is deciding settlement on this path.
	prior, err := s.scheduleJournal(ctx, target)
	if err != nil || !prior.FinishedAt.IsZero() && time.Now().Before(prior.NextInspectionAt) {
		return prior, err
	}
	if prior.Code == "waiting_account" && prior.FinishedAt.IsZero() || prior.NeedsTransferRecovery() {
		return s.ResumeRun(ctx, prior)
	}
	return s.run(ctx, Run{Target: target, Action: "auto-maintain", OperationID: newID(), PolicyRevision: p.Revision}, &selected)
}
func (s *Service) admit(t, id string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.paused {
		return nil, ErrPaused
	}
	if s.active[t] != "" {
		return nil, ErrBusy
	}
	s.active[t] = id
	s.wg.Add(1)
	return func() { s.mu.Lock(); delete(s.active, t); s.mu.Unlock(); s.wg.Done() }, nil
}
func (s *Service) current(ctx context.Context, run *Run, c Connection) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	if s.isPaused() {
		return ErrPaused
	}
	if automaticAction(run.Action) || run.Action == "execute" {
		selected, err := s.AutomaticTarget()
		if err != nil {
			return err
		}
		if run.Action == "execute" {
			if selected.Revision != run.AutomaticTargetRevision {
				return errAutomaticTargetChanged
			}
		} else if err := selected.check(run); err != nil {
			return err
		}
		if err := maintenance.CheckTask(s.dataRoot); err != nil {
			if errors.Is(err, maintenance.ErrPaused) {
				return ErrPaused
			}
			return ErrStorage
		}
	}
	if run.Action != "manual-upload" {
		latest, err := s.policy(run.Target)
		if err != nil {
			return err
		}
		if latest.Revision != run.PolicyRevision {
			return ErrRevision
		}
	}
	cfg := s.deps.Connection(run.Target)
	if !cfg.Configured || cfg.Revision != c.Revision {
		return ErrRevision
	}
	return nil
}
func (s *Service) Act(parent context.Context, t, action, id string, rev int64, configRev string) (Run, error) {
	switch action {
	case "execute", "preview", "observe", "cleanup", "cleanup-preview", "automatic", "auto-cleanup", "auto-maintain":
	default:
		return Run{}, ErrPolicy
	}
	return s.run(parent, Run{Target: t, Action: action, OperationID: id, PolicyRevision: rev, ConfigRevision: configRev}, nil)
}

type runAdmission uint8

const (
	resumeExisting runAdmission = iota
	startOrRead
)

func (s *Service) run(parent context.Context, request Run, scheduledBy *AutomaticTarget) (Run, error) {
	return s.processRun(parent, request, scheduledBy, startOrRead)
}

// New requests and resumptions share the same admission, deadline, shutdown,
// maintenance and target lease. The journal is authoritative under that lease.
func (s *Service) processRun(parent context.Context, request Run, scheduledBy *AutomaticTarget, mode runAdmission) (Run, error) {
	t, action, id := request.Target, request.Action, request.OperationID
	if !validTarget(t) || !ValidID(id) {
		return Run{}, ErrPolicy
	}
	// Deny conflicts before touching connection material, before advertising
	// activity and before any recovery of an interrupted automatic round.
	if guard := s.deps.GuardAutomatic; guard != nil && automaticAction(action) {
		release, err := guard(parent, t)
		if err != nil {
			return Run{}, ErrPaused
		}
		defer release()
	}
	if scheduledBy != nil {
		c := s.deps.Connection(t)
		if !c.Configured {
			return Run{}, ErrConnection
		}
		request.ConfigRevision = c.Revision
	}
	done, e := s.admit(t, id)
	if e != nil {
		return Run{}, e
	}
	defer done()
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	defer cancel()
	stop := context.AfterFunc(s.life, cancel)
	defer stop()
	lease, e := maintenance.AcquireTask(s.dataRoot)
	if e != nil {
		return Run{}, ErrPaused
	}
	defer lease()
	unlock, e := s.lock(t, "run")
	if e != nil {
		return Run{}, e
	}
	defer unlock()
	r, e := s.loadControlRun(t, id)
	if e == nil {
		if r.Action != action || r.ConfigRevision != request.ConfigRevision || action != "manual-upload" && r.PolicyRevision != request.PolicyRevision ||
			r.RemoteID != request.RemoteID || !r.SelectedAt.Equal(request.SelectedAt) || !slices.Equal(r.Selections, request.Selections) {
			return Run{}, ErrRevision
		}
		if mode == resumeExisting && (!r.At.Equal(request.At) || r.Scheduled != request.Scheduled || r.AutomaticTargetRevision != request.AutomaticTargetRevision) {
			return Run{}, ErrRevision
		}
		interval, err := s.resumeInterval(&r)
		if err != nil {
			return r, err
		}
		if mode == resumeExisting && request.Code == "waiting_account" {
			return s.continueAccount(ctx, r, request, interval)
		}
		if r.Code == "waiting_account" && r.FinishedAt.IsZero() {
			return r, nil // Ordinary same-ID requests only observe an account wait.
		}
		return s.recoverExistingRun(ctx, r, interval)
	}
	if !errors.Is(e, os.ErrNotExist) {
		return Run{}, e
	}
	if mode != startOrRead {
		return Run{}, ErrStorage
	}
	return s.startRun(ctx, request, scheduledBy)
}

func (s *Service) recoverExistingRun(ctx context.Context, r Run, interval int) (Run, error) {
	t, id := r.Target, r.OperationID
	policyRecovery := r.FinishedAt.IsZero() && (r.Action == "execute" || r.Action == "automatic" || r.Action == "auto-maintain")
	if policyRecovery {
		release, err := s.lock(t, "operation/"+id)
		if err != nil {
			return r, err
		}
		defer release()
		if r.NeedsTransferRecovery() {
			return s.recoverTransferIntent(ctx, r)
		}
	}
	if r.Code != "started" {
		s.checkCompletionEvidence(ctx, &r)
	} else if !policyRecovery {
		r = s.interrupted(r)
	}
	if policyRecovery {
		if err := s.checkInterruptedDelivery(ctx, &r); err != nil {
			return r, err
		}
		finish, end := context.WithTimeout(context.Background(), 10*time.Second)
		defer end()
		return s.finishRun(finish, r, interval)
	}
	return r, nil
}

func (s *Service) startRun(ctx context.Context, request Run, scheduledBy *AutomaticTarget) (Run, error) {
	t, action, id := request.Target, request.Action, request.OperationID
	var r Run
	var e error
	var selected AutomaticTarget
	if action == "execute" {
		selected, e = s.AutomaticTarget()
		if e != nil {
			return r, e
		}
	}
	if automaticAction(action) {
		release, err := s.lock(t, "automatic-run")
		if err != nil {
			return r, err
		}
		defer release()
		var endReads func()
		ctx, selected, endReads, err = s.beginAutomaticRound(ctx, t)
		if err != nil {
			return r, err
		}
		defer endReads()
		if scheduledBy != nil && *scheduledBy != selected {
			return r, errAutomaticTargetChanged
		}
	}
	p, e := s.policy(t)
	if e != nil {
		return r, e
	}
	c := s.deps.Connection(t)
	if !c.Configured || c.Adapter == nil || t == "sub2api" && c.Sub2APIUpload == nil {
		return r, ErrConnection
	}
	// The service configuration is the only connection authority. A policy
	// records the connection used at its last save, but does not require a
	// second binding step when service settings are changed or reloaded. Each
	// operation still pins the current configuration and policy revisions.
	if c.Revision != request.ConfigRevision || action != "manual-upload" && p.Revision != request.PolicyRevision {
		return r, ErrRevision
	}
	if action == "automatic" && !p.Enabled || (action == "auto-cleanup" || action == "cleanup") && !p.CleanupEnabled || action == "auto-maintain" && !p.Enabled && !p.CleanupEnabled {
		return r, ErrPaused
	}
	if scheduledBy != nil {
		previous, err := s.previousInspection(ctx, t, p.IntervalMinutes)
		if err != nil || time.Now().Before(previous.NextInspectionAt) {
			return previous, err
		}
	}
	// The per-operation lease lets readers in other processes distinguish an
	// active journal from a crashed owner without acquiring the target run lock.
	releaseOperation, e := s.lock(t, "operation/"+id)
	if e != nil {
		return r, e
	}
	defer releaseOperation()
	r = Run{Schema: 1, OperationID: id, Target: t, Action: action, RemoteID: request.RemoteID, SelectedAt: request.SelectedAt, At: time.Now().UTC(), PolicyRevision: p.Revision, ConfigRevision: c.Revision, Code: "started"}
	r.AutomaticTargetRevision = selected.Revision
	r.Scheduled = scheduledBy != nil
	if action == "auto-maintain" {
		r.CleanupStage, r.ReplenishStage = automaticStage(p.CleanupEnabled), automaticStage(p.Enabled)
		if r.Scheduled && p.CleanupEnabled {
			r.CleanupStage.Code = "started"
		}
	}
	if action == "manual-upload" {
		r.Selections = slices.Clone(request.Selections)
		r.Planned = len(r.Selections)
		r.Results = make([]UploadResult, r.Planned)
		for n, selection := range r.Selections {
			r.Results[n] = UploadResult{ID: selection.ID, State: "not_attempted", Code: "not_attempted", Outcome: "not_sent"}
		}
	} else {
		r.PolicySnapshot = &RunPolicy{
			SourcePreference: sourcePreference(p.SourcePreference),
			SourceScope:      p.SourceScope,
			CountEnabled:     p.CountEnabled, TargetCount: p.TargetCount,
			QuotaEnabled: p.QuotaEnabled, ThresholdPercent: p.ThresholdPercent,
			AdvanceEnabled: p.AdvanceEnabled, LifetimeMinutes: p.LifetimeMinutes,
			LeadMinutes: p.LeadMinutes, AdvancePercent: p.AdvancePercent,
			IntervalMinutes: p.IntervalMinutes, RoundLimit: p.RoundLimit, TotalLimit: p.TotalLimit,
			CooldownMinutes: p.CooldownMinutes, CleanupLimit: p.CleanupLimit,
			CleanupEnabled: p.CleanupEnabled, CPACleanupMode: p.CPACleanupMode,
			PreUploadReview: p.PreUploadReview,
		}
		if t == "sub2api" {
			r.PolicySnapshot.GroupIDs = append([]int{}, c.Sub2APIUpload.GroupIDs...)
		}
		if action == "delete-account" {
			r.Planned = 1
		}
	}
	if e = commit(ctx, s.runPath(t, id), r); e != nil {
		return r, e
	}
	if r.Scheduled {
		// The pointer must be durable before cleanup or replenishment can write.
		if e = commit(ctx, s.path(t, "scheduled-operation"), inspectionReference{id, p.IntervalMinutes}); e != nil {
			return r, e
		}
	}
	if action == "auto-maintain" {
		r.Code = s.maintain(ctx, t, p, c, &r)
	} else {
		r.Code = s.perform(ctx, t, p, c, &r)
	}
	if action != "auto-maintain" {
		r.Remaining = max(0, r.Planned-r.Dispatched-r.CleanupDispatched)
	}
	// Completing an already sent operation is local work even after cancellation.
	finish, end := context.WithTimeout(context.Background(), 10*time.Second)
	defer end()
	return s.finishRun(finish, r, p.IntervalMinutes)
}

func managementRefused(code string) bool {
	return inventory.ManagementRejected(code)
}

func uploadRefused(code string) bool {
	return inventory.UploadRejected(code)
}

func obsoleteSub2Scope(code string) bool {
	return code == "management_scope_unconfirmed" || code == "scoped_ops_required" || code == "scoped_dispatch_scope_unconfirmed"
}
func httpStatus(err error) int {
	var response *remote.HTTPError
	if errors.As(err, &response) {
		return response.Status
	}
	return 0
}

const qualityProbePaymentRequired = "quality_probe_http_402"
const cpaFilenameConflict = "cpa_filename_conflict"

func code(e error) string {
	var observation conditionUnavailable
	if errors.As(e, &observation) {
		return string(observation)
	}
	switch {
	case errors.Is(e, accountquality.ErrSettingsUnavailable), errors.Is(e, accountquality.ErrPersistence), errors.Is(e, accountquality.ErrPersistenceUncertain):
		return "quality_settings_unavailable"
	case errors.Is(e, accountquality.ErrSuperseded):
		return "revision_changed"
	case errors.Is(e, accountquality.ErrInventoryProbePaymentRequired):
		return qualityProbePaymentRequired
	case errors.Is(e, accountquality.ErrUploadBlocked):
		return "quality_gate_blocked"
	case errors.Is(e, errAdvanceNextCycle):
		return "advance_next_cycle"
	case errors.Is(e, errAdvanceState):
		return "advance_state_unavailable"
	case errors.Is(e, remote.ErrManagementLocked):
		return "management_locked"
	case errors.Is(e, remote.ErrManagementUnauthorized):
		return "management_unauthorized"
	case errors.Is(e, remote.ErrManagementForbidden):
		return "management_forbidden"
	case errors.Is(e, remote.ErrRejected):
		switch httpStatus(e) {
		case 400:
			return "upload_bad_request"
		case 422:
			return "upload_unprocessable"
		case 429:
			return "upload_rate_limited"
		}
		return "upload_rejected"
	case errors.Is(e, remote.ErrIncompatible):
		return "incompatible_material"
	case errors.Is(e, errAutomaticTargetChanged):
		return "automatic_target_changed"
	case errors.Is(e, ErrAutomaticTargetUnreadable):
		return "automatic_target_unreadable"
	case errors.Is(e, ErrPaused), errors.Is(e, context.Canceled):
		return "paused"
	case errors.Is(e, context.DeadlineExceeded):
		return "run_timeout"
	case errors.Is(e, ErrRevision):
		return "revision_changed"
	case errors.Is(e, ErrPolicyUnreadable):
		return "policy_unreadable"
	case errors.Is(e, errTotalLimit):
		return "total_limit"
	case errors.Is(e, errSameQuotaReading):
		return "saved_waiting_quota_reading"
	case errors.Is(e, inventory.ErrNotFound):
		return "inventory_not_found"
	case errors.Is(e, inventory.ErrEmpty):
		return "inventory_empty"
	case errors.Is(e, inventory.ErrUnavailable):
		return "inventory_unavailable"
	case errors.Is(e, inventory.ErrMaterialMissing):
		return "material_missing"
	case errors.Is(e, inventory.ErrDecrypt):
		return "material_unreadable"
	case errors.Is(e, inventory.ErrConflict):
		return "inventory_conflict"
	case errors.Is(e, ErrWrite):
		return "local_write_failed"
	case errors.Is(e, ErrProjectUploads):
		return "project_uploads_unavailable"
	case errors.Is(e, ErrProjectIdentity):
		return "project_upload_scope_unconfirmed"
	case errors.Is(e, remote.ErrIncomplete):
		return "range_incomplete"
	case errors.Is(e, remote.ErrCPAFilenameConflict):
		return cpaFilenameConflict
	case errors.Is(e, remote.ErrConflict):
		return "identity_conflict"
	case errors.Is(e, ErrStorage), errors.Is(e, inventory.ErrUncertain):
		return "local_commit_pending"
	case errors.Is(e, ErrAccountAuthorizationUnconfirmed):
		return "account_authorization_unconfirmed"
	case errors.Is(e, errAccountGuardBlocked), errors.Is(e, ErrAccountNotStarted), errors.Is(e, inventory.ErrGrantOwned):
		return "account_guard_blocked"
	case errors.Is(e, remote.ErrUnsent):
		return "upload_unsent"
	default:
		return "observation_failed"
	}
}

// Receipt-only callers never plan against the unrelated local inventory.
func (s *Service) observe(ctx context.Context, t string, p Policy, c Connection, r *Run) (Summary, []inventory.Item, error) {
	observation, stock, err := s.observeStock(ctx, t, p, c, r)
	return observation, stock.Activity, err
}

func (s *Service) observeStock(ctx context.Context, t string, p Policy, c Connection, r *Run) (Summary, inventory.TargetStock, error) {
	scheduled := automaticAction(r.Action)
	reviewing := r.ReviewProgress != nil
	if scheduled || reviewing {
		if err := s.current(ctx, r, c); err != nil {
			return Summary{}, inventory.TargetStock{}, err
		}
	}
	readCtx := inspectionContext(ctx)
	if t == "cpa" && p.CPACleanupMode == CPACleanupUpstream {
		switch r.Action {
		case "cleanup", "auto-cleanup", "cleanup-preview":
			readCtx = remote.WithCPAUpstreamCleanup(readCtx)
		case "auto-maintain":
			if r.CleanupStage != nil && r.CleanupStage.Code == "started" {
				readCtx = remote.WithCPAUpstreamCleanup(readCtx)
			}
		}
	}
	readCtx = r.observationContext(readCtx, p)
	obs, e := remote.ObserveSnapshot(readCtx, c.Adapter)
	if scheduled || reviewing {
		if err := s.current(ctx, r, c); err != nil {
			return Summary{}, inventory.TargetStock{}, err
		}
	}
	var stock inventory.TargetStock
	var inventoryErr error
	evidence := sourceEvidence{markers: obs.CPAAdvanceDigests}
	if e == nil && obs.Complete {
		if p.SourceScope == SourceProject || r.Action != "manual-upload" && r.Action != "delete-account" {
			stock, inventoryErr = s.repo.TargetStock(ctx, t, c.BaseURL)
			evidence.items = stock.Activity
		}
		if p.SourceScope == SourceProject {
			if inventoryErr != nil {
				obs, e = remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectUploads
			} else {
				obs, e = s.scopeProjectRows(ctx, t, c, obs, &evidence)
			}
		}
		if e == nil && r.Action == "manual-upload" {
			stock = inventory.TargetStock{}
			for _, row := range r.Results {
				if row.State != "accepted" {
					continue
				}
				item, err := s.repo.Get(ctx, row.ID)
				if err != nil {
					r.InspectionCode = code(err)
				} else if item.OperationID == row.OperationID {
					stock.Activity = append(stock.Activity, item)
				}
			}
		}
	} else if p.SourceScope == SourceProject {
		// An incomplete listing has no verified source membership.
		obs = remote.Observation{ObservedAt: obs.ObservedAt}
	}
	// ObserveSnapshot owns the complete rows, including after project scoping.
	v := evaluate(p, obs, time.Now(), true)
	if e == nil && inventoryErr == nil && p.AdvanceEnabled && r.Action != "manual-upload" && r.Action != "delete-account" {
		plan, err := s.evaluateAdvance(ctx, t, p, c, &v, evidence, time.Now())
		if err == nil && !reviewing && r.Action != "preview" && r.Action != "cleanup-preview" && plan != nil && plan.dirty {
			if admission := s.current(ctx, r, c); admission != nil {
				return v, inventory.TargetStock{}, admission
			}
			err = s.checkpointAdvance(ctx, t, c, plan)
		}
		if err != nil {
			r.InspectionCode = "advance_state_unavailable"
			v.AdvanceLow, v.Advance.Remaining, v.Advance.Reason = false, 0, "advance_state_unavailable"
			if !v.CountLow && !v.QuotaLow {
				v.Reason = "advance_state_unavailable"
			}
		}
		if r.Action == "preview" && v.AdvanceLow && !v.CountLow && !v.QuotaLow && plan != nil && r.AdvanceBatch == nil {
			snapshot := plan.state.Batch.AdvanceBatch
			r.AdvanceBatch = &snapshot
		}
	}
	if e != nil {
		r.HTTPStatus = httpStatus(e)
		v.Complete = false
		v.CountComplete = false
		v.QuotaComplete = false
		v.CountLow, v.QuotaLow, v.AdvanceLow = false, false, false
		v.Reason = code(e)
	}
	if !v.Complete && e == nil {
		e = remote.ErrIncomplete
	}
	if v.At.IsZero() {
		v.At = time.Now().UTC()
	}
	if !reviewing {
		snapshot := newStoredObservation(t, c.Revision, v, obs.CPAAdvanceDigests)
		if err := commit(ctx, s.path(t, "observation"), snapshot); err != nil {
			return v, inventory.TargetStock{}, err
		}
	}
	compact := v
	compact.Records = nil
	if r.Observation == nil {
		r.InitialObservation = &compact
	}
	r.Observation = &compact
	if e == nil && inventoryErr != nil {
		if r.Action == "observe" && p.SourceScope != SourceProject {
			r.InspectionCode = "inventory_unavailable"
		} else {
			e = inventory.ErrUnavailable
		}
	}
	if e == nil && stock.Len() > 0 && !reviewing {
		if e = s.current(ctx, r, c); e == nil {
			if err := s.recordInspections(ctx, t, c, stock.Activity, v, scheduled); err != nil {
				r.InspectionCode = "inspection_write_failed"
			}
		}
	}
	return v, stock, e
}

// perform selects a single operation. Only the replenishment path may
// coordinate both sources. A read-only observation may repair existing local
// receipts without claiming the operation or creating a new delivery.
func (s *Service) perform(ctx context.Context, t string, p Policy, c Connection, r *Run) string {
	switch r.Action {
	case "manual-upload":
		return s.uploadSelected(ctx, t, p, c, r)
	case "delete-account":
		return s.deleteSelectedAccount(ctx, p, c, r)
	case "preview", "execute", "automatic", "auto-maintain":
		return s.replenishRound(ctx, r, p, c, nil)
	case "cleanup", "auto-cleanup", "cleanup-preview":
		if t == "sub2api" {
			return s.cleanupSub2Accounts(ctx, p, c, r)
		}
	case "observe":
	default:
		return "paused"
	}
	o, items, err := s.observe(ctx, t, p, c, r)
	if err != nil {
		return code(err)
	}
	if r.Action == "observe" {
		if _, err := s.reviewCurrentReceipts(ctx, t, c, items, o, false, r); err != nil {
			r.InspectionCode = code(err)
			if errors.Is(err, errAutomaticTargetChanged) {
				return r.InspectionCode
			}
		}
		return o.Reason
	}
	preview := r.Action == "cleanup-preview"
	r.Pending, err = s.reconcile(ctx, t, c, items, o, preview, r)
	if err != nil {
		r.HTTPStatus = httpStatus(err)
		return code(err)
	}
	return s.cleanup(ctx, t, p, c, items, o, r, preview)
}

func summarizeStock(items inventory.TargetStock) *StockShortfall {
	stock := &StockShortfall{}
	stock.Total, stock.Pending, stock.Paused = items.Counts()
	return stock
}

// Numeric versions in inventory events are derived from the same immutable
// configuration identity carried in the run record.
func Version(revision string) int64 {
	if len(revision) > 15 {
		revision = revision[:15]
	}
	n, _ := strconv.ParseInt(revision, 16, 64)
	return n
}

// Recover completes only a local, bound commit. It never asks either service
// to repeat a request for a one-use grant or for a possibly delivered change.
func (s *Service) Recover(ctx context.Context, i inventory.Item) (inventory.Item, error) {
	if i.State == "save_pending" {
		return s.repo.ConfirmImport(ctx, i.ID, i.Revision)
	}
	if !validTarget(i.Target) {
		return inventory.Item{}, inventory.ErrConflict
	}
	unlock, e := s.lock(i.Target, "run")
	if e != nil {
		return inventory.Item{}, e
	}
	defer unlock()
	checked, e := s.repo.Get(ctx, i.ID)
	if e != nil {
		return inventory.Item{}, e
	}
	if checked.Revision != i.Revision {
		return inventory.Item{}, inventory.ErrConflict
	}
	i = checked
	switch i.State {
	case "claimed":
		return s.transition(i, inventory.Update{State: "available", Code: "claim_recovered"})
	case "dispatching", "upload_unknown", "deleting", "delete_unknown":
		next, err := s.repo.RecoverReceipt(ctx, i.ID, i.OperationID)
		if !errors.Is(err, inventory.ErrNotFound) {
			return next, err
		}
		if i.State == "dispatching" || i.State == "upload_unknown" {
			next, err = s.recoverRunResponse(ctx, i)
			if !errors.Is(err, inventory.ErrNotFound) {
				return next, err
			}
		} else if i.State == "deleting" || i.State == "delete_unknown" {
			next, err = s.recoverCPACleanupResponse(ctx, i)
			if !errors.Is(err, inventory.ErrNotFound) {
				return next, err
			}
		}
		// Holding the original target lease proves the writer has stopped.
		// Without a durable receipt, retain the intent as an unknown result.
		switch i.State {
		case "dispatching":
			return s.transition(i, inventory.Update{State: "upload_unknown", Code: "upload_result_unknown"})
		case "deleting":
			return s.transition(i, inventory.Update{State: "delete_unknown", Code: "delete_result_unknown"})
		}
		return checked, nil
	case "refreshing", "refresh_unknown", "refresh_save_pending":
		next, err := s.repo.RecoverRotation(ctx, i.ID, i.OperationID)
		if errors.Is(err, inventory.ErrMaterialMissing) {
			if i.State == "refreshing" {
				return s.transition(i, inventory.Update{State: "refresh_unknown", Code: "refresh_result_unknown"})
			}
			return next, inventory.ErrConflict
		}
		if err == nil && next.State == "claimed" {
			return s.transition(next, inventory.Update{State: "available", Code: "rotation_recovered"})
		}
		return next, err
	}
	return inventory.Item{}, inventory.ErrConflict
}
