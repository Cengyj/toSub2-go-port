package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/sub2api"
)

func (s *Server) monitorFile() string {
	if s.cfg.OutputRoot == "" {
		return ""
	}
	return filepath.Join(s.cfg.OutputRoot, "sub2api-monitor.json")
}
func monitorCredentialID(base string) string {
	return "sub2api-monitor-" + sub2api.BackendIdentity(base)
}

// A key rotation is prepared under a new reference so a failed policy commit
// cannot replace the key still named by the previous configuration. Retain
// both references after an uncertain commit; neither authorizes remote replay.
func (s *Server) saveMonitorKey(ctx context.Context, base, key string) (string, error) {
	if s.monitorVault == nil {
		return "", errors.New("Sub2API API key secure credential service is unavailable")
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", errors.New("Sub2API credential reference could not be generated")
	}
	reference := monitorCredentialID(base) + "-" + hex.EncodeToString(nonce)
	credentialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	expected := credentials.Credentials{Password: key}
	if err := credentials.SaveContext(credentialCtx, s.monitorVault, reference, expected); err != nil {
		return "", errors.New("Sub2API API key could not be saved by the secure credential service")
	}
	actual, err := credentials.LoadContext(credentialCtx, s.monitorVault, reference)
	if err != nil || !credentials.EqualReadback(actual, expected) {
		return "", errors.New("Sub2API API key could not be verified in the secure credential service")
	}
	return reference, nil
}

