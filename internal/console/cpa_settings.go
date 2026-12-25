package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/store"
)

// Both the editor and upload commands must identify the exact same revision.
const maxCPARevision = 1<<53 - 1

// Only the opaque credential reference is written with the public settings.
// A new key uses a new reference, so a failed settings commit cannot replace
// the key still referenced by the previous configuration.
type cpaStoredSettings struct {
	Version       int    `json:"version"`
	Revision      int64  `json:"revision"`
	BaseURL       string `json:"baseUrl"`
	CredentialRef string `json:"credentialRef,omitempty"`
	Priority      int    `json:"priority"`
	Weight        int    `json:"weight"`
}

func (c cpaStoredSettings) uploadOptions() cpa.UploadOptions {
	return cpa.UploadOptions{Priority: c.Priority, Weight: &c.Weight}
}

type cpaSettingsState struct {
	cpaStoredSettings
	key        string
	persistent bool
	loadError  string
}

var cpaCredentialReference = regexp.MustCompile(`^cpa-management-[a-f0-9]{32}$`)

func (s *Server) initializeCPA() {
	s.cpa = cpaSettingsState{cpaStoredSettings: cpaStoredSettings{Version: 1, Weight: 1}}
	defer s.updateCPAAutoRepairPolicyLocked()
	if s.cfg.OutputRoot == "" {
		return
	}
	// Startup and later admission must agree on a valid authority document.
	// Otherwise a document accepted here but rejected by admission could
	// neither authorize work nor enter the explicit repair path after restart.
	saved, err := s.readCPAConnectionAuthority(context.Background())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		s.cpa.loadError = "CPA 配置文件无法读取，请核对后重新保存配置"
		return
	}
	s.cpa.cpaStoredSettings = saved
	if saved.CredentialRef != "" && s.monitorVault == nil {
		s.cpa.loadError = "CPA 管理密钥的本地存储不可用，原凭据引用保留"
		return
	}
	if saved.CredentialRef != "" && s.monitorVault != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		secret, err := credentials.LoadContext(ctx, s.monitorVault, saved.CredentialRef)
		if err == nil {
			s.cpa.key, s.cpa.persistent = secret.Password, true
		} else {
			s.cpa.loadError = "CPA 管理密钥无法读取，请重新填写并保存"
		}
	}
}

func (s *Server) publicCPASettings() map[string]any {
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	persistence := "memory_only"
	if s.cpa.persistent {
		persistence = "plaintext"
	}
	message := s.cpa.loadError
	confirmed := s.cpaConnectionConfirmedLocked(context.Background())
	if !confirmed && message == "" && (s.cpa.Revision > 0 || s.cpa.BaseURL != "") {
		message = "CPA 服务配置已由其他实例变更或无法核实，请重新载入此实例后读取最新配置"
	}
	if s.cpaMonitor.uncertain {
		message = "CPA 配置持久化未确认，自动修复已暂停；请重新保存配置"
	}
	return map[string]any{"baseUrl": s.cpa.BaseURL, "revision": s.cpa.Revision,
		"priority": s.cpa.Priority, "weight": s.cpa.Weight,
		"configured": confirmed && s.cpaConfiguredLocked(),
		"hasApiKey":  confirmed && s.cpa.key != "", "credentialPersistence": persistence, "error": message}
}

func (s *Server) cpaAPI(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/cpa/settings":
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, s.publicCPASettings())
		case http.MethodPost:
			s.saveCPASettings(w, r)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		}
	case "/api/cpa/upload":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.uploadCPA(w, r)
	default:
		writeError(w, http.StatusNotFound, "unknown CPA route")
	}
}

type cpaSettingsRequest struct {
	BaseURL     string `json:"baseUrl"`
	AdminAPIKey string `json:"adminApiKey,omitempty"`
	Revision    int64  `json:"revision"`
	Priority    *int   `json:"priority,omitempty"`
	Weight      *int   `json:"weight,omitempty"`
}

func (s *Server) saveCPASettings(w http.ResponseWriter, r *http.Request) {
	var req cpaSettingsRequest
	if !decodeSettingsReplacement(w, r, &req) {
		return
	}
	if req.Revision < 0 || req.Revision > maxCPARevision {
		writeError(w, http.StatusBadRequest, "CPA 配置需要地址和当前版本")
		return
	}
	status, receipt := s.updateCPAConnection(r.Context(), req)
	writeJSON(w, status, receipt)
}

// Capture the connection generation before releasing the writer. HTTP
// delivery belongs to the caller, outside every publication lease.
func (s *Server) updateCPAConnection(ctx context.Context, req cpaSettingsRequest) (int, map[string]any) {
	release, err := s.holdPoolConnectionUpdate(ctx)
	if err != nil {
		return poolConnectionRefusal(err)
	}
	defer release()
	status, err := s.commitCPASettings(ctx, req)
	if err != nil {
		return cpaSettingsError(status, err)
	}
	return http.StatusOK, s.publicCPASettings()
}

