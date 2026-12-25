package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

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
		return "", errors.New("Sub2API API key local credential store is unavailable")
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
		return "", errors.New("Sub2API API key could not be saved by the local credential store")
	}
	actual, err := credentials.LoadContext(credentialCtx, s.monitorVault, reference)
	if err != nil || !credentials.EqualReadback(actual, expected) {
		return "", errors.New("Sub2API API key could not be verified in the local credential store")
	}
	return reference, nil
}

func (s *Server) initializeMonitor() {
	defer s.updateAutoRepairPolicy()
	s.monitorKeyPersistent, s.monitorUncertain = false, false
	s.monitorKeyError = ""
	s.inventorySub2Ref = ""
	s.sub2Connection, s.sub2RepairDigest = nil, nil
	source, sourceErr := os.Lstat(s.monitorFile())
	s.sub2ConnectionOnDisk = source != nil
	if s.cfg.OutputRoot != "" && s.monitorVault == nil {
		if vault, err := credentials.NewSecureFileStore(filepath.Join(s.cfg.OutputRoot, "credentials")); err == nil {
			s.monitorVault = vault
		}
	}
	s.monitor = sub2api.NewMonitorService(nil, sub2api.MonitorConfig{}, sub2api.MonitorHooks{}, s.monitorFile())
	saved := s.monitor.Configuration()
	cfg := sub2api.Config{BaseURL: saved.BaseURL, GroupIDs: saved.GroupIDs, ExcludedPlanTypes: saved.ExcludedPlanTypes, CodexFingerprintMode: saved.CodexFingerprintMode, OpenAIRequestTimezone: saved.OpenAIRequestTimezone}
	if s.monitor.LoadError() != nil {
		s.sub2RepairDigest = sub2RepairFileDigest(s.monitorFile(), source)
		s.monitorConfig, s.monitorUncertain = cfg, true
		return
	}
	if os.IsNotExist(sourceErr) || s.monitorFile() == "" {
		cfg.BaseURL = strings.TrimSpace(os.Getenv("SUB2API_BASE_URL"))
	}
	if saved.CredentialRef != "" {
		if s.monitorVault == nil {
			s.monitorKeyError = "Sub2API 管理密钥的本地存储不可用，原配置引用保留"
		} else {
			secret, err := s.smsVaultLoad(saved.CredentialRef)
			if err == nil && secret.Password != "" {
				cfg.APIKey = secret.Password
				s.monitorKeyPersistent = true
				s.inventorySub2Ref = saved.CredentialRef
			} else {
				s.monitorKeyError = "Sub2API 管理密钥无法读取，原配置引用保留；请恢复本地存储或重新保存连接配置"
			}
		}
	}
	if key := strings.TrimSpace(os.Getenv("SUB2API_ADMIN_API_KEY")); key != "" {
		if cfg.APIKey != key {
			s.inventorySub2Ref = ""
		}
		cfg.APIKey = key
		s.monitorKeyPersistent = true
		s.monitorKeyError = ""
	}
	if cfg.APIKey != "" && sub2api.ValidateScopedAdminKey(cfg.APIKey) != nil {
		cfg.APIKey = ""
		s.monitorKeyPersistent, s.inventorySub2Ref = false, ""
		s.monitorKeyError = sub2api.ErrScopedAdminKey.Error()
	}
	// Connections never start inspections. The v3 pool policy is the only
	// scheduling authority, including when a connection comes from the environment.
	s.monitorConfig = cfg
	saved.BaseURL, saved.Enabled = cfg.BaseURL, false
	if err := s.monitor.ConfigureRuntime(sub2api.New(cfg), saved, s.monitorHooks(cfg)); err != nil {
		s.inventorySub2Ref = ""
		s.monitorUncertain = true
		if s.logger != nil {
			s.logger.Warn("Sub2API monitor configuration could not be loaded")
		}
	}
}