func (s *Server) initializeMonitor() {
	defer func() { s.updateAutoRepairPolicy() }()
	s.monitorWake = make(chan struct{}, 1)
	s.monitorKeyPersistent, s.monitorUncertain = false, false
	s.inventorySub2Ref = ""
	if s.cfg.OutputRoot != "" && s.monitorVault == nil {
		if vault, err := credentials.NewSecureFileStore(filepath.Join(s.cfg.OutputRoot, "credentials")); err == nil {
			s.monitorVault = vault
		}
	}
	s.monitor = sub2api.NewMonitorService(nil, sub2api.MonitorConfig{
		Interval:           monitorDuration("SUB2API_MONITOR_INTERVAL_MS", 5*time.Minute, time.Second),
		Cooldown:           monitorDuration("SUB2API_AUTO_REPAIR_COOLDOWN_MS", 5*time.Minute, 0),
		CooldownConfigured: true,
	}, sub2api.MonitorHooks{}, s.monitorFile())
	saved := s.monitor.Configuration()
	cfg := sub2api.Config{BaseURL: saved.BaseURL, GroupIDs: saved.GroupIDs, ExcludedPlanTypes: saved.ExcludedPlanTypes, CodexFingerprintMode: saved.CodexFingerprintMode, OpenAIRequestTimezone: saved.OpenAIRequestTimezone}
	if s.monitor.LoadError() != nil {
		s.monitorConfig, s.monitorUncertain = cfg, true
		return
	}
	enabled := saved.Enabled
	_, err := os.Stat(s.monitorFile())
	if os.IsNotExist(err) || s.monitorFile() == "" {
		cfg.BaseURL = strings.TrimSpace(os.Getenv("SUB2API_BASE_URL"))
		enabled = cfg.BaseURL != "" && strings.TrimSpace(os.Getenv("SUB2API_ADMIN_API_KEY")) != ""
	}
	loadWarning := ""
	if cfg.BaseURL != "" && s.monitorVault != nil {
		reference := saved.CredentialRef
		if saved.Version == 1 {
			reference = monitorCredentialID(cfg.BaseURL)
		}
		if reference != "" {
			secret, err := s.smsVaultLoad(reference)
			if err == nil && secret.Password != "" {
				cfg.APIKey = secret.Password
				s.monitorKeyPersistent = true
				s.inventorySub2Ref = saved.CredentialRef
			} else if saved.CredentialRef != "" {
				loadWarning = "Sub2API 管理密钥无法读取，原配置引用保留；请恢复安全存储或重新保存连接配置"
			}
		}
	} else if saved.CredentialRef != "" {
		loadWarning = "Sub2API 管理密钥的安全存储不可用，原配置引用保留"
	}
	if key := strings.TrimSpace(os.Getenv("SUB2API_ADMIN_API_KEY")); key != "" {
		if cfg.APIKey != key {
			s.inventorySub2Ref = ""
		}
		cfg.APIKey = key
		s.monitorKeyPersistent = true
	}
	legacyKey := s.monitor.TakeLegacyAPIKey()
	migrationWarning := ""
	if legacyKey != "" {
		if cfg.APIKey == "" {
			cfg.APIKey = legacyKey
		}
		if reference, err := s.saveMonitorKey(context.Background(), cfg.BaseURL, cfg.APIKey); err == nil {
			saved.Version, saved.CredentialRef = 2, reference
			s.monitorKeyPersistent = true
			s.inventorySub2Ref = reference
		} else {
			migrationWarning = "旧监控 API Key 尚未确认迁入安全存储，原文件已保留；自动巡检暂停，请恢复安全存储后重新保存连接配置"
			s.monitorUncertain = true
		}
	}
	s.monitorConfig = cfg
	// Persisted enabled state is preserved when credentials are unavailable;
	// checks report the missing key without performing unauthenticated requests.
	if cfg.APIKey == "" {
		if loadWarning != "" {
			s.monitor.SetOperationalError(loadWarning)
		}
		return
	}
	mc := saved
	mc.BaseURL, mc.GroupIDs, mc.Enabled = cfg.BaseURL, cfg.GroupIDs, enabled
	mc.OpenAIRequestTimezone = cfg.OpenAIRequestTimezone
	mc.Interval = monitorDuration("SUB2API_MONITOR_INTERVAL_MS", 5*time.Minute, time.Second)
	mc.Cooldown = monitorDuration("SUB2API_AUTO_REPAIR_COOLDOWN_MS", 5*time.Minute, 0)
	mc.CooldownConfigured = true
	configure := s.monitor.Configure
	// A restored v2 record already has its durable credential binding. Loading
	// it only assembles runtime defaults and must not rewrite check history,
	// updatedAt or unknown fields before maintenance admission is initialized.
	// Legacy plaintext migration still commits only after protected readback.
	if migrationWarning != "" || saved.Version == 2 && legacyKey == "" {
		configure = s.monitor.ConfigureRuntime
	}
	if err := configure(sub2api.New(cfg), mc, s.monitorHooks(cfg)); err != nil {
		s.inventorySub2Ref = ""
		if legacyKey != "" {
			s.monitorUncertain = true
		}
		if s.logger != nil {
			s.logger.Warn("Sub2API monitor configuration could not be loaded")
		}
	}
	if migrationWarning != "" {
		s.monitor.SetOperationalError(migrationWarning)
	}
}

var monitorDecimalNumber = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// Match the legacy readDurationEnv Number(raw) contract: an unset or exactly
// empty value uses the default, whitespace is zero, and invalid/below-minimum
// numbers use the default rather than being clamped to the minimum.
func monitorDuration(name string, fallback, minimum time.Duration) time.Duration {
	raw, exists := os.LookupEnv(name)
	if !exists || raw == "" {
		return fallback
	}
	// ECMAScript whitespace, including BOM, differs from Go's Unicode IsSpace.
	value := strings.Trim(raw, "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff")
	milliseconds := float64(0)
	var err error
	if value != "" {
		if len(value) > 2 && value[0] == '0' && strings.ContainsAny(value[1:2], "xXoObB") {
			base := 16
			switch value[1] {
			case 'o', 'O':
				base = 8
			case 'b', 'B':
				base = 2
			}
			var parsed uint64
			parsed, err = strconv.ParseUint(value[2:], base, 64)
			milliseconds = float64(parsed)
		} else if monitorDecimalNumber.MatchString(value) {
			milliseconds, err = strconv.ParseFloat(value, 64)
		} else {
			return fallback
		}
	}
	nanoseconds := milliseconds * float64(time.Millisecond)
	if err != nil || math.IsNaN(milliseconds) || math.IsInf(milliseconds, 0) || milliseconds < float64(minimum)/float64(time.Millisecond) || nanoseconds >= float64(math.MaxInt64) {
		return fallback
	}
	return time.Duration(nanoseconds)
}

