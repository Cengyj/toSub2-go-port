package replenish

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tosub2-go-port/internal/accountlock"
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
	Connection func(string) Connection
	Guard      func(context.Context, inventory.Item) error
	Quality    func(context.Context, inventory.Item, map[string]any, func() error, func(string) error) (func() error, error)
	Refresh    func(context.Context, inventory.Item, map[string]any) (protocol.TokenSet, error)
	Completed  func(Run)
	Origin     string
}
type Service struct {
	root, dataRoot          string
	repo                    *inventory.Repository
	deps                    Dependencies
	mu                      sync.Mutex
	closed, started, paused bool
	life                    context.Context
	stop                    context.CancelFunc
	wg                      sync.WaitGroup
	active                  map[string]string
	inspections             sync.Map // target to immutable, file-versioned inspection index
}

func New(root string, r *inventory.Repository, d Dependencies) (*Service, error) {
	if root == "" {
		return nil, ErrStorage
	}
	s := &Service{root: filepath.Join(root, "inventory-control-v1"), dataRoot: root, repo: r, deps: d, active: map[string]string{}}
	if privatefile.EnsureDir(s.root) != nil {
		return nil, ErrStorage
	}
	for _, t := range []string{"cpa", "sub2api"} {
		if _, e := s.policy(t); e != nil {
			return nil, e
		}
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
	id, e := accountlock.DirectoryIdentity(s.root)
	if e != nil {
		return nil, ErrStorage
	}
	release, e := accountlock.Acquire("https://inventory-control.invalid", id+"/"+t+"/"+kind)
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
	if !validTarget(t) {
		return Policy{}, ErrPolicy
	}
	var envelope storedPolicy
	e := read(s.path(t, "policy"), &envelope)
	if errors.Is(e, os.ErrNotExist) {
		return DefaultPolicy(), nil
	}
	envelope.Policy.SourceScope = sourceScope(envelope.Policy.SourceScope)
	if e != nil || !envelope.Policy.valid(t) {
		return Policy{}, ErrStorage
	}
	switch envelope.Schema {
	case 1:
		// Keep the same trigger until the user edits this policy. Reads never
		// rewrite the policy or its revision, even across multiple restarts.
		if envelope.Policy.SourceScope != SourceAll || envelope.Policy.QuotaBasis != "" || envelope.Policy.ThresholdPercent > legacyMaxThreshold {
			return Policy{}, ErrStorage
		}
		envelope.Policy.ThresholdPercent *= envelope.Policy.TargetCount
		envelope.Policy.QuotaBasis = sumQuotaBasis
	case 2:
		if envelope.Policy.SourceScope != SourceAll || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, ErrStorage
		}
	case 3:
		if envelope.Policy.SourceScope != SourceProject || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, ErrStorage
		}
	case 4:
		if t != "sub2api" || envelope.Policy.GroupID != 0 || envelope.Policy.QuotaBasis != sumQuotaBasis {
			return Policy{}, ErrStorage
		}
	default:
		return Policy{}, ErrStorage
	}
	// Current Sub2API groups come from the bound service configuration.
	// Preserve old on-disk evidence until the next explicit policy save.
	envelope.Policy.GroupID = 0
	if privatefile.SyncDirectory(filepath.Dir(s.path(t, "policy"))) != nil {
		return Policy{}, ErrStorage
	}
	return envelope.Policy, nil
}
func (s *Service) Save(ctx context.Context, t string, p Policy) (Policy, error) {
	if p.QuotaBasis != sumQuotaBasis {
		return Policy{}, ErrQuotaBasis
	}
	missingScope := p.SourceScope == ""
	p.SourceScope = sourceScope(p.SourceScope)
	if !validTarget(t) || p.GroupID != 0 || !p.valid(t) {
		return Policy{}, ErrPolicy
	}
	unlock, e := s.lock(t, "policy")
	if e != nil {
		return Policy{}, e
	}
	defer unlock()
	old, e := s.policy(t)
	if e != nil {
		return Policy{}, e
	}
	if old.Revision != p.Revision {
		return Policy{}, ErrRevision
	}
	// A client predating the scope selector must preserve the saved choice.
	if missingScope {
		p.SourceScope = old.SourceScope
	}
	c := s.deps.Connection(t)
	if p.ConfigRevision != c.Revision {
		return Policy{}, ErrRevision
	}
	if (p.Enabled || p.CleanupEnabled) && !c.Configured {
		return Policy{}, ErrConnection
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
	e = commit(ctx, s.path(t, "policy"), storedPolicy{Schema: schema, Policy: p})
	return p, e
}

type Status struct {
	Policy      Policy     `json:"policy"`
	Connection  Connection `json:"connection"`
	Observation *Summary   `json:"observation"`
	LastRun     *Run       `json:"lastRun"`
	Running     bool       `json:"running"`
}

type storedObservation struct {
	Schema   int
	Revision string
	Summary  Summary
}

func (s *Service) Status(t string) (Status, error) {
	p, e := s.policy(t)
	if e != nil {
		return Status{}, e
	}
	s.mu.Lock()
	active := s.active[t]
	s.mu.Unlock()
	state := Status{Policy: p, Connection: s.deps.Connection(t), Running: active != ""}
	var last Run
	if e = read(s.path(t, "last"), &last); e == nil {
		// A previous mixed-type comparison is available in run history. Its
		// scope warning does not describe the current OAuth-only policy.
		if t != "sub2api" || !obsoleteSub2Scope(last.Code) && (last.Observation == nil ||
			last.Observation.ScopeMismatch == nil && last.PolicySnapshot != nil && last.PolicySnapshot.GroupIDs != nil) {
			state.LastRun = &last
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return state, e
	}
	var obs storedObservation
	if e = read(s.path(t, "observation"), &obs); e == nil {
		// Sub2API schema 2 observes the groups covered by the connection
		// revision. Earlier caches used a separate policy or instance scope.
		if (t != "sub2api" || obs.Schema == 2) && obs.Revision == state.Connection.Revision && sourceScope(obs.Summary.SourceScope) == p.SourceScope {
			state.Observation = displaySummary(p, obs.Summary, time.Now())
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return state, e
	}
	return state, nil
}
func (s *Service) Pause(v bool)  { s.mu.Lock(); s.paused = v; s.mu.Unlock() }
func (s *Service) Activity() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.active) }
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.stop()
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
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
	due := make(map[string]time.Time, 2)
	var revision int64 = -1
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for ctx.Err() == nil {
		if p, e := s.policy(t); e == nil {
			if revision != p.Revision {
				clear(due)
				revision = p.Revision
			}
			s.runScheduled(ctx, t, p, due)
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func (s *Service) runScheduled(ctx context.Context, target string, p Policy, due map[string]time.Time) {
	now := time.Now()
	autoDue := p.Enabled && !now.Before(due["automatic"])
	cleanupDue := p.CleanupEnabled && !now.Before(due["auto-cleanup"])
	if !autoDue && !cleanupDue {
		return
	}
	c := s.deps.Connection(target)
	if !c.Configured || c.Revision != p.ConfigRevision {
		return
	}
	for _, action := range []struct {
		name string
		due  bool
	}{{"automatic", autoDue}, {"auto-cleanup", cleanupDue}} {
		if ctx.Err() != nil || !action.due {
			continue
		}
		_, err := s.Act(ctx, target, action.name, newID(), p.Revision, c.Revision)
		// A skipped admission leaves this check due. A busy target or
		// maintenance can then clear before the next scheduler tick.
		if !errors.Is(err, ErrBusy) && !errors.Is(err, ErrPaused) && !errors.Is(err, ErrRevision) && !errors.Is(err, ErrConnection) {
			due[action.name] = time.Now().Add(time.Duration(p.IntervalMinutes) * time.Minute)
		}
	}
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
func (s *Service) current(ctx context.Context, t string, p Policy, c Connection) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	s.mu.Lock()
	paused := s.closed || s.paused
	s.mu.Unlock()
	if paused {
		return ErrPaused
	}
	latest, e := s.policy(t)
	if e != nil {
		return e
	}
	if latest.Revision != p.Revision {
		return ErrRevision
	}
	cfg := s.deps.Connection(t)
	if !cfg.Configured || cfg.Revision != c.Revision {
		return ErrRevision
	}
	return nil
}
func (s *Service) Act(parent context.Context, t, action, id string, rev int64, configRev string) (Run, error) {
	switch action {
	case "execute", "preview", "observe", "cleanup", "cleanup-preview", "automatic", "auto-cleanup":
	default:
		return Run{}, ErrPolicy
	}
	return s.run(parent, t, action, id, rev, configRev, nil)
}

func (s *Service) run(parent context.Context, t, action, id string, rev int64, configRev string, selected []inventory.Selection) (Run, error) {
	if !validTarget(t) || !ValidID(id) {
		return Run{}, ErrPolicy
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
	var r Run
	if e = read(s.runPath(t, id), &r); e == nil {
		if r.Schema != 1 || r.OperationID != id || r.Target != t {
			return Run{}, ErrStorage
		}
		if r.Action != action || r.ConfigRevision != configRev || r.PolicyRevision != rev || !slices.Equal(r.Selections, selected) {
			return Run{}, ErrRevision
		}
		if r.Code == "started" {
			r = s.interrupted(r)
		}
		return r, nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return Run{}, e
	}
	p, e := s.policy(t)
	if e != nil {
		return r, e
	}
	c := s.deps.Connection(t)
	if !c.Configured || c.Adapter == nil || t == "sub2api" && c.Sub2APIUpload == nil {
		return r, ErrConnection
	}
	manualSub2 := action == "manual-upload" && t == "sub2api"
	usesCurrentConnection := manualSub2 || action == "observe" || action == "preview" || action == "cleanup-preview"
	if c.Revision != configRev || p.Revision != rev || p.ConfigRevision != "" && p.ConfigRevision != configRev && !usesCurrentConnection {
		return r, ErrRevision
	}
	if action == "automatic" && !p.Enabled || (action == "auto-cleanup" || action == "cleanup") && !p.CleanupEnabled {
		return r, ErrPaused
	}
	// The per-operation lease lets readers in other processes distinguish an
	// active journal from a crashed owner without acquiring the target run lock.
	releaseOperation, e := s.lock(t, "operation/"+id)
	if e != nil {
		return r, e
	}
	defer releaseOperation()
	r = Run{Schema: 1, OperationID: id, Target: t, Action: action, At: time.Now().UTC(), PolicyRevision: rev, ConfigRevision: c.Revision, Code: "started"}
	if action == "manual-upload" {
		r.Selections = slices.Clone(selected)
		r.Planned = len(selected)
		r.Results = make([]UploadResult, len(selected))
		for n, selection := range selected {
			r.Results[n] = UploadResult{ID: selection.ID, State: "not_attempted", Code: "not_attempted"}
		}
	} else {
		r.PolicySnapshot = &RunPolicy{
			SourceScope:  p.SourceScope,
			CountEnabled: p.CountEnabled, TargetCount: p.TargetCount,
			QuotaEnabled: p.QuotaEnabled, ThresholdPercent: p.ThresholdPercent,
			RoundLimit: p.RoundLimit, TotalLimit: p.TotalLimit,
			CooldownMinutes: p.CooldownMinutes, CleanupLimit: p.CleanupLimit,
		}
		if t == "sub2api" {
			r.PolicySnapshot.GroupIDs = append([]int{}, c.Sub2APIUpload.GroupIDs...)
		}
	}
	if e = commit(ctx, s.runPath(t, id), r); e != nil {
		return r, e
	}
	// A management rejection fences every subsequent scheduled mutation.
	// A successful explicit observation or a new saved connection clears it.
	var denied string
	denialPath := s.path(t, "management-denied")
	denialErr := read(denialPath, &denied)
	fenceCode, fenceRevision, _ := strings.Cut(denied, "/")
	if fenceRevision == "" {
		// The initial file format only stored the revision of a rejected key.
		fenceCode, fenceRevision = "management_denied", denied
	}
	legacyScopeFence := t == "sub2api" && obsoleteSub2Scope(fenceCode)
	if denialErr != nil && !errors.Is(denialErr, os.ErrNotExist) {
		r.Code = "local_commit_pending"
	} else if denied != "" && !targetBlocked(fenceCode) && !legacyScopeFence {
		r.Code = "local_commit_pending"
	} else if fenceRevision == c.Revision && action != "observe" && !legacyScopeFence {
		r.Code = fenceCode
	} else {
		r.Code = s.perform(ctx, t, p, c, &r)
		deniedNow := targetBlocked(r.Code)
		clearFence := denied != "" && (legacyScopeFence || action == "observe" &&
			r.Observation != nil && r.Observation.Complete && r.Code == r.Observation.Reason)
		if deniedNow || clearFence {
			next := ""
			if deniedNow {
				next = r.Code + "/" + c.Revision
			}
			if err := commit(context.WithoutCancel(ctx), denialPath, next); err != nil {
				return r, err
			}
		}
	}
	r.FinishedAt = time.Now().UTC()
	r.Remaining = max(0, r.Planned-r.Dispatched-r.CleanupDispatched)
	// Completing an already sent operation is local work even after cancellation.
	finish, end := context.WithTimeout(context.Background(), 10*time.Second)
	defer end()
	if e = commit(finish, s.runPath(t, id), r); e != nil {
		return r, e
	}
	if e = commit(finish, s.path(t, "last"), r); e != nil {
		return r, e
	}
	if s.deps.Completed != nil {
		s.deps.Completed(r)
	}
	return r, nil
}

func targetBlocked(code string) bool {
	return code == "management_denied" || code == "management_locked"
}

func obsoleteSub2Scope(code string) bool {
	return code == "management_scope_unconfirmed" || code == "scoped_ops_required" || code == "scoped_dispatch_scope_unconfirmed"
}
func code(e error) string {
	switch {
	case errors.Is(e, remote.ErrScopedIdentity):
		return "scoped_identity_unavailable"
	case errors.Is(e, remote.ErrManagementLocked):
		return "management_locked"
	case errors.Is(e, remote.ErrManagementDenied):
		return "management_denied"
	case errors.Is(e, ErrPaused), errors.Is(e, context.Canceled):
		return "paused"
	case errors.Is(e, ErrRevision):
		return "revision_changed"
	case errors.Is(e, errTotalLimit):
		return "total_limit"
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
	case errors.Is(e, remote.ErrConflict):
		return "identity_conflict"
	case errors.Is(e, ErrStorage), errors.Is(e, inventory.ErrUncertain):
		return "local_commit_pending"
	case errors.Is(e, remote.ErrUnsent):
		return "upload_unsent"
	default:
		return "observation_failed"
	}
}
func (s *Service) observe(ctx context.Context, t string, p Policy, c Connection, r *Run) (Summary, []inventory.Item, error) {
	if p.SourceScope == SourceProject {
		ctx = remote.WithProjectSources(ctx)
	}
	obs, e := c.Adapter.Observe(ctx)
	var items []inventory.Item
	var inventoryErr error
	if e == nil && obs.Complete {
		items, inventoryErr = s.repo.Snapshot(ctx)
		if p.SourceScope == SourceProject {
			if inventoryErr != nil {
				obs, e = remote.Observation{ObservedAt: obs.ObservedAt}, ErrProjectUploads
			} else {
				obs, e = s.scopeObservation(ctx, t, p, c, obs, items)
			}
		}
	} else if p.SourceScope == SourceProject {
		// An incomplete listing has no verified source membership.
		obs = remote.Observation{ObservedAt: obs.ObservedAt}
	}
	v := Evaluate(p, obs, time.Now())
	if e != nil {
		v.Complete = false
		v.CountComplete = false
		v.QuotaComplete = false
		v.CountLow, v.QuotaLow = false, false
		v.Reason = code(e)
	}
	if !v.Complete && e == nil {
		e = remote.ErrIncomplete
	}
	if v.At.IsZero() {
		v.At = time.Now().UTC()
	}
	schema := 1
	if t == "sub2api" {
		schema = 2
	}
	if err := commit(ctx, s.path(t, "observation"), storedObservation{Schema: schema, Revision: c.Revision, Summary: v}); err != nil {
		return v, nil, err
	}
	compact := v
	compact.Records = nil
	if r.Observation == nil {
		r.InitialObservation = &compact
	}
	r.Observation = &compact
	if e == nil && inventoryErr != nil {
		e = inventory.ErrUnavailable
	}
	if e == nil && (r.Action == "automatic" || r.Action == "auto-cleanup") {
		if e = s.current(ctx, t, p, c); e == nil {
			if err := s.recordAutoInspections(ctx, t, c, items, v); err != nil {
				r.InspectionCode = "inspection_write_failed"
			}
		}
	}
	return v, items, e
}
func (s *Service) perform(ctx context.Context, t string, p Policy, c Connection, r *Run) string {
	if r.Action == "manual-upload" && t == "sub2api" {
		if writer, ok := c.Adapter.(manualCreator); ok {
			return s.uploadSelected(ctx, t, p, c, r, Summary{}, writer)
		}
	}
	o, rows, e := s.observe(ctx, t, p, c, r)
	if e != nil {
		return code(e)
	}
	preview := r.Action == "preview" || r.Action == "cleanup-preview"
	pending, e := s.reconcile(ctx, t, c, rows, o, preview)
	if e != nil {
		return code(e)
	}
	r.Pending = pending
	if r.Action == "observe" {
		return o.Reason
	}
	if r.Action == "manual-upload" {
		if r.Pending > 0 && o.IdentitiesRedacted {
			return "verification_pending"
		}
		if o.IdentitiesRedacted && len(o.Records) != 0 {
			return "scoped_identity_unavailable"
		}
		// Named uploads do not consume an estimated deficit. A pending item
		// from another run is still globally fenced by the inventory journal.
		r.Pending = 0
		return s.uploadSelected(ctx, t, p, c, r, o, nil)
	}
	if r.Action == "cleanup" || r.Action == "auto-cleanup" || r.Action == "cleanup-preview" {
		return s.cleanup(ctx, t, p, c, rows, o, r, preview)
	}
	r.Trigger = o.Reason
	if pending > 0 {
		return "verification_pending"
	}
	for step := 0; o.CountLow || o.QuotaLow; step++ {
		if o.IdentitiesRedacted && len(o.Records) != 0 {
			return "scoped_identity_unavailable"
		}
		if step >= p.RoundLimit {
			return "round_limit"
		}
		if len(o.Records) >= p.TotalLimit {
			return "total_limit"
		}
		if step == 0 && p.CooldownMinutes > 0 {
			var last time.Time
			e := read(s.path(t, "dispatch-time"), &last)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return code(e)
			}
			if time.Since(last) < time.Duration(p.CooldownMinutes)*time.Minute {
				return "cooldown"
			}
		}
		need := 1
		if o.CountLow {
			need = max(need, p.TargetCount-o.Normal)
		}
		limit := min(need, p.RoundLimit-step, p.TotalLimit-len(o.Records))
		// The scoped projection cannot check independence after the first
		// saved OAuth account appears. Preview only the observable next step.
		if o.IdentitiesRedacted {
			limit = 1
		}
		if preview {
			if !s.repo.Available() {
				return "inventory_unavailable"
			}
			r.Planned = previewCount(t, p, rows, o, limit)
			switch {
			case r.Planned == 0:
				return "inventory_empty"
			case r.Planned < limit:
				return "inventory_limited"
			default:
				return "plan_ready"
			}
		}
		r.Planned = max(r.Planned, r.Dispatched+limit)
		if e := s.current(ctx, t, p, c); e != nil {
			return code(e)
		}
		i, err := s.repo.Claim(ctx, t, c.BaseURL, c.Version, p.Revision, newID(), p.RefreshEnabled)
		if err != nil {
			return code(err)
		}
		result := s.dispatch(ctx, t, p, c, o, r, i, nil)
		if result != "" {
			return result
		}
		o, rows, e = s.observe(ctx, t, p, c, r)
		if e != nil {
			return code(e)
		}
		r.Pending, e = s.reconcile(ctx, t, c, rows, o, false)
		if e != nil {
			return code(e)
		}
		if r.Pending > 0 {
			return "verification_pending"
		}
	}
	return o.Reason
}

func previewCount(t string, p Policy, items []inventory.Item, o Summary, limit int) int {
	emails := make(map[string]bool, len(o.Records))
	identities := make(map[[2]string]bool, len(o.Records))
	for _, rr := range o.Records {
		emails[strings.ToLower(rr.Email)] = true
		identities[[2]string{rr.UserID, rr.AccountID}] = true
	}
	now := time.Now()
	count := 0
	for _, item := range items {
		if item.CanPlan(t, p.RefreshEnabled, now) && !emails[strings.ToLower(item.Email)] && !identities[[2]string{item.UserID, item.Workspace}] {
			count++
			if count == limit {
				break
			}
		}
	}
	return count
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
		return s.repo.ConfirmImport(ctx, i.ID)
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
	if e != nil || checked.Revision != i.Revision {
		return inventory.Item{}, inventory.ErrConflict
	}
	switch i.State {
	case "dispatching", "upload_unknown", "deleting", "delete_unknown":
		next, e := s.repo.RecoverReceipt(ctx, i.ID, i.OperationID)
		if errors.Is(e, inventory.ErrNotFound) {
			e = inventory.ErrConflict
		}
		return next, e
	case "refreshing", "refresh_unknown", "refresh_save_pending":
		next, e := s.repo.RecoverRotation(ctx, i.ID, i.OperationID)
		if errors.Is(e, inventory.ErrMaterialMissing) {
			return next, inventory.ErrConflict
		}
		if e == nil && next.State == "claimed" {
			return s.transition(next, inventory.Update{State: "available", Code: "rotation_recovered"})
		}
		return next, e
	}
	return inventory.Item{}, inventory.ErrConflict
}