// Apply a complete connection under the settings and pool writer leases.
// Each application owns its key reference. The v3 policy alone enables work.
func (s *Server) configureMonitorContext(ctx context.Context, cfg sub2api.Config, options sub2api.UploadOptions) error {
	base, err := sub2api.ValidateBaseURL(cfg.BaseURL)
	if err != nil {
		return err
	}
	if err := sub2api.ValidateScopedAdminKey(cfg.APIKey); err != nil {
		return err
	}
	cfg.BaseURL = base
	cfg.GroupIDs = append([]int(nil), cfg.GroupIDs...)
	cfg.ExcludedPlanTypes = sub2api.NormalizeExcludedPlanTypes(cfg.ExcludedPlanTypes)
	cfg.OpenAIRequestTimezone, err = sub2api.NormalizeOpenAIRequestTimezone(cfg.OpenAIRequestTimezone)
	if err != nil {
		return err
	}
	options.GroupIDs, options.OpenAIRequestTimezone = cfg.GroupIDs, cfg.OpenAIRequestTimezone
	if err := options.Validate(); err != nil {
		return err
	}
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	if s.monitor.Running() {
		return errors.New("Sub2API monitor check already running")
	}
	mc := s.monitor.Configuration()
	// Recheck the previous binding before staging a new key.
	if s.monitor.LoadError() != nil {
		if !s.sub2RepairSourceCurrent() {
			return errSub2ConnectionChanged
		}
	} else if s.cfg.OutputRoot != "" && !s.sub2ConnectionMatchesLocked(mc) {
		return errSub2ConnectionChanged
	}
	reference, err := s.saveMonitorKey(ctx, cfg.BaseURL, cfg.APIKey)
	if err != nil {
		return err
	}
	mc.CredentialRef, mc.InventoryUploadOptions = reference, &options
	mc.CodexFingerprintMode = cfg.CodexFingerprintMode
	mc.OpenAIRequestTimezone = cfg.OpenAIRequestTimezone
	mc.Enabled, mc.BaseURL, mc.GroupIDs = false, cfg.BaseURL, cfg.GroupIDs
	mc.ExcludedPlanTypes = cfg.ExcludedPlanTypes
	configure := s.monitorConfigure
	if configure == nil {
		configure = s.monitor.Configure
	}
	configureErr := configure(sub2api.New(cfg), mc, s.monitorHooks(cfg))
	if configureErr != nil && !errors.Is(configureErr, privatefile.ErrDurabilityUncertain) {
		return configureErr
	}
	s.monitorConfig, s.monitorKeyPersistent = cfg, true
	s.sub2Connection, s.sub2RepairDigest = nil, nil
	s.sub2ConnectionOnDisk = s.cfg.OutputRoot != ""
	s.monitorKeyError = ""
	s.inventorySub2Ref = reference
	if configureErr != nil {
		s.inventorySub2Ref = ""
	}
	// A visible but unconfirmed connection replacement must not keep using
	// automatic repair in shared mode. A successful connection save clears it.
	s.monitorUncertain = errors.Is(configureErr, privatefile.ErrDurabilityUncertain)
	if gate := s.poolMonitorGate.Load(); s.monitorUncertain && gate != nil && gate.Target == "sub2api" {
		s.poolMonitorGate.Store(&poolMonitorGate{})
	}
	s.updateAutoRepairPolicy()
	if s.monitorUncertain && s.jobs != nil {
		s.jobs.InvalidateQueuedAutoRepairs()
	}
	if s.poolPipeline != nil {
		s.poolPipeline.Wake()
	}
	return configureErr
}

// Called during initialization or with monitorMu held, after configuration has
// been committed. The scheduler only receives non-secret policy fields.
func (s *Server) updateAutoRepairPolicy() {
	if s.monitor == nil || s.jobs == nil {
		return
	}
	// Configuration publication invalidates old execution permission. A v3
	// Sub2API dispatch publishes the policy from its verified connection while
	// holding the parent lease, immediately before guarded child admission.
	// Do not reload protected settings here: save callbacks may own its lease.
	s.jobs.SetAutoRepairPolicy(jobs.AutoRepairPolicy{})
}

func (s *Server) publicMonitorState() map[string]any {
	s.monitorMu.Lock()
	defer s.monitorMu.Unlock()
	cfg, uncertain := s.monitorConfig, s.monitorUncertain
	st, mc := s.monitor.PublicState(), s.monitor.Configuration()
	persistence := "memory_only"
	if s.monitorKeyPersistent {
		persistence = "plaintext_or_environment"
	}
	configurationError := s.monitorKeyError
	if uncertain && configurationError == "" {
		configurationError = "Sub2API 连接配置未确认，自动巡检已暂停；请核对存储后重新保存 Sub2API 服务配置"
	}
	return map[string]any{
		"configurationError": configurationError, "uncertain": uncertain,
		"configured": cfg.BaseURL != "" && cfg.APIKey != "" && !uncertain,
		"baseUrl":    st.BaseURL, "groupIds": st.GroupIDs, "openaiRequestTimezone": st.OpenAIRequestTimezone,
		"credentialPersistence": persistence, "excludedPlanTypes": st.ExcludedPlanTypes,
		"enabled": st.Enabled, "running": s.monitor.Running(), "nextCheckAt": nil,
		"intervalMinutes": mc.Interval.Minutes(), "cooldownMinutes": mc.Cooldown.Minutes(),
		"lastResult": st.LastResult, "lastError": st.LastError, "lastCheckAt": st.LastCheckAt,
	}
}

func (s *Server) StartMonitor(parent context.Context) {
	if s.poolPipeline != nil {
		s.poolPipeline.Start(parent)
	}
}

func (s *Server) stopMonitor() {
	if s.poolPipeline != nil {
		_ = s.poolPipeline.Stop(context.Background())
	}
}

// Scoped account lists expose no verified OAuth identity. Historical transfers
// are visible to the operator; only an explicit import receipt can settle them.
func (s *Server) monitorHooks(cfg sub2api.Config) sub2api.MonitorHooks {
	backend := sub2api.RepairBackendIdentity(cfg)
	return sub2api.MonitorHooks{
		PausedPending: func(_ context.Context) int {
			n := 0
			for _, job := range consoleJobs(s.jobs.List()) {
				if (job.Status == jobs.StatusSucceeded || job.Status == jobs.StatusCanceled && job.AutoRepairSyncPaused) && job.ResultSaved && len(job.AutoRepairPendingAccountIDs) > 0 && job.AutoRepairBackend == backend {
					n++
				}
			}
			return n
		},
	}
}