func monitorPublicMinutes(value time.Duration) float64 {
	return math.Max(1, math.Round(value.Minutes()))
}

func monitorPublicCooldownMinutes(value time.Duration) float64 {
	if value == 0 {
		return 0
	}
	return monitorPublicMinutes(value)
}
func (s *Server) configureMonitor(cfg sub2api.Config, enabled, saveKey bool) error {
	return s.configureMonitorContext(context.Background(), cfg, enabled, saveKey)
}

func (s *Server) configureMonitorContext(ctx context.Context, cfg sub2api.Config, enabled, saveKey bool, inventoryOptions ...*sub2api.UploadOptions) error {
	cfg.GroupIDs = append([]int(nil), cfg.GroupIDs...)
	cfg.ExcludedPlanTypes = sub2api.NormalizeExcludedPlanTypes(cfg.ExcludedPlanTypes)
	timezone, err := sub2api.NormalizeOpenAIRequestTimezone(cfg.OpenAIRequestTimezone)
	if err != nil {
		return err
	}
	cfg.OpenAIRequestTimezone = timezone
	if cfg.BaseURL != "" {
		base, err := sub2api.ValidateBaseURL(cfg.BaseURL)
		if err != nil {
			return err
		}
		cfg.BaseURL = base
	}
	if enabled && (cfg.BaseURL == "" || cfg.APIKey == "") {
		return errors.New("Sub2API URL and API key are required")
	}
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	if s.monitor.Running() || s.monitorCheckActive {
		return errors.New("Sub2API monitor check already running")
	}
	persistent := s.monitorKeyPersistent && cfg.BaseURL == s.monitorConfig.BaseURL && cfg.APIKey == s.monitorConfig.APIKey
	mc := s.monitor.Configuration()
	verifiedRef := s.inventorySub2Ref
	if cfg.BaseURL != s.monitorConfig.BaseURL {
		mc.InventoryUploadOptions = nil
	}
	if len(inventoryOptions) > 0 {
		mc.InventoryUploadOptions = inventoryOptions[0].Clone()
	}
	if cfg.BaseURL != s.monitorConfig.BaseURL || cfg.APIKey != s.monitorConfig.APIKey {
		verifiedRef = ""
		mc.Version, mc.CredentialRef = 2, ""
	}
	if (saveKey || s.monitor.NeedsCredentialMigration()) && cfg.APIKey != "" {
		reference, err := s.saveMonitorKey(ctx, cfg.BaseURL, cfg.APIKey)
		if err != nil {
			return err
		}
		mc.Version, mc.CredentialRef = 2, reference
		verifiedRef = reference
		persistent = true
	} else if verifiedRef == "" && mc.CredentialRef != "" && s.monitorVault != nil {
		// A previous policy write may have reached disk without a confirmed
		// flush. Rebind only if this explicit save uses that exact stored key.
		readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		secret, err := credentials.LoadContext(readCtx, s.monitorVault, mc.CredentialRef)
		cancel()
		if err == nil && secret.Password != "" && cfg.APIKey == secret.Password {
			verifiedRef = mc.CredentialRef
		}
	}
	mc.CodexFingerprintMode = cfg.CodexFingerprintMode
	mc.OpenAIRequestTimezone = cfg.OpenAIRequestTimezone
	mc.Enabled, mc.BaseURL, mc.GroupIDs = enabled, cfg.BaseURL, cfg.GroupIDs
	mc.ExcludedPlanTypes = cfg.ExcludedPlanTypes
	configure := s.monitorConfigure
	if configure == nil {
		configure = s.monitor.Configure
	}
	configureErr := configure(sub2api.New(cfg), mc, s.monitorHooks(cfg))
	if configureErr != nil && !errors.Is(configureErr, privatefile.ErrDurabilityUncertain) {
		return configureErr
	}
	s.monitorConfig, s.monitorKeyPersistent = cfg, persistent
	s.inventorySub2Ref = verifiedRef
	if configureErr != nil {
		s.inventorySub2Ref = ""
	}
	// A visible but unconfirmed connection replacement must not keep using
	// automatic repair in shared mode. A successful connection save clears it.
	s.monitorUncertain = s.poolMonitorGate.Load() != nil && errors.Is(configureErr, privatefile.ErrDurabilityUncertain)
	if gate := s.poolMonitorGate.Load(); s.monitorUncertain && gate != nil && gate.Target == "sub2api" {
		s.poolMonitorGate.Store(&poolMonitorGate{})
	}
	s.updateAutoRepairPolicy()
	if s.monitorUncertain {
		s.jobs.InvalidateQueuedAutoRepairs()
	}
	// Configuration wakeups replace the current schedule. Publish its new
	// deadline only after the scheduler has armed the replacement timer. A
	// durability error still published a visible policy, so it needs the same
	// wakeup even though the caller must be told that storage is uncertain.
	s.monitorNextCheckAt = nil
	select {
	case s.monitorWake <- struct{}{}:
	default:
	}
	return configureErr
}