func cpaSettingsError(status int, err error) (int, map[string]any) {
	if errors.Is(err, store.ErrDurabilityUncertain) || errors.Is(err, privatefile.ErrDurabilityUncertain) {
		return http.StatusServiceUnavailable, map[string]any{"code": "SETTINGS_UNCERTAIN", "error": "CPA 配置已替换，但持久化未确认；请核对保存结果后再操作", "outcome": "unknown", "uncertain": true}
	}
	receipt := map[string]any{"error": err.Error(), "outcome": "failed", "uncertain": false}
	if status == http.StatusConflict {
		receipt["code"] = "SETTINGS_CONFLICT"
	}
	return status, receipt
}

func (s *Server) commitCPASettings(ctx context.Context, req cpaSettingsRequest) (int, error) {
	base, key, revision := strings.TrimSpace(req.BaseURL), strings.TrimSpace(req.AdminAPIKey), req.Revision
	if base != "" {
		var err error
		base, err = cpa.ValidateBaseURL(base)
		if err != nil {
			return http.StatusBadRequest, errors.New(cpa.SafeError(err))
		}
	}
	s.cpaMu.Lock()
	defer s.cpaMu.Unlock()
	// Never publish a generation the console cannot represent.
	if revision != s.cpa.Revision || revision >= maxCPARevision {
		return http.StatusConflict, errors.New("CPA 配置已更新，请重新读取后保存")
	}
	// The HTTP writer holds the shared policy writer lease. Compare the
	// persisted connection too: two instances can both still hold revision N.
	// A known startup read failure remains explicitly repairable, but must
	// never overwrite a now-valid generation published by another instance.
	saved, authorityErr := s.readCPAConnectionAuthority(ctx)
	if authorityErr == nil && !s.cpaConnectionMatchesLocked(saved) {
		return http.StatusConflict, errors.New("CPA 配置已由其他实例更新，请重新载入此实例后保存")
	}
	if authorityErr != nil && !(revision == 0 && errors.Is(authorityErr, os.ErrNotExist)) && s.cpa.loadError == "" {
		return http.StatusInternalServerError, errors.New("CPA 配置无法核实，原配置保留，请修复存储或重新载入后保存")
	}
	next := cpaSettingsState{cpaStoredSettings: cpaStoredSettings{
		Version: 1, Revision: revision + 1, BaseURL: base, Priority: s.cpa.Priority, Weight: s.cpa.Weight,
	}}
	if req.Priority != nil {
		next.Priority = *req.Priority
	}
	if req.Weight != nil {
		next.Weight = *req.Weight
	}
	if err := next.uploadOptions().Validate(); err != nil {
		return http.StatusBadRequest, err
	}
	if base != "" {
		if key == "" && base == s.cpa.BaseURL {
			next.key, next.CredentialRef, next.persistent = s.cpa.key, s.cpa.CredentialRef, s.cpa.persistent
		} else if key != "" {
			if _, err := cpa.ParseUploadSettings(map[string]any{"baseUrl": base, "adminApiKey": key}); err != nil {
				return http.StatusBadRequest, errors.New("CPA 管理密钥格式无效")
			}
			next.key = key
			if s.monitorVault != nil {
				var id [16]byte
				if _, err := rand.Read(id[:]); err != nil {
					return http.StatusInternalServerError, errors.New("无法准备 CPA 凭据存储")
				}
				next.CredentialRef = "cpa-management-" + hex.EncodeToString(id[:])
				credentialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				err := credentials.SaveContext(credentialCtx, s.monitorVault, next.CredentialRef, credentials.Credentials{Password: key})
				if err == nil {
					var checked credentials.Credentials
					checked, err = credentials.LoadContext(credentialCtx, s.monitorVault, next.CredentialRef)
					if err == nil && !credentials.EqualReadback(checked, credentials.Credentials{Password: key}) {
						err = errors.New("credential readback mismatch")
					}
				}
				cancel()
				if err != nil {
					return http.StatusInternalServerError, errors.New("CPA 管理密钥未能保存到本地凭据存储，原配置保留")
				}
				next.persistent = true
			}
		}
		if next.key == "" {
			return http.StatusBadRequest, errors.New("请填写此 CPA 地址对应的管理密钥")
		}
	}
	var err error
	if s.cfg.OutputRoot == "" {
		err = errors.New("missing output root")
	} else {
		err = (&store.Store{Root: s.cfg.OutputRoot}).WriteJSON(ctx, "cpa-settings.json", next.cpaStoredSettings)
	}
	uncertain := errors.Is(err, store.ErrDurabilityUncertain) || errors.Is(err, privatefile.ErrDurabilityUncertain)
	if err != nil && !uncertain {
		if next.CredentialRef != "" && next.CredentialRef != s.cpa.CredentialRef {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = credentials.DeleteContext(cleanupCtx, s.monitorVault, next.CredentialRef)
			cancel()
		}
		return http.StatusInternalServerError, errors.New("CPA 配置保存失败，原配置保留")
	}
	oldRef := s.cpa.CredentialRef
	s.cpa = next
	s.cpaMonitor.uncertain = uncertain
	s.updateCPAAutoRepairPolicyLocked()
	if s.poolPipeline != nil {
		s.poolPipeline.Wake()
	}
	// Keep both key generations if directory durability is unknown: either
	// metadata generation may survive a crash. Never delete an active key.
	if !uncertain && oldRef != "" && oldRef != next.CredentialRef && s.monitorVault != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = credentials.DeleteContext(cleanupCtx, s.monitorVault, oldRef)
		cancel()
	}
	return http.StatusOK, err
}