// Called during initialization or with monitorMu held, after configuration has
// been committed. The scheduler only receives non-secret policy fields.
func (s *Server) updateAutoRepairPolicy() {
	if s.monitor == nil || s.jobs == nil {
		return
	}
	cfg := s.monitor.Configuration()
	s.jobs.SetAutoRepairPolicy(jobs.AutoRepairPolicy{
		Enabled:           cfg.Enabled && !s.monitorClosed && !s.monitorUncertain && s.monitorConfig.APIKey != "" && s.poolMonitorAllows("sub2api"),
		Backend:           sub2api.BackendIdentity(cfg.BaseURL),
		ExcludedPlanTypes: cfg.ExcludedPlanTypes,
	})
}
func (s *Server) publicMonitorState() map[string]any {
	s.monitorMu.Lock()
	cfg, persistent, active, uncertain := s.monitorConfig, s.monitorKeyPersistent, s.monitorCheckActive, s.monitorUncertain
	var next *time.Time
	if s.monitorDone != nil && s.monitorNextCheckAt != nil {
		value := *s.monitorNextCheckAt
		next = &value
	}
	s.monitorMu.Unlock()
	st, mc := s.monitor.PublicState(), s.monitor.Configuration()
	persistence := "memory_only"
	if persistent {
		persistence = "secure_or_environment"
	}
	configurationError := ""
	if uncertain {
		configurationError = "Sub2API 连接配置未确认，自动巡检已暂停；请核对存储后重新保存 Sub2API 服务配置"
	}
	if !st.Enabled || uncertain {
		next = nil
	}
	return map[string]any{"configurationError": configurationError, "uncertain": uncertain, "enabled": st.Enabled, "running": s.monitor.Running() || active, "configured": cfg.BaseURL != "" && cfg.APIKey != "" && !uncertain, "baseUrl": st.BaseURL, "groupIds": st.GroupIDs, "excludedPlanTypes": st.ExcludedPlanTypes, "openaiRequestTimezone": st.OpenAIRequestTimezone, "intervalMinutes": monitorPublicMinutes(mc.Interval), "cooldownMinutes": monitorPublicCooldownMinutes(mc.Cooldown), "lastResult": st.LastResult, "lastError": st.LastError, "lastCheckAt": st.LastCheckAt, "nextCheckAt": next, "credentialPersistence": persistence}
}
func (s *Server) StartMonitor(parent context.Context) {
	s.monitorMu.Lock()
	closed := s.monitorClosed
	s.monitorMu.Unlock()
	if closed {
		return
	}
	s.stopMonitor()
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	s.monitorMu.Lock()
	if s.monitorClosed {
		s.monitorMu.Unlock()
		cancel()
		return
	}
	s.monitorCancel, s.monitorDone = cancel, done
	// Startup already performs an immediate pass with the latest policy.
	// Configuration wakeups queued before this scheduler existed are stale.
	select {
	case <-s.monitorWake:
	default:
	}
	s.monitorMu.Unlock()
	go func() {
		defer close(done)
		defer s.clearMonitorDeadline(done)
		s.monitorOnce(ctx)
		timer := time.NewTimer(time.Hour)
		timer.Stop()
		defer timer.Stop()
		s.resetMonitorTimer(ctx, done, timer)
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.monitorWake:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				s.clearMonitorDeadline(done)
				s.monitorOnce(ctx)
				s.resetMonitorTimer(ctx, done, timer)
			case <-timer.C:
				s.clearMonitorDeadline(done)
				s.monitorOnce(ctx)
				s.resetMonitorTimer(ctx, done, timer)
			}
		}
	}()
	s.startCPAMonitor(parent)
}
func (s *Server) stopMonitor() {
	s.stopCPAMonitor()
	s.monitorMu.Lock()
	cancel, done := s.monitorCancel, s.monitorDone
	s.monitorCancel, s.monitorDone = nil, nil
	s.monitorNextCheckAt = nil
	s.monitorMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Server) clearMonitorDeadline(done chan struct{}) {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	if s.monitorDone == done {
		s.monitorNextCheckAt = nil
	}
}

func (s *Server) resetMonitorTimer(ctx context.Context, done chan struct{}, timer *time.Timer) {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	cfg := s.monitor.Configuration()
	deadline := time.Now().UTC().Add(cfg.Interval)
	timer.Reset(cfg.Interval)
	if s.monitorDone != done {
		return
	}
	s.monitorNextCheckAt = nil
	if cfg.Enabled && !s.monitorUncertain && s.poolMonitorAllows("sub2api") && ctx.Err() == nil {
		s.monitorNextCheckAt = &deadline
	}
}

func (s *Server) monitorOnce(ctx context.Context) {
	if s.monitor.Configuration().Enabled {
		_, _ = s.monitorCheck(ctx, "timer")
	}
}
func (s *Server) monitorCheck(ctx context.Context, trigger string) (sub2api.MonitorSummary, error) {
	release, err := s.maintenance.Enter()
	if err != nil {
		return sub2api.MonitorSummary{}, err
	}
	defer release()
	s.monitorMu.Lock()
	if !s.poolMonitorAllows("sub2api") || s.monitorClosed || s.monitorUncertain || !s.monitor.Configuration().Enabled {
		s.monitorMu.Unlock()
		return sub2api.MonitorSummary{}, errPoolMonitorInactive
	}
	if s.monitorCheckActive || s.monitor.Running() {
		s.monitorMu.Unlock()
		return sub2api.MonitorSummary{}, errPoolMonitorBusy
	}
	s.monitorCheckActive = true
	s.monitorMu.Unlock()
	defer func() { s.monitorMu.Lock(); s.monitorCheckActive = false; s.monitorMu.Unlock() }()
	// A pass may perform several sequential remote updates and account pages.
	// Each Sub2API HTTP request owns its timeout, as in the legacy console;
	// the caller still controls cancellation and an explicit overall deadline.
	s.syncOutputs(ctx, true)
	if err := ctx.Err(); err != nil {
		return sub2api.MonitorSummary{}, err
	}
	return s.monitor.Check(ctx, trigger)
}
func (s *Server) monitorHooks(cfg sub2api.Config) sub2api.MonitorHooks {
	checkOwnership := func(ctx context.Context, email string, accounts []sub2api.RemoteAccount) error {
		ids := make([]string, 0, len(accounts))
		for _, row := range accounts {
			ids = append(ids, strconv.FormatInt(row.ID, 10))
		}
		return application.CheckInventoryOwnership(ctx, s.inventory, "sub2api", cfg.BaseURL, email, ids...)
	}
	backend := sub2api.BackendIdentity(cfg.BaseURL)
	return sub2api.MonitorHooks{
		LocalPlanType: func(_ context.Context, email string) string {
			if job, ok := s.jobs.FindByEmail(email); ok {
				return accountplan.Normalize(job.PlanType)
			}
			return "unknown"
		},
		Evaluate: func(ctx context.Context, email string, accounts []sub2api.RemoteAccount) (sub2api.RepairDecision, error) {
			if err := checkOwnership(ctx, email, accounts); err != nil {
				return sub2api.RepairDecision{Action: sub2api.ActionIneligible, Reason: err.Error()}, nil
			}
			job, ok := s.jobs.FindByEmail(email)
			if !ok {
				return sub2api.RepairDecision{Action: sub2api.ActionMissing}, nil
			}
			if autoRepairPlanExcluded(job, accounts, cfg.ExcludedPlanTypes) {
				return sub2api.RepairDecision{Action: sub2api.ActionExcluded}, nil
			}
			if err := autoRepairAuthorizationCompatible(job, accounts); err != nil {
				return sub2api.RepairDecision{Action: sub2api.ActionIneligible, Reason: err.Error()}, nil
			}
			decision := func(action sub2api.RepairAction) sub2api.RepairDecision {
				return sub2api.RepairDecision{Action: action, ClearPermanent: !job.AutoRepairBlocked && job.Status == jobs.StatusSucceeded && job.ResultSaved}
			}
			if job.AutoRepairBlocked {
				return decision(sub2api.ActionBlocked), nil
			}
			if job.AutoRepairSyncPaused || job.RecoveryPaused {
				return decision(sub2api.ActionIneligible), nil
			}
			if job.Status == jobs.StatusQueued || isActiveStatus(job.Status) {
				return decision(sub2api.ActionBusy), nil
			}
			if len(job.AutoRepairPendingAccountIDs) > 0 && job.ResultSaved && job.Status == jobs.StatusSucceeded {
				return decision(sub2api.ActionBusy), nil
			}
			if cooldown := s.monitor.Configuration().Cooldown; cooldown > 0 && job.AutoRepairLastAttemptAt != nil && time.Since(*job.AutoRepairLastAttemptAt) < cooldown {
				return decision(sub2api.ActionCooldown), nil
			}
			if !job.LastAuthAutomated {
				return decision(sub2api.ActionIneligible), nil
			}
			input, _ := s.jobs.InputCopy(job.ID)
			password, _ := input["password"].(string)
			mail, _ := input["mailApiUrl"].(string)
			totp, _ := input["totpSecret"].(string)
			if saved, err := s.jobs.LoadCredentialsContext(ctx, job.ID); err == nil {
				if password == "" {
					password = saved.Password
				}
				if mail == "" {
					mail = saved.MailAPIURL
				}
				if totp == "" {
					totp = saved.TOTPSecret
				}
			}
			if eligible, _ := repairEligibility(job, password != "", mail != "", totp != ""); !eligible {
				return decision(sub2api.ActionIneligible), nil
			}
			if (job.TOTPKnownEnabled && totp == "") || job.SecurityCheckRequired {
				return decision(sub2api.ActionIneligible), nil
			}
			return decision(sub2api.ActionStart), nil
		},
		StartRepair: func(ctx context.Context, email string, accounts []sub2api.RemoteAccount) error {
			if err := checkOwnership(ctx, email, accounts); err != nil {
				return err
			}
			job, ok := s.jobs.FindByEmail(email)
			if !ok {
				return errors.New("local task not found")
			}
			// Recheck immediately before queueing, including updated local plan
			// metadata since Evaluate. Manual relogin never calls this hook.
			if autoRepairPlanExcluded(job, accounts, cfg.ExcludedPlanTypes) {
				return sub2api.ErrPlanExcluded
			}
			if err := autoRepairAuthorizationCompatible(job, accounts); err != nil {
				return err
			}
			ids := []int{}
			plans := []string{}
			seen := map[int]bool{}
			for _, account := range accounts {
				plans = append(plans, account.PlanType)
				id := int(account.ID)
				if id > 0 && !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
			_, err := s.jobs.QueueAutoRepair(job.ID, ids, backend, plans...)
			return err
		},
		RetryPending: func(ctx context.Context) (int, error) {
			updated := 0
			var lastErr error
			for _, job := range consoleJobs(s.jobs.List()) {
				if ctx.Err() != nil {
					return updated, ctx.Err()
				}
				if job.AutoRepairBlocked || job.AutoRepairSyncPaused {
					continue
				}
				if job.Status != jobs.StatusSucceeded || !job.ResultSaved || len(job.AutoRepairPendingAccountIDs) == 0 || (job.AutoRepairBackend != backend && job.AutoRepairBackend != cfg.BaseURL) {
					continue
				}
				if accountplan.Normalize(job.PlanType) != "unknown" && sub2api.PlanExcluded(job.PlanType, cfg.ExcludedPlanTypes) {
					if _, err := s.jobs.PauseAutoRepairTransfer(job, excludedAutoRepairTransferReason); err != nil {
						lastErr = err
					}
					continue
				}
				// Failed transfers respect the cooldown; freshly completed authorization
				// is sent immediately, including after a process restart.
				if cooldown := s.monitor.Configuration().Cooldown; cooldown > 0 && job.AutoRepairLastError != "" && job.AutoRepairLastAttemptAt != nil && time.Since(*job.AutoRepairLastAttemptAt) < cooldown {
					continue
				}
				n, err := s.syncRepairOutput(ctx, cfg, job)
				updated += n
				if err != nil {
					lastErr = err
				}
			}
			return updated, lastErr
		},
		PausedPending: func(_ context.Context) int {
			n := 0
			for _, job := range consoleJobs(s.jobs.List()) {
				if job.Status == jobs.StatusSucceeded && job.ResultSaved && len(job.AutoRepairPendingAccountIDs) > 0 && job.AutoRepairSkippedReason != "" && (job.AutoRepairBackend == backend || job.AutoRepairBackend == cfg.BaseURL) {
					n++
				}
			}
			return n
		},
	}
}

func autoRepairAuthorizationCompatible(job *jobs.Job, accounts []sub2api.RemoteAccount) error {
	localMethod, err := jobs.NormalizeAuthorizationMethod(job.AuthorizationMethod)
	if err != nil {
		return err
	}
	for _, account := range accounts {
		remoteMethod, err := jobs.AuthorizationMethodForClientIdentity(account.Credentials, account.Extra)
		if err != nil {
			return err
		}
		if remoteMethod != "" && remoteMethod != localMethod {
			return errors.New("本地与 Sub2API 账号的授权方式不一致，请手动选择授权方式后同步")
		}
	}
	return nil
}

func autoRepairPlanExcluded(job *jobs.Job, accounts []sub2api.RemoteAccount, excluded []string) bool {
	plans := make([]string, 0, len(accounts))
	for _, account := range accounts {
		plans = append(plans, account.PlanType)
	}
	return sub2api.AutomaticRepairPlanExcluded(job.PlanType, plans, excluded)
}

const excludedAutoRepairTransferReason = "账号套餐命中排除规则，自动回传已暂停；授权已保存，可手动同步或取消套餐排除后恢复"

func (s *Server) syncRepairOutput(ctx context.Context, cfg sub2api.Config, job *jobs.Job) (int, error) {
	if err := s.jobs.CheckAutoRepair(job); err != nil {
		return 0, err
	}
	if job.AutoRepairSyncPaused || job.RecoveryPaused {
		return 0, jobs.ErrAutoRepairSuperseded
	}
	if accountplan.Normalize(job.PlanType) != "unknown" && sub2api.PlanExcluded(job.PlanType, cfg.ExcludedPlanTypes) {
		_, err := s.jobs.PauseAutoRepairTransfer(job, excludedAutoRepairTransferReason)
		return 0, err
	}
	var doc struct {
		Accounts []map[string]any `json:"accounts"`
	}
	data, err := application.ReadCommittedAuthorization(ctx, s.cfg.OutputRoot, job.ID, 16<<20)
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err != nil || decoder.Decode(&doc) != nil || decoder.Decode(new(any)) != io.EOF || len(doc.Accounts) == 0 {
		return 0, errors.New("auto-repair output is unavailable")
	}
	if authmaterial.ContainsLoginSessionJSON(data) {
		return 0, errors.New("授权文件含已移除的登录会话材料，已停止自动上传")
	}
	var selected map[string]any
	for _, account := range doc.Accounts {
		if strings.EqualFold(sub2api.AccountEmail(account), strings.TrimSpace(job.Email)) {
			selected = account
			break
		}
	}
	// Legacy single-account exports may omit identity fields. Do not apply that
	// fallback to a mixed-account file or to an explicitly different account.
	if selected == nil && len(doc.Accounts) == 1 && sub2api.AccountEmail(doc.Accounts[0]) == "" {
		selected = doc.Accounts[0]
	}
	local, _ := selected["credentials"].(map[string]any)
	if len(local) == 0 {
		return 0, errors.New("auto-repair output has no credentials for the task account")
	}
	// Newly saved authorization can reveal Free after the relogin was admitted
	// with paid or unknown metadata. Preserve the one-time result before pausing
	// its automatic transfer; never repeat login to resolve a plan exclusion.
	if sub2api.AutomaticRepairPlanExcluded(job.PlanType, []string{accountplan.FromAccount(selected)}, cfg.ExcludedPlanTypes) {
		_, err := s.jobs.PauseAutoRepairTransfer(job, excludedAutoRepairTransferReason)
		return 0, err
	}
	// Carry the validated task identity into the remote identity check even
	// when the legacy export stores its email only in name or extra.
	local["email"] = strings.ToLower(strings.TrimSpace(job.Email))
	cfg.OnRetry = s.sub2APIRetryLogger(job.ID)
	pending := append([]int(nil), job.AutoRepairPendingAccountIDs...)
	updated := 0
	var lastErr error
	current := job
	for _, id := range job.AutoRepairPendingAccountIDs {
		var beginErr error
		err = func() error {
			checkCtx, check, release := s.quality.NewUploadSession(ctx, []string{job.ID})
			defer release()
			guard := func() error {
				if err := application.CheckInventoryOwnership(checkCtx, s.inventory, "sub2api", cfg.BaseURL, job.Email, strconv.Itoa(id)); err != nil {
					return err
				}
				if err := s.jobs.CheckAutoRepair(current); err != nil {
					return err
				}
				return s.checkPreparedSub2APIUploads(checkCtx, []preparedSub2APIUpload{{id: job.ID, data: data}})
			}
			checkedConfig := cfg
			checkedConfig.BeforeGrantTransfer = s.inventory.BeginLegacyUpload
			checkedConfig.BeforeAuthorizationSync = func(ctx context.Context, account map[string]any) error {
				if err := s.inventory.CheckLegacyUpload(ctx, account); err != nil {
					return err
				}
				if err := check(ctx, account); err != nil {
					return err
				}
				return guard()
			}
			checkedConfig.BeforeRepairMutation = func(context.Context) error {
				// Query/OS locks, quality checks and remote reads can fail before
				// any write. Keep those attempts retryable under the existing
				// cooldown; only a mutation needs the durable no-replay fence.
				if current.AutoRepairSyncPaused {
					return nil
				}
				next, err := s.jobs.BeginAutoRepairTransfer(current)
				if err == nil {
					current = next
				}
				beginErr = err
				return err
			}
			return sub2api.New(checkedConfig).SyncAccountCredentialsGuarded(checkCtx, id, local, cfg.CodexFingerprintMode, guard)
		}()
		if beginErr != nil {
			return updated, beginErr
		}
		if errors.Is(err, jobs.ErrAutoRepairSuperseded) {
			return updated, err
		}
		if err != nil && !errors.Is(err, sub2api.ErrAccountMissing) {
			lastErr = err
			break
		}
		if err == nil {
			updated++
		}
		left := []int{}
		for _, n := range pending {
			if n != id {
				left = append(left, n)
			}
		}
		pending = left
		current, err = s.jobs.CommitAutoRepair(current, pending, sub2api.SafeError(lastErr), len(pending) == 0)
		if err != nil {
			return updated, err
		}
	}
	if len(pending) > 0 {
		if _, err := s.jobs.CommitAutoRepair(current, pending, sub2api.SafeError(lastErr), false); err != nil {
			return updated, err
		}
	}
	return updated, lastErr
}
