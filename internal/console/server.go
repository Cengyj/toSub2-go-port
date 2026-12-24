package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/application"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/maintenance"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/providers"
	"tosub2-go-port/internal/recyclebin"
	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/settings"
	"tosub2-go-port/internal/sub2api"
	"tosub2-go-port/internal/transport"
)

type Server struct {
	inventory              *inventory.Repository
	inventoryInitErr       error
	replenish              *replenish.Service
	maintenance            *maintenance.Coordinator
	maintenanceMu          sync.Mutex
	integrationSettings    *settings.Repository
	recycleBin             *recyclebin.Service
	trashActionGate        chan struct{}
	insights               *accountinsight.Service
	insightController      *application.AccountInsightController
	quality                *application.AccountQualityController
	cfg                    config.Config
	jobs                   *jobs.Manager
	logger                 *slog.Logger
	static                 fs.FS
	token                  string
	mu                     sync.RWMutex
	mail                   mailRequestConfig
	poolMonitorMu          sync.Mutex
	poolMonitor            poolMonitorSettings
	poolMonitorDigest      *[32]byte // exact file observed at initialization or written under poolMonitorMu
	poolMonitorError       string
	poolMonitorUncertain   bool
	poolMonitorChecking    bool
	poolMonitorSchemaKnown bool
	poolMonitorGate        atomic.Pointer[poolMonitorGate]
	poolSnapshotMu         sync.RWMutex // only the file replacement/publication boundary; never acquire poolMonitorMu under it
	poolSnapshot           atomic.Pointer[poolMonitorSnapshot]
	poolMonitorWrite       func(context.Context, string, []byte) error
	poolPipeline           *poolPipeline
	poolPipelineInitErr    error
	poolRuntimeEpoch       string
	monitorMu              sync.Mutex
	monitorClosed          bool
	monitorCheckActive     bool
	monitorUncertain       bool
	monitor                *sub2api.MonitorService
	monitorConfigure       func(*sub2api.Client, sub2api.MonitorConfig, sub2api.MonitorHooks) error
	monitorConfig          sub2api.Config
	monitorCancel          context.CancelFunc
	monitorNextCheckAt     *time.Time
	monitorDone            chan struct{}
	monitorWake            chan struct{}
	monitorVault           credentials.Store
	monitorKeyPersistent   bool
	monitorKeyError        string
	inventorySub2Ref       string                 // protected reference verified against the active key
	sub2Connection         *sub2ConnectionBinding // last verified monitor connection, under monitorMu
	sub2ConnectionOnDisk   bool                   // environment-only connections may start without a file
	sub2RepairDigest       *[32]byte              // only for a broken or pending legacy source
	cpaMu                  sync.Mutex
	cpa                    cpaSettingsState
	cpaMonitor             cpaMonitorRuntime
	smsMu                  sync.Mutex
	smsLeases              map[string]*smsLease
	smsAcquiring           map[string]bool
	smsCompleting          map[string]bool
	smsTrashing            map[string]bool
	smsPools               map[string]*providers.CustomPool
	smsCtx                 context.Context
	smsStop                context.CancelFunc
	smsClosed              bool
	smsShutdownContext     context.Context
	smsWG                  sync.WaitGroup
}

type mailRequestConfig = settings.MailRequest

func NewServer(cfg config.Config, jm *jobs.Manager, static embed.FS, logger *slog.Logger, vaults ...credentials.Store) *Server {
	sub, err := fs.Sub(static, "web/dist")
	if err != nil {
		sub = static
	}
	token := cfg.StartupToken
	if token == "" {
		buf := make([]byte, 24)
		if _, err := rand.Read(buf); err != nil {
			panic("console startup token could not be generated")
		}
		token = strings.TrimRight(base64URLEncode(buf), "=")
	}
	s := &Server{cfg: cfg, jobs: jm, static: sub, logger: logger, token: token, poolRuntimeEpoch: poolPipelineID(), mail: mailRequestConfig{Method: http.MethodGet, Headers: map[string]string{}}}
	if len(vaults) > 0 {
		s.monitorVault = vaults[0]
	}
	s.poolMonitorGate.Store(&poolMonitorGate{})
	s.initializeMonitor()
	s.initializeIntegrationSettings()
	s.initializeCPA()
	s.initializeSMS()
	s.initializeInventoryRepository()
	s.initializeAccountInsights()
	s.initializeAccountQuality()
	s.initializeRecycleBin()
	s.initializeInventoryWorkflow()
	s.initializePoolMonitor()
	s.jobs.SetAutoRepairGuard(s.guardAccountMonitor)
	s.initializeMaintenance()
	s.initializePoolPipeline()
	return s
}
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.handle) }
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// Private errors need the same cache boundary as successful responses.
	if strings.HasPrefix(r.URL.Path, "/api/") {
		w.Header().Set("Cache-Control", "no-store")
	}
	if !s.validRequestOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Invalid console origin or host", "code": "console_origin_denied", "outcome": "not_accepted"})
		return
	}
	// Static assets, bootstrap and health are public so the local console can
	// load and obtain its per-process token. Other API routes require it.
	if strings.HasPrefix(r.URL.Path, "/api/") && !(r.Method == http.MethodGet && (r.URL.Path == "/api/bootstrap" || r.URL.Path == "/api/health")) && s.token != "" && !s.authorized(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Invalid console token", "code": "console_unauthorized", "outcome": "not_accepted"})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		if r.URL.Path == "/api/maintenance" {
			s.maintenanceAPI(w, r)
			return
		}
		// This route carries both the single local read and batch exports.
		// The authenticated handler decides admission after decoding scope.
		if r.Method == http.MethodPost && r.URL.Path == "/api/jobs/download-batch" {
			s.downloadBatch(w, r)
			return
		}
		if maintenanceAdmissionRequired(r) {
			release := admitConsoleRequest(w, s.maintenance.Enter)
			if release == nil {
				return
			}
			defer release()
		} else if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && !directoryReadOnlyQuery(r) {
			release := admitConsoleRequest(w, s.maintenance.Continue)
			if release == nil {
				return
			}
			defer release()
		}
		s.api(w, r)
		return
	}
	s.staticFile(w, r)
}
func (s *Server) authorized(r *http.Request) bool {
	supplied := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(supplied), "bearer ") {
		supplied = strings.TrimSpace(supplied[7:])
	}
	if supplied == "" {
		supplied = r.Header.Get("X-Console-Token")
	}
	if supplied == "" {
		supplied = r.URL.Query().Get("token")
	}
	return subtle.ConstantTimeCompare([]byte(supplied), []byte(s.token)) == 1
}
func (s *Server) staticFile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "." || name == "" {
		name = "index.html"
	}
	file, err := s.static.Open(name)
	if err != nil {
		file, err = s.static.Open("index.html")
		name = "index.html"
	}
	if err != nil {
		http.Error(w, "static assets unavailable", 500)
		return
	}
	defer file.Close()
	if typ := mime.TypeByExtension(path.Ext(name)); typ != "" {
		w.Header().Set("Content-Type", typ)
	}
	if r.Method == http.MethodHead {
		return
	}
	io.Copy(w, file)
}
func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/account-directory" || strings.HasPrefix(r.URL.Path, "/api/account-directory/") {
		s.accountDirectoryAPI(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/inventory/") {
		s.inventoryAPI(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/integration-settings/") {
		s.integrationSettingsAPI(w, r)
		return
	}
	if r.URL.Path == "/api/pool-monitor" || strings.HasPrefix(r.URL.Path, "/api/pool-monitor/") {
		s.poolMonitorAPI(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/cpa/") {
		s.cpaAPI(w, r)
		return
	}
	if r.URL.Path == "/api/account-quality" || strings.HasPrefix(r.URL.Path, "/api/account-quality/") {
		s.accountQualityAPI(w, r)
		return
	}
	if r.URL.Path == "/api/account-trash" || strings.HasPrefix(r.URL.Path, "/api/account-trash/") {
		s.accountTrashAPI(w, r)
		return
	}
	if r.URL.Path == "/api/account-insights" || strings.HasPrefix(r.URL.Path, "/api/account-insights/") {
		s.accountInsightsAPI(w, r)
		return
	}
	// Legacy provider option routes accept POST only. In particular, a GET or
	// OPTIONS request must not perform a provider request with a supplied body.
	if strings.HasPrefix(r.URL.Path, "/api/sms-providers/") && r.Method != http.MethodPost {
		writeError(w, http.StatusNotFound, "unknown API route")
		return
	}
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/health":
		writeJSON(w, 200, map[string]any{"ok": true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/bootstrap":
		writeJSON(w, 200, map[string]any{"ok": true, "token": s.token, "host": s.cfg.Host, "port": s.cfg.Port, "maxActiveJobs": s.cfg.MaxActiveJobs, "tlsProfile": s.cfg.TLSProfile,
			"features": map[string]any{"accountDirectory": true, "accountSummary": true, "credentialInventory": s.replenish != nil, "maintenance": true, "protectedIntegrationSettings": s.integrationSettings.Available(), "accountSubscription": true, "accountQuality": s.quality != nil, "accountInsights": s.insights != nil, "accountTrash": s.recycleBin != nil, "retry": true, "regenerate": true, "phoneContext": true, "batchDownload": true, "bulkActions": true, "batchImportOnly": true, "pagination": true, "uniqueEmail": true, "queue": true, "sourceExport": true, "cancelAll": true, "sub2apiUpload": true, "cpaUpload": true, "sub2apiMonitor": true, "tlsFingerprint": true, "totpSetup": true, "totpReset": true, "logoutAllDevicesAfterTotp": true, "passwordAdd": true, "forceRelogin": true, "reloginAutoUpload": true, "accountInfo": true, "smsProviders": publicSMSProviderDefinitions()}})
	case r.Method == http.MethodGet && r.URL.Path == "/api/account-summary":
		s.sendAccountSummary(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/jobs":
		s.sendJobsPage(w, r)
	case r.Method == http.MethodPost && (r.URL.Path == "/api/jobs" || r.URL.Path == "/api/jobs/query"):
		s.createOrQuery(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/batch":
		s.createBatch(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/mail-request-config":
		s.mailRequestConfig(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/export-source":
		s.exportSource(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/jobs/cancel-all":
		s.cancelAllSelected(w, r)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/jobs/") && strings.HasSuffix(r.URL.Path, "-batch"):
		s.batchAction(w, r, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "-batch"))
	case strings.HasPrefix(r.URL.Path, "/api/sub2api/"):
		s.sub2API(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/sms-providers/"):
		if !strings.HasSuffix(r.URL.Path, "/options") {
			writeError(w, 404, "unknown SMS provider route")
			return
		}
		providerID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/sms-providers/"), "/options")
		var req struct {
			Config struct {
				APIKey  string `json:"apiKey"`
				Service string `json:"service"`
				BaseURL string `json:"baseUrl"`
			} `json:"config"`
		}
		if !decodeJSON(w, r, &req) {
			return
		}
		if providerID != "smsbower" {
			writeError(w, 400, "该接码平台不支持价格查询")
			return
		}
		if !validProviderAPIKey(req.Config.APIKey) {
			writeError(w, 400, "请输入有效的 SMSBower API Key")
			return
		}
		p := providers.NewSMSBowerProvider(req.Config.APIKey, envOr(req.Config.BaseURL, os.Getenv("SMSBOWER_API_BASE")), req.Config.Service, "")
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		opts, err := p.ListNumberOptions(ctx, req.Config.Service)
		if err != nil {
			writeError(w, 502, safeProviderError(err))
			return
		}
		writeJSON(w, 200, map[string]any{"providerId": providerID, "options": opts})
	case strings.HasPrefix(r.URL.Path, "/api/jobs/"):
		s.jobAction(w, r)
	default:
		writeError(w, http.StatusNotFound, "unknown API route")
	}
}

func publicSMSProviderDefinitions() []map[string]any {
	return []map[string]any{
		{"id": "luban", "name": "LubanSMS", "description": "使用供应商编号获取手机号", "fields": []map[string]any{{"key": "apiKey", "label": "API Key", "type": "password", "placeholder": "输入 LubanSMS API Key"}, {"key": "serviceId", "label": "供应商编号", "type": "text", "placeholder": "例如 121949", "summary": true}}},
		{"id": "smsbower", "name": "SMSBower", "description": "查询 OpenAI 实时价格和库存后选择国家", "optionsEndpoint": "/api/sms-providers/smsbower/options", "fields": []map[string]any{{"key": "apiKey", "label": "API Key", "type": "password", "placeholder": "输入 SMSBower API Key"}, {"key": "service", "label": "服务代码", "type": "hidden", "defaultValue": "dr"}, {"key": "country", "label": "国家与价格", "type": "price-select", "defaultValue": "1001", "summaryKey": "countryLabel"}, {"key": "maxPrice", "label": "最高价格", "type": "hidden", "required": false}, {"key": "countryLabel", "label": "国家名称", "type": "hidden", "required": false}}},
		{"id": "custom", "name": "自定义接码", "description": "批量粘贴手机号和对应的接码 API", "fields": []map[string]any{{"key": "entries", "label": "手机号与接码 API", "type": "textarea", "placeholder": "+861871291167----https://example.com/messages/1871291167"}}},
	}
}

func (s *Server) mailRequestConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProtectedRevision protectedRevision `json:"protectedRevision"`
		Config            mailRequestConfig `json:"config"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	cfg, err := body.Config.Normalize()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.applyMailRequestConfig(r.Context(), body.ProtectedRevision, cfg); err != nil {
		writeIntegrationSettingsError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"config": map[string]any{"method": cfg.Method, "urlConfigured": cfg.URL != "", "headerCount": len(cfg.Headers)}})
}

func (s *Server) applyMailRequestConfig(ctx context.Context, revision protectedRevision, cfg mailRequestConfig) error {
	if revision != 0 {
		snapshot, release, err := s.integrationSettings.HoldRevision(ctx, settings.Mail, int64(revision))
		if err != nil {
			return err
		}
		defer release()
		saved, err := settings.ParseMailRequest(snapshot.Config)
		if err != nil {
			return settings.ErrInvalid
		}
		if !reflect.DeepEqual(saved, cfg) {
			return settings.ErrConflict
		}
		cfg = saved
	}
	s.mu.Lock()
	s.mail = cfg
	s.mu.Unlock()
	return nil
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Server) sendJobsPage(w http.ResponseWriter, r *http.Request) {
	filter := strings.TrimSpace(r.URL.Query().Get("email"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	size, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
	var emails []string
	if filter != "" {
		emails = normalizeQueryEmails(strings.Split(filter, ","))
	}
	s.sendAccountPage(w, r, accountPageQuery{Emails: emails, FilterActive: filter != "", Page: page, PageSize: size})
}

func normalizeQueryEmails(emails []string) []string {
	seen := make(map[string]bool, len(emails))
	unique := make([]string, 0, len(emails))
	for _, value := range emails {
		email := strings.ToLower(strings.TrimSpace(value))
		if !seen[email] {
			seen[email] = true
			unique = append(unique, email)
		}
	}
	return unique
}

// The legacy console shows the newest record for each email first, while
// the scheduler continues to use its independent FIFO queue.
func consoleJobs(all []*jobs.Job) []*jobs.Job {
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].ID > all[j].ID
		}
		return all[i].CreatedAt.After(all[j].CreatedAt)
	})
	seen := map[string]bool{}
	out := make([]*jobs.Job, 0, len(all))
	for _, job := range all {
		key := strings.ToLower(strings.TrimSpace(job.Email))
		if !seen[key] {
			seen[key] = true
			out = append(out, job)
		}
	}
	return out
}

func isActiveStatus(status string) bool { return jobs.IsActiveStatus(status) }

var (
	accountEmailLocal = regexp.MustCompile("(?i)^[A-Z0-9.!#$%&'*+/=?^_`{|}~-]+$")
	accountEmailLabel = regexp.MustCompile(`(?i)^[A-Z0-9-]+$`)
	accountEmailTLD   = regexp.MustCompile(`(?i)^(?:[A-Z]{2,63}|XN--[A-Z0-9-]{2,59})$`)
)

func isEmail(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 254 || strings.ContainsAny(v, " \t\r\n") || strings.Count(v, "@") != 1 {
		return false
	}
	parts := strings.SplitN(v, "@", 2)
	local, domain := parts[0], parts[1]
	if len(local) == 0 || len(local) > 64 || strings.HasPrefix(local, ".") || strings.HasSuffix(local, ".") || strings.Contains(local, "..") {
		return false
	}
	if !accountEmailLocal.MatchString(local) {
		return false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") || !accountEmailLabel.MatchString(label) {
			return false
		}
	}
	return accountEmailTLD.MatchString(labels[len(labels)-1])
}

func isTOTPSecret(v string) bool {
	v = strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(v), " ", ""), "=", ""))
	if len(v) < 16 || len(v) > 128 {
		return false
	}
	for _, r := range v {
		if !((r >= 'A' && r <= 'Z') || (r >= '2' && r <= '7')) {
			return false
		}
	}
	return true
}

type batchActionRequest struct {
	AccountVersions         map[string]accountOperationVersion `json:"accountVersions"`
	Accounts                trashAccountIdentities             `json:"accounts"`
	IDs                     []string                           `json:"ids"`
	TOTPIntentID            json.RawMessage                    `json:"totpIntentId"`
	JobIDs                  []string                           `json:"jobIds"`
	ProxyURL                *string                            `json:"proxyUrl"`
	UseSavedProxy           bool                               `json:"useSavedProxy"`
	ResetTOTP               json.RawMessage                    `json:"resetTotp"`
	LogoutAllDevices        json.RawMessage                    `json:"logoutAllDevicesAfterTotp"`
	ReloginAfterTOTP        json.RawMessage                    `json:"reloginAfterTotp"`
	UploadAfterTOTP         json.RawMessage                    `json:"uploadAfterTotp"`
	UploadAfterRelogin      json.RawMessage                    `json:"uploadAfterRelogin"`
	LegacyPasswordLogin     json.RawMessage                    `json:"requirePasswordLogin"`
	Sub2APIConfig           json.RawMessage                    `json:"sub2apiConfig"`
	UploadTarget            json.RawMessage                    `json:"uploadTarget"`
	CPAConfig               json.RawMessage                    `json:"cpaConfig"`
	AuthorizationMethod     json.RawMessage                    `json:"authorizationMethod"`
	RemovedReauthentication json.RawMessage                    `json:"reauthenticate"`
}

func (r *batchActionRequest) UnmarshalJSON(b []byte) error {
	type plain batchActionRequest
	var value plain
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	if err := rejectAmbiguousRequestFieldAliases(fields); err != nil {
		return err
	}
	if err := rejectRemovedAuthenticationInputs(fields); err != nil {
		return err
	}
	if err := checkAccountSelection(fields); err != nil {
		return err
	}
	for name := range fields {
		if strings.EqualFold(name, "accountVersions") && len(value.AccountVersions) == 0 {
			return errors.New("账号操作版本不完整")
		}
	}
	*r = batchActionRequest(value)
	return nil
}

func (s *Server) batchAction(w http.ResponseWriter, r *http.Request, action string) {
	switch action {
	case "delete", "relogin", "reauthorize", "setup-2fa", "add-password":
	default:
		writeError(w, http.StatusNotFound, "unknown batch operation")
		return
	}
	var req batchActionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if hasRunningAccountHeaders(r) || len(r.Header.Values("X-Account-Version")) > 0 ||
		len(r.Header.Values("X-Account-Cancellation-Version")) > 0 || action == "delete" && req.AccountVersions != nil {
		writeError(w, http.StatusBadRequest, "账号确认与本次操作不一致")
		return
	}
	if req.Accounts != nil && action != "delete" {
		writeError(w, http.StatusBadRequest, "回收确认仅能用于移入回收站")
		return
	}
	// Do not silently downgrade an old remote-recovery request into a new
	// batch operation, including when its removed flag is false or null.
	if len(req.RemovedReauthentication) > 0 {
		writeError(w, http.StatusBadRequest, "当前操作不支持恢复远端会话或重新验证身份")
		return
	}
	options := map[string]any{}
	for key, raw := range map[string]json.RawMessage{
		"totpIntentId": req.TOTPIntentID, "resetTotp": req.ResetTOTP, "logoutAllDevicesAfterTotp": req.LogoutAllDevices,
		"reloginAfterTotp": req.ReloginAfterTOTP, "uploadAfterTotp": req.UploadAfterTOTP, "uploadAfterRelogin": req.UploadAfterRelogin,
		"sub2apiConfig": req.Sub2APIConfig, "uploadTarget": req.UploadTarget, "cpaConfig": req.CPAConfig,
		"authorizationMethod": req.AuthorizationMethod, "requirePasswordLogin": req.LegacyPasswordLogin,
	} {
		if len(raw) > 0 {
			var value any
			if json.Unmarshal(raw, &value) != nil {
				writeError(w, 400, "invalid JSON")
				return
			}
			options[key] = value
		}
	}
	if err := s.prepareUploadInputs(r, options); err != nil {
		writeUploadInputError(w, err)
		return
	}
	operation, optionErr := normalizeTOTPAction(action, options)
	if optionErr != nil {
		writeError(w, 400, optionErr.Error())
		return
	}
	ids := req.IDs
	if len(ids) == 0 {
		ids = req.JobIDs
	}
	selectedJobs, ok := s.resolveSelectedJobs(w, ids)
	if !ok || !checkActionVersions(w, ids, selectedJobs, req.AccountVersions) {
		return
	}
	if action == "delete" {
		s.moveAccountsToTrashChecked(w, r, ids, req.Accounts)
		return
	}
	values := options
	if action != "relogin" {
		for _, job := range selectedJobs {
			if _, err := jobs.NormalizeAuthorizationMethod(job.AuthorizationMethod); err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
		}
	}
	if req.ProxyURL != nil {
		values["proxyUrl"] = strings.TrimSpace(*req.ProxyURL)
	}
	if err := s.applyAccountProxy(r.Context(), values, req.UseSavedProxy); err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if proxy, ok := values["proxyUrl"].(string); ok {
		if _, err := transport.ParseProxy(proxy); err != nil {
			writeError(w, 400, "invalid proxy URL")
			return
		}
	}
	if action == "reauthorize" {
		for _, job := range selectedJobs {
			flags := s.publicJob(job)
			if flags["canRegenerate"] != true && flags["canRetry"] != true {
				writeError(w, http.StatusConflict, "选中的任务仍在进行中或无法重新授权")
				return
			}
		}
	}
	out := []map[string]any{}
	failures := []batchSubmissionFailure{}
	skipped := 0
	for _, job := range selectedJobs {
		id := job.ID
		if operation == "reset-2fa" {
			if replay, ok, err := s.jobs.ReplayTOTPIntent(id, values); err != nil {
				failures = append(failures, batchSubmissionFailure{ID: id, Error: batchSubmissionMessage(err)})
				continue
			} else if ok {
				if !replay.MatchesAccountIdentity(id, job.Email, job.CreatedAt) {
					failures = append(failures, batchSubmissionFailure{ID: id, Error: jobs.ErrAccountActionChanged.Error()})
					continue
				}
				out = append(out, s.publicJob(replay))
				continue
			}
		}
		flags := s.publicJob(job)
		allowed := false
		switch action {
		case "relogin", "reauthorize":
			allowed = flags["canForceRelogin"] == true
		case "setup-2fa":
			allowed = flags["canSetupTotp"] == true
			if operation == "reset-2fa" {
				allowed = flags["canResetTotp"] == true
			}
		case "add-password":
			allowed = flags["canAddPassword"] == true
		}
		if !allowed {
			skipped++
			continue
		}
		command := operation
		if action == "reauthorize" && job.Status != jobs.StatusSucceeded {
			command = "retry"
		}
		next, err := s.submitSelectedAction(r, job, command, values)
		if err == nil {
			out = append(out, s.publicJob(next))
		} else {
			failures = append(failures, batchSubmissionFailure{ID: id, Error: batchSubmissionMessage(err), Uncertain: errors.Is(err, jobs.ErrAdmissionUncertain)})
		}
	}
	writeBatchSubmissionResult(w, len(selectedJobs), skipped, out, failures)
}

// Resolve the full selection before any mutation or private export so stale
// cross-page selections cannot silently produce a partial result.
func (s *Server) resolveSelectedJobs(w http.ResponseWriter, ids []string) ([]*jobs.Job, bool) {
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "请至少选择一条任务")
		return nil, false
	}
	seen := map[string]bool{}
	unique := []string{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
		if len(seen) > 500 {
			writeError(w, http.StatusBadRequest, "一次最多操作500条任务")
			return nil, false
		}
	}
	selected := make([]*jobs.Job, 0, len(unique))
	for _, id := range unique {
		job, ok := s.jobs.Get(id)
		if !ok || !safePathID(id) {
			writeError(w, http.StatusNotFound, "部分任务不存在，请刷新页面后重试")
			return nil, false
		}
		selected = append(selected, job)
	}
	return selected, true
}

type createRequest struct {
	ImportFormat        string          `json:"importFormat,omitempty"`
	ID                  string          `json:"id"`
	Email               string          `json:"email"`
	Emails              []string        `json:"emails"`
	Operation           string          `json:"operation"`
	Input               map[string]any  `json:"input"`
	Jobs                []createRequest `json:"jobs"`
	Text                string          `json:"text,omitempty"`
	TimeZone            string          `json:"timeZone,omitempty"`
	Password            string          `json:"password,omitempty"`
	TOTPSecret          string          `json:"totpSecret,omitempty"`
	Phone               string          `json:"phone,omitempty"`
	MailAPIURL          string          `json:"mailApiUrl,omitempty"`
	MailRequestBody     string          `json:"mailRequestBody,omitempty"`
	LegacyMailConfig    json.RawMessage `json:"legacyMailConfig,omitempty"`
	ProxyURL            string          `json:"proxyUrl,omitempty"`
	UseSavedProxy       bool            `json:"useSavedProxy,omitempty"`
	AuthorizationMethod json.RawMessage `json:"authorizationMethod,omitempty"`
	Page                int             `json:"page,omitempty"`
	PageSize            int             `json:"pageSize,omitempty"`
	provided            map[string]bool
}

// Keep absent fields distinct from explicit empty strings so changing a job
// back to OTP login or a direct connection really clears the old credential.
func (r *createRequest) UnmarshalJSON(b []byte) error {
	type plain createRequest
	var value plain
	if err := json.Unmarshal(b, &value); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return err
	}
	if err := rejectAmbiguousRequestFieldAliases(fields); err != nil {
		return err
	}
	if err := directoryIdentityInAccountInput(fields); err != nil {
		return err
	}
	if err := directoryIdentityInAccountInput(value.Input); err != nil {
		return err
	}
	if err := rejectRemovedAuthenticationInputs(fields); err != nil {
		return err
	}
	if err := discardLegacyPasswordLogin("create", value.Input); err != nil {
		return err
	}
	for key := range fields {
		if strings.EqualFold(key, "requirePasswordLogin") {
			return fmt.Errorf("密码登录已是默认流程，创建账号不接受旧密码登录选项")
		}
	}
	if err := rejectRemovedAuthenticationOperation(value.Operation); err != nil {
		return err
	}
	*r = createRequest(value)
	r.provided = map[string]bool{}
	for key := range fields {
		for _, name := range []string{"password", "totpSecret", "mailApiUrl", "mailRequestBody", "proxyUrl"} {
			if strings.EqualFold(key, name) {
				r.provided[name] = true
			}
		}
	}
	return nil
}

func (r createRequest) inputValues() map[string]any {
	out := map[string]any{}
	for k, v := range r.Input {
		out[k] = v
	}
	if len(r.AuthorizationMethod) > 0 {
		var value any
		_ = json.Unmarshal(r.AuthorizationMethod, &value)
		out["authorizationMethod"] = value
	}
	if r.Password != "" || r.provided["password"] {
		out["password"] = r.Password
	}
	if r.TOTPSecret != "" || r.provided["totpSecret"] {
		out["totpSecret"] = r.TOTPSecret
	}
	if r.Phone != "" {
		out["phone"] = r.Phone
	}
	if r.MailAPIURL != "" || r.provided["mailApiUrl"] {
		out["mailApiUrl"] = r.MailAPIURL
	}
	if r.MailRequestBody != "" || r.provided["mailRequestBody"] {
		out["mailRequestBody"] = r.MailRequestBody
	}
	if r.ProxyURL != "" || r.provided["proxyUrl"] {
		out["proxyUrl"] = r.ProxyURL
	}
	return out
}

func validateAccountInput(values map[string]any) error {
	if err := directoryIdentityInAccountInput(values); err != nil {
		return err
	}
	if err := rejectRemovedAuthenticationInputs(values); err != nil {
		return err
	}
	if _, err := jobs.AuthorizationMethodForValues("", values); err != nil {
		return err
	}
	if value, present := values["manualExpiresAt"]; present {
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("手动到期时间必须是日期时间字符串")
		}
		normalized, err := jobs.NormalizeExpiry(text)
		if err != nil {
			return err
		}
		values["manualExpiresAt"] = normalized
	}
	for _, key := range []string{"password", "totpSecret", "proxyUrl", "mailApiUrl", "mailRequestBody"} {
		value, exists := values[key]
		if !exists {
			continue
		}
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("invalid %s field", key)
		}
		switch key {
		case "totpSecret":
			text = strings.ToUpper(strings.Join(strings.Fields(strings.ReplaceAll(text, "=", "")), ""))
			if text != "" && !isTOTPSecret(text) {
				return fmt.Errorf("TOTP 密钥必须为有效的 Base32 字符串")
			}
			values[key] = text
		case "proxyUrl":
			if _, err := transport.ParseProxy(text); err != nil {
				return fmt.Errorf("invalid proxy URL")
			}
			values[key] = strings.TrimSpace(text)
		case "mailApiUrl":
			if text != "" && !isHTTPURL(text) {
				return fmt.Errorf("邮箱 API 必须使用 HTTP 或 HTTPS URL")
			}
			values[key] = strings.TrimSpace(text)
		case "mailRequestBody":
			if len(text) > 65536 {
				return fmt.Errorf("POST 请求体不能超过64KB")
			}
		}
	}
	return nil
}

func applyMailConfig(cfg mailRequestConfig, values map[string]any) map[string]any {
	url, provided := values["mailApiUrl"].(string)
	method, _ := values["mailRequestMethod"].(string)
	if provided && strings.TrimSpace(url) == "" || !cfg.MatchesAccount(url, method) || cfg.URL == "" && len(cfg.Headers) == 0 && cfg.Body == "" {
		return values
	}
	if values == nil {
		values = map[string]any{}
	}
	if _, ok := values["mailApiUrl"]; !ok && cfg.URL != "" {
		values["mailApiUrl"] = cfg.URL
	}
	values["mailRequestMethod"] = cfg.Method
	if cfg.Body != "" {
		if _, exists := values["mailRequestBody"]; !exists {
			values["mailRequestBody"] = cfg.Body
		}
	}
	if _, exists := values["mailRequestHeaders"]; !exists {
		values["mailRequestHeaders"] = cfg.Headers
	}
	return values
}

func (s *Server) createOrQuery(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ID != "" && !safePathID(req.ID) {
		writeError(w, http.StatusBadRequest, "invalid job id")
		return
	}
	if r.URL.Path == "/api/jobs/query" {
		if len(req.Emails) == 0 {
			writeError(w, 400, "请至少输入一个筛选邮箱")
			return
		}
		if len(req.Emails) > 500 {
			writeError(w, 400, "一次最多筛选 500 个邮箱")
			return
		}
		for i, email := range req.Emails {
			if !isEmail(email) {
				writeError(w, 400, fmt.Sprintf("第 %d 个筛选邮箱格式错误", i+1))
				return
			}
		}
		req.Emails = normalizeQueryEmails(req.Emails)
		s.sendAccountPage(w, r, accountPageQuery{Emails: req.Emails, FilterActive: true, Page: req.Page, PageSize: req.PageSize})
		return
	}
	if !isEmail(req.Email) {
		writeError(w, 400, "Please enter a valid email address")
		return
	}
	vals := req.inputValues()
	mailURL, _ := vals["mailApiUrl"].(string)
	if _, hasHeaders := vals["mailRequestHeaders"]; strings.TrimSpace(mailURL) == "" || !hasHeaders {
		mail, err := s.accountMailConfig(r.Context(), req.LegacyMailConfig)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		vals = applyMailConfig(mail, vals)
	}
	if err := s.applyAccountProxy(r.Context(), vals, req.UseSavedProxy); err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if err := validateAccountInput(vals); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	job, created, err := s.jobs.SubmitUniqueEmail(jobs.Spec{ID: req.ID, Email: strings.TrimSpace(req.Email), Operation: req.Operation, Input: vals})
	if err != nil {
		writeError(w, 409, err.Error())
		return
	}
	status := 200
	if created {
		status = 201
	}
	writeJSON(w, status, map[string]any{"job": s.publicJob(job), "created": created, "updated": !created && len(vals) > 0})
}
func (s *Server) createBatch(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	switch req.ImportFormat {
	case "", "auto", "account", "mail-post":
	default:
		writeError(w, http.StatusBadRequest, "不支持的导入文本格式")
		return
	}
	specs := req.Jobs
	if len(specs) == 0 && strings.TrimSpace(req.Text) != "" {
		var err error
		specs, err = parseBatchEntriesAt(req.Text, req.Operation, req.inputValues(), req.ImportFormat, req.TimeZone, time.Now())
		if err != nil {
			writeError(w, 400, err.Error())
			return
		}
	}
	if len(specs) == 0 && len(req.Emails) > 0 {
		for _, email := range req.Emails {
			specs = append(specs, createRequest{Email: email, Input: req.inputValues(), Operation: req.Operation})
		}
	}
	if len(specs) == 0 {
		specs = []createRequest{req}
	}
	if len(specs) > 500 {
		writeError(w, 400, "batch exceeds 500 jobs")
		return
	}
	out := make([]map[string]any, 0, len(specs))
	created, updated := 0, 0
	inputs := make([]map[string]any, len(specs))
	for index, item := range specs {
		if !isEmail(item.Email) {
			writeError(w, 400, "批量任务中包含无效邮箱")
			return
		}
		if item.ID != "" && !safePathID(item.ID) {
			writeError(w, 400, "invalid job id")
			return
		}
		inputs[index] = item.inputValues()
		if err := validateAccountInput(inputs[index]); err != nil {
			writeError(w, 400, err.Error())
			return
		}
	}
	for index, item := range specs {
		vals := inputs[index]
		j, isNew, err := s.jobs.SubmitUniqueEmail(jobs.Spec{ID: item.ID, Email: strings.TrimSpace(item.Email), Operation: item.Operation, Input: vals, ImportOnly: true})
		if err != nil {
			writeBatchImportResult(w, len(specs), created, updated, out, err)
			return
		}
		out = append(out, s.publicJob(j))
		if isNew {
			created++
		} else {
			updated++
		}
	}
	writeBatchImportResult(w, len(specs), created, updated, out, nil)
}
func (s *Server) jobAction(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(w, 404, "job not found")
		return
	}
	id := parts[0]
	if len(parts) > 2 || !safePathID(id) {
		writeError(w, 404, "unknown job route")
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		j, ok := s.jobs.Get(id)
		if !ok {
			writeError(w, 404, "job not found")
			return
		}
		writeJSON(w, 200, s.publicJob(j))
		return
	}
	action := ""
	if len(parts) > 1 {
		action = parts[1]
	}
	expectedMethod := http.MethodPost
	if action == "logs" || action == "download" || action == "totp-setup" || action == "account-info" {
		expectedMethod = http.MethodGet
	}
	if r.Method != expectedMethod {
		w.Header().Set("Allow", expectedMethod)
		writeError(w, 405, "method not allowed")
		return
	}
	if len(r.Header.Values("X-Account-Restart-Version")) != 0 && action != "cancel" ||
		len(r.Header.Values("X-Account-Prompt-Version")) != 0 && action != "input" && action != "sms-number" && action != "luban-number" {
		writeError(w, http.StatusBadRequest, "任务版本与操作不匹配，请重新读取")
		return
	}
	switch action {
	case "account-info":
		s.accountInfo(w, r, id)
	case "refresh-subscription":
		s.refreshSubscription(w, r, id)
	case "expiration":
		s.setAccountExpiry(w, r, id)
	case "input":
		s.submitAccountInput(w, r, id)
	case "cancel":
		current, ok := s.jobs.Get(id)
		if !ok {
			writeError(w, 404, "job not found")
			return
		}
		if !checkRunningAccount(w, r, current) {
			return
		}
		if hasRunningAccountHeaders(r) && r.Header.Get("X-Account-Restart-Version") != current.RestartVersion() {
			writeError(w, http.StatusConflict, jobs.ErrAccountActionChanged.Error())
			return
		}
		release := s.selectedSMSRelease(id)
		j, canceled, err := s.jobs.CancelSelected(current)
		if errors.Is(err, jobs.ErrAccountActionChanged) {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if canceled && release != nil {
			release()
		}
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "job": s.publicJob(j), "uncertain": true, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "job": s.publicJob(j)})
	case "retry":
		current, ok := s.selectedActionJob(w, r, id)
		if !ok {
			return
		}
		var body map[string]any
		if r.Body != nil && r.ContentLength != 0 {
			if !decodeJSON(w, r, &body) {
				return
			}
		}
		if err := discardLegacyPasswordLogin(action, body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := s.resolveActionProxy(r.Context(), body); err != nil {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		if err := validateAccountInput(body); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		j, err := s.submitSelectedAction(r, current, action, body)
		if err != nil {
			writeError(w, 409, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "job": s.publicJob(j)})
	case "regenerate", "relogin", "setup-2fa", "complete-2fa", "add-password":
		current, ok := s.selectedActionJob(w, r, id)
		if !ok {
			return
		}
		var body map[string]any
		if r.Body != nil && r.ContentLength != 0 {
			if !decodeJSON(w, r, &body) {
				return
			}
		}
		if err := s.prepareUploadInputs(r, body); err != nil {
			writeUploadInputError(w, err)
			return
		}
		operation, optionErr := normalizeTOTPAction(action, body)
		if optionErr != nil {
			writeError(w, 400, optionErr.Error())
			return
		}
		if operation == "reset-2fa" || operation == "complete-2fa" {
			if replay, ok, err := s.jobs.ReplayTOTPIntent(id, body); err != nil {
				writeError(w, 400, err.Error())
				return
			} else if ok {
				if !replay.MatchesAccountIdentity(id, current.Email, current.CreatedAt) {
					writeError(w, http.StatusConflict, jobs.ErrAccountActionChanged.Error())
					return
				}
				writeJSON(w, 200, map[string]any{"ok": true, "job": s.publicJob(replay)})
				return
			}
		}
		flags := s.publicJob(current)
		key := map[string]string{"regenerate": "canRegenerate", "relogin": "canForceRelogin", "setup-2fa": "canSetupTotp", "complete-2fa": "canCompleteTotp", "add-password": "canAddPassword"}[action]
		if operation == "reset-2fa" {
			key = "canResetTotp"
		}
		if flags[key] != true {
			writeError(w, 409, "任务当前无法执行该操作")
			return
		}
		if err := s.resolveActionProxy(r.Context(), body); err != nil {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		if proxy, exists := body["proxyUrl"]; exists {
			value, ok := proxy.(string)
			if !ok {
				writeError(w, 400, "invalid proxy URL")
				return
			}
			if _, err := transport.ParseProxy(value); err != nil {
				writeError(w, 400, "invalid proxy URL")
				return
			}
		}
		next, err := s.submitSelectedAction(r, current, operation, body)
		if err != nil {
			writeError(w, 409, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "job": s.publicJob(next)})
	case "sms-number":
		s.acquireSMSNumber(w, r, id)
	case "totp-setup":
		j, ok := s.jobs.Get(id)
		if !ok {
			writeError(w, http.StatusNotFound, "job not found")
			return
		}
		if !checkRunningAccount(w, r, j) {
			return
		}
		if j.Status != "totp_setup_otp" || j.TOTPSetupSecret == "" {
			writeError(w, http.StatusNotFound, "TOTP setup secret is unavailable")
			return
		}
		// This is a dedicated, token-authenticated one-time operation response;
		// the secret is excluded from job listings, metadata and logs.
		reply := map[string]any{"secret": j.TOTPSetupSecret, "uri": j.TOTPSetupURI}
		if hasRunningAccountHeaders(r) {
			reply["accountRecordVersion"] = j.AccountRecordVersion()
			reply["lastOperationAt"] = j.AccountOperationTime()
		}
		writeJSON(w, http.StatusOK, reply)
	case "download":
		s.downloadJob(w, r, id)
	case "luban-number":
		s.acquireSMSNumber(w, r, id)
	case "logs":
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["before"]) > 1 || query.Has("jobId") {
			writeError(w, http.StatusBadRequest, "账号或日志分页位置无效")
			return
		}
		j, ok := s.jobs.Get(id)
		if !ok {
			writeError(w, 404, "job not found")
			return
		}
		s.sendRetainedLogs(w, r, j, "", query.Get("before"))
	default:
		writeError(w, 404, "unknown job action")
	}
}

func envOr(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
func safeProviderError(err error) string {
	if err == nil {
		return ""
	}
	return "接码平台请求失败，请检查配置、余额及号码状态"
}

func validProviderAPIKey(key string) bool {
	return regexp.MustCompile(`^[A-Za-z0-9._-]{8,256}$`).MatchString(strings.TrimSpace(key))
}

func groupIDsToInts(raw []any) []int {
	out := []int{}
	seen := map[int]bool{}
	for _, v := range raw {
		var n int
		switch x := v.(type) {
		case float64:
			n = int(x)
		case string:
			n, _ = strconv.Atoi(strings.TrimSpace(x))
		case int:
			n = x
		}
		if n > 0 && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

type sub2APIRequest struct {
	BaseURL               string                  `json:"baseUrl"`
	ProtectedRevision     protectedRevision       `json:"protectedRevision,omitempty"`
	AdminAPIKey           string                  `json:"adminApiKey"`
	APIKey                string                  `json:"apiKey"`
	Payload               json.RawMessage         `json:"payload"`
	IDs                   []string                `json:"ids"`
	Accounts              accountCommandSelection `json:"accounts,omitempty"`
	GroupIDs              []any                   `json:"groupIds"`
	ExcludedPlanTypes     *[]string               `json:"excludedPlanTypes"`
	OpenAIRequestTimezone json.RawMessage         `json:"openaiRequestTimezone"`
	Enabled               *bool                   `json:"enabled"`
	Config                *struct {
		BaseURL               string          `json:"baseUrl"`
		AdminAPIKey           string          `json:"adminApiKey"`
		APIKey                string          `json:"apiKey"`
		GroupIDs              []any           `json:"groupIds"`
		ExcludedPlanTypes     *[]string       `json:"excludedPlanTypes"`
		ProxyID               any             `json:"proxyId"`
		ModelWhitelist        any             `json:"modelWhitelist"`
		CodexFingerprintMode  string          `json:"codexFingerprintMode"`
		OpenAIRequestTimezone json.RawMessage `json:"openaiRequestTimezone"`
		Concurrency           any             `json:"concurrency"`
		LoadFactor            any             `json:"loadFactor"`
		Priority              any             `json:"priority"`
	} `json:"config"`
}

func (req *sub2APIRequest) uploadSettings(base, key string, groups any, openaiRequestTimezone string) (sub2api.Config, sub2api.UploadOptions, error) {
	values := map[string]any{
		"baseUrl": base, "adminApiKey": key,
		"groupIds": groups, "openaiRequestTimezone": openaiRequestTimezone,
	}
	if req.Config != nil {
		values["proxyId"] = req.Config.ProxyID
		values["concurrency"] = req.Config.Concurrency
		values["loadFactor"] = req.Config.LoadFactor
		values["priority"] = req.Config.Priority
		values["modelWhitelist"] = req.Config.ModelWhitelist
		values["codexFingerprintMode"] = req.Config.CodexFingerprintMode
	}
	return sub2api.ParseUploadSettings(values)
}

// Only unversioned legacy editors can patch fields of the active connection.
func (req *sub2APIRequest) patchMonitorConnection(cfg *sub2api.Config, key, openaiRequestTimezone string) (*sub2api.UploadOptions, error) {
	if req.BaseURL != "" && req.BaseURL != cfg.BaseURL {
		cfg.BaseURL, cfg.APIKey = req.BaseURL, ""
	}
	if key != "" {
		cfg.APIKey = key
	}
	if req.GroupIDs != nil {
		groups, err := sub2api.ParseGroupIDs(req.GroupIDs)
		if err != nil {
			return nil, err
		}
		cfg.GroupIDs = groups
	}
	if len(req.OpenAIRequestTimezone) != 0 {
		cfg.OpenAIRequestTimezone = openaiRequestTimezone
	}
	if req.Config == nil {
		return nil, nil
	}
	cfg.CodexFingerprintMode = req.Config.CodexFingerprintMode
	if cfg.BaseURL == "" || cfg.APIKey == "" {
		return nil, nil
	}
	_, options, err := req.uploadSettings(cfg.BaseURL, cfg.APIKey, cfg.GroupIDs, cfg.OpenAIRequestTimezone)
	if err != nil {
		return nil, errors.New("目标派发设置无效")
	}
	return &options, nil
}

// The protected generation and the policy writer cover the same local
// commit. Neither lease extends into HTTP delivery.
func (s *Server) updateSub2MonitorConnection(ctx context.Context, req *sub2APIRequest, key, openaiRequestTimezone string) (int, map[string]any) {
	if s.poolMonitorGate.Load() != nil {
		release, err := s.holdPoolConnectionUpdate(ctx)
		if err != nil {
			return poolConnectionRefusal(err)
		}
		defer release()
	}
	if s.poolMonitorGate.Load() != nil && (req.Enabled != nil || req.ExcludedPlanTypes != nil) {
		return http.StatusConflict, map[string]any{"error": "巡检规则已统一，请在号池监控中选择目标并保存", "outcome": "failed", "uncertain": false}
	}
	s.monitorMu.Lock()
	cfg := s.monitorConfig
	s.monitorMu.Unlock()
	var inventoryOptions *sub2api.UploadOptions
	if req.ProtectedRevision != 0 {
		snapshot, release, err := s.integrationSettings.HoldRevision(ctx, settings.Sub2API, int64(req.ProtectedRevision))
		if err != nil {
			return integrationSettingsError(err)
		}
		defer release()
		saved, options, err := parseSavedUploadSettings(snapshot.Config)
		if err != nil {
			return integrationSettingsError(settings.ErrInvalid)
		}
		// Older pages also supplied the connection. Never combine their
		// request (or the previous runtime's defaults) with a saved version.
		if req.Config != nil || req.BaseURL != "" || key != "" || req.GroupIDs != nil || len(req.OpenAIRequestTimezone) != 0 {
			supplied, proposed, err := req.uploadSettings(req.BaseURL, key, req.GroupIDs, openaiRequestTimezone)
			if err != nil || !sameSub2Settings(saved, options, supplied, proposed) {
				return integrationSettingsError(settings.ErrConflict)
			}
		}
		cfg.BaseURL, cfg.APIKey, cfg.GroupIDs = saved.BaseURL, saved.APIKey, saved.GroupIDs
		cfg.CodexFingerprintMode, cfg.OpenAIRequestTimezone = saved.CodexFingerprintMode, saved.OpenAIRequestTimezone
		inventoryOptions = &options
	} else {
		options, err := req.patchMonitorConnection(&cfg, key, openaiRequestTimezone)
		if err != nil {
			return http.StatusBadRequest, map[string]any{"error": err.Error()}
		}
		inventoryOptions = options
	}
	if req.ExcludedPlanTypes != nil {
		cfg.ExcludedPlanTypes = sub2api.NormalizeExcludedPlanTypes(*req.ExcludedPlanTypes)
	}
	// Service connection edits must not silently enable or disable repair.
	// Only an explicit monitor policy update changes the saved switch.
	enabled := s.monitor.Configuration().Enabled
	if s.poolMonitorGate.Load() != nil {
		enabled = s.poolMonitorAllows("sub2api")
		cfg.ExcludedPlanTypes = append([]string{}, s.poolMonitor.repairSettings("sub2api").ExcludedPlanTypes...)
	}
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if e := s.configureMonitorContext(ctx, cfg, enabled, req.ProtectedRevision != 0 || key != "", inventoryOptions); e != nil {
		return monitorConfigurationError(e)
	}
	if s.poolMonitorGate.Load() != nil && (s.poolMonitor.Target == "sub2api" || s.poolMonitor.Mode == "inventory" && s.poolMonitor.InventoryTarget == "sub2api") {
		// A confirmed connection save may recover a prior connection-only
		// pause. Shared-file uncertainty still requires its own explicit save.
		if e := s.applyPoolMonitorLocked(); e != nil {
			s.poolMonitorError = "服务配置已保存但巡检运行策略未确认，请重新读取后保存号池监控"
			s.poolMonitorGate.Store(&poolMonitorGate{})
			return http.StatusServiceUnavailable, map[string]any{"error": s.poolMonitorError, "outcome": "unknown", "uncertain": true}
		}
	}
	state := s.publicMonitorState()
	if req.ProtectedRevision != 0 {
		active, saved, ok := s.confirmedSub2Settings()
		if !ok || !sameSub2Settings(cfg, *inventoryOptions, active, monitorUploadOptions(saved)) {
			return http.StatusServiceUnavailable, map[string]any{"error": "当前服务的连接未能与已保存配置核对，请重新读取", "outcome": "unknown", "uncertain": true}
		}
		state["protectedRevision"], state["applied"] = int64(req.ProtectedRevision), true
	}
	return http.StatusOK, state
}

func (s *Server) sub2API(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && !(r.Method == http.MethodGet && r.URL.Path == "/api/sub2api/monitor") {
		w.Header().Set("Allow", http.MethodPost)
		if r.URL.Path == "/api/sub2api/monitor" {
			w.Header().Set("Allow", "GET, POST")
		}
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Keep the legacy route surface stable. Network operations are deliberately
	// delegated to an explicit Sub2API integration; no secret is persisted here.
	var req sub2APIRequest
	if r.Method == http.MethodPost && r.URL.Path != "/api/sub2api/monitor/check" {
		var input any = &req
		if r.URL.Path == "/api/sub2api/monitor" {
			input = (*monitorConnectionRequest)(&req)
		} else if r.URL.Path == "/api/sub2api/upload" {
			input = (*accountSub2UploadRequest)(&req)
		}
		if !decodeJSON(w, r, input) {
			return
		}
	}
	var submittedPayload any
	if len(req.Payload) > 0 && !bytes.Equal(bytes.TrimSpace(req.Payload), []byte("null")) {
		decoder := json.NewDecoder(bytes.NewReader(req.Payload))
		decoder.UseNumber()
		if err := decoder.Decode(&submittedPayload); err != nil {
			writeError(w, http.StatusBadRequest, "invalid upload payload")
			return
		}
	}
	if r.URL.Path == "/api/sub2api/upload" && submittedPayload != nil {
		if len(r.Header.Values(sub2RevisionHeader)) != 0 || req.Accounts != nil {
			writeError(w, http.StatusBadRequest, "不能同时提交原始上传资料和已确认的账号或配置版本")
			return
		}
		if authmaterial.ContainsLoginSessionJSON(req.Payload) {
			writeError(w, http.StatusBadRequest, "上传资料含已移除的登录会话材料")
			return
		}
	}

	if req.Config != nil {
		if len(req.OpenAIRequestTimezone) == 0 {
			req.OpenAIRequestTimezone = req.Config.OpenAIRequestTimezone
		}
		if req.ExcludedPlanTypes == nil {
			req.ExcludedPlanTypes = req.Config.ExcludedPlanTypes
		}
		// Old clients send their selection inside config with an empty
		// top-level list. An explicit [] alone still clears monitor groups.
		if len(req.GroupIDs) == 0 && (req.Config.GroupIDs != nil || r.URL.Path != "/api/sub2api/monitor") {
			req.GroupIDs = req.Config.GroupIDs
		}
		if req.BaseURL == "" {
			req.BaseURL = req.Config.BaseURL
		}
		if req.AdminAPIKey == "" {
			req.AdminAPIKey = req.Config.AdminAPIKey
		}
		if req.APIKey == "" {
			req.APIKey = req.Config.APIKey
		}
	}
	if req.Config != nil {
		mode := strings.ToLower(strings.TrimSpace(req.Config.CodexFingerprintMode))
		if mode == "" {
			mode = "session"
		}
		switch mode {
		case "off", "device", "session", "full":
			req.Config.CodexFingerprintMode = mode
		default:
			writeError(w, 400, "invalid Codex fingerprint mode")
			return
		}
	}
	key := req.AdminAPIKey
	if key == "" {
		key = req.APIKey
	}
	if key != "" {
		if err := sub2api.ValidateScopedAdminKey(key); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	openaiRequestTimezone := ""
	if len(req.OpenAIRequestTimezone) != 0 {
		var value any
		if err := json.Unmarshal(req.OpenAIRequestTimezone, &value); err != nil {
			writeError(w, http.StatusBadRequest, "OpenAI 请求时区必须为文本")
			return
		}
		var ok bool
		openaiRequestTimezone, ok = value.(string)
		if !ok {
			writeError(w, http.StatusBadRequest, "OpenAI 请求时区必须为文本")
			return
		}
	}
	openaiRequestTimezone, err := sub2api.NormalizeOpenAIRequestTimezone(openaiRequestTimezone)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if r.URL.Path == "/api/sub2api/monitor" {
		if r.Method == http.MethodGet {
			writeJSON(w, 200, s.legacyMonitorView(r.Context(), s.publicMonitorState()))
			return
		}
		status, receipt := s.updateSub2MonitorConnection(r.Context(), &req, key, openaiRequestTimezone)
		writeJSON(w, status, receipt)
		return
	}
	var uploadOptions sub2api.UploadOptions
	if r.URL.Path == "/api/sub2api/upload" && submittedPayload == nil {
		// Browser preferences contain text values, including blank numeric
		// defaults. Parse them exactly as automatic uploads do before lookup.
		parsed, options, parseErr := req.uploadSettings(req.BaseURL, key, req.GroupIDs, openaiRequestTimezone)
		if parseErr != nil {
			writeError(w, http.StatusBadRequest, parseErr.Error())
			return
		}
		if err := s.checkSub2UploadRevision(r, parsed, options); err != nil {
			writeUploadInputError(w, err)
			return
		}
		req.BaseURL, key, uploadOptions = parsed.BaseURL, parsed.APIKey, options
	}
	var upstreamTimeout time.Duration
	if r.URL.Path == "/api/sub2api/groups" || r.URL.Path == "/api/sub2api/options" {
		// Foreground metadata reads retain their 120-second upstream window.
		// Bound the whole handler as well, including retries; options performs
		// two sequential reads. Background work and uploads keep their defaults.
		upstreamTimeout = 120 * time.Second
		budget := upstreamTimeout
		if r.URL.Path == "/api/sub2api/options" {
			budget *= 2
		}
		ctx, cancel := context.WithTimeout(r.Context(), budget)
		defer cancel()
		r = r.WithContext(ctx)
	}
	clientConfig := sub2api.Config{BaseURL: req.BaseURL, APIKey: key, GroupIDs: groupIDsToInts(req.GroupIDs), OpenAIRequestTimezone: openaiRequestTimezone, Timeout: upstreamTimeout, OnRetry: s.sub2APIRetryLogger("")}
	preparedUploads := map[string][]preparedSub2APIUpload{}
	repairUpdates := map[string][]int64{}
	if r.URL.Path == "/api/sub2api/upload" {
		ctx, check, release := s.quality.NewUploadSession(r.Context(), req.IDs)
		defer release()
		r = r.WithContext(ctx)
		clientConfig.BeforeAuthorizationSync = func(ctx context.Context, account map[string]any) error {
			prepared := preparedUploads[sub2api.AccountEmail(account)]
			checkRecovery := func() error {
				for _, item := range prepared {
					if item.job != nil && !s.jobs.MatchesAccountOperation(item.job) {
						return &sub2api.AuthorizationGateError{Reason: "authorization_changed"}
					}
				}
				for _, id := range req.IDs {
					if err := s.jobs.CheckTOTPExportContext(ctx, id); err != nil {
						return err
					}
				}
				if email := sub2api.AccountEmail(account); email != "" {
					return s.jobs.CheckTOTPExportEmailContext(ctx, email)
				}
				return nil
			}
			if err := checkRecovery(); err != nil {
				return err
			}
			if err := check(ctx, account); err != nil {
				return err
			}
			if err := s.checkPreparedSub2APIUploads(ctx, prepared); err != nil {
				return err
			}
			return checkRecovery()
		}
		application.TrackSub2GrantTransfers(s.inventory, &clientConfig)
		clientConfig.OnAccountUpdated = func(email string, id int64) {
			// Only one selected job may claim this email's receipt. A raw
			// payload or an ambiguous selection cannot settle a repair.
			if ids, pending := repairUpdates[email]; pending && len(preparedUploads[email]) == 1 {
				repairUpdates[email] = append(ids, id)
			}
		}
	}
	client := sub2api.New(clientConfig)
	switch r.URL.Path {
	case "/api/sub2api/groups":
		v, e := client.Groups(r.Context())
		if e != nil {
			writeError(w, 400, e.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"groups": v})
	case "/api/sub2api/options":
		result := map[string]any{}
		g, e := client.Groups(r.Context())
		if sub2api.IsRemoteStatus(e, http.StatusForbidden) {
			result["groupWarning"] = "未获准读号池，请为目标分组授予 groups.models.read 或使用 groups.read。"
		} else if e != nil {
			writeError(w, 400, e.Error())
			return
		}
		p, e := client.Proxies(r.Context())
		if sub2api.IsRemoteStatus(e, http.StatusForbidden) {
			result["proxyWarning"] = "未获准读代理，可继续使用已选号池。如需选择代理，请授予 proxies.read。"
		} else if e != nil {
			writeError(w, 400, e.Error())
			return
		}
		result["groups"], result["proxies"] = g, p
		writeJSON(w, 200, result)
	case "/api/sub2api/upload":
		payload := submittedPayload
		var repairUploads []*jobs.Job
		selectedCount, uploadedCount := 0, 0
		if payload == nil {
			// The React console sends {ids, accounts, config}; build the legacy batch
			// payload from each completed job's private export file.
			selected, ok := s.resolveGrantSelection(w, req.IDs, req.Accounts)
			if !ok {
				return
			}
			selectedCount = len(selected)
			accounts := []map[string]any{}
			for _, job := range selected {
				if err := s.jobs.CheckTOTPExportContext(r.Context(), job.ID); err != nil {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				if isActiveStatus(job.Status) || job.Status == jobs.StatusQueued || job.TOTPWorkflowStatus == "running" || job.TOTPWorkflowStatus == "pending" || totpRecoveryBlocked(job) {
					writeError(w, http.StatusConflict, "请等待账号当前流程结束后再上传授权")
					return
				}
				if !job.ResultSaved {
					continue
				}
				data, doc, name, err := s.readCommittedUpload(r.Context(), job)
				if err != nil {
					writeError(w, http.StatusConflict, err.Error())
					return
				}
				for _, value := range doc.Accounts {
					account, ok := value.(map[string]any)
					if !ok {
						writeError(w, http.StatusConflict, "选中任务的导入文件格式不正确")
						return
					}
					accounts = append(accounts, account)
					email := sub2api.AccountEmail(account)
					preparedUploads[email] = append(preparedUploads[email], preparedSub2APIUpload{id: job.ID, name: name, data: data, job: job})
				}
				if len(job.AutoRepairPendingAccountIDs) > 0 && (job.AutoRepairBackend == sub2api.BackendIdentity(req.BaseURL) || job.AutoRepairBackend == req.BaseURL || job.AutoRepairBackend == sub2api.RepairBackendIdentity(clientConfig)) {
					repairUploads = append(repairUploads, job)
					repairUpdates[strings.ToLower(strings.TrimSpace(job.Email))] = nil
				}
				uploadedCount++
			}
			if len(accounts) == 0 {
				writeError(w, 409, "选中的任务里没有已完成的导入文件")
				return
			}
			payload, err = sub2api.BuildUploadPayload(accounts, uploadOptions)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
		}
		if submittedPayload != nil {
			if m, ok := payload.(map[string]any); ok {
				if a, ok := m["accounts"].([]any); ok {
					selectedCount, uploadedCount = len(a), len(a)
				}
			}
		}
		v, e := client.Upload(r.Context(), payload)
		notice := application.Sub2UploadReceiptNotice(r.Context(), s.inventory, req.BaseURL, v)
		if e != nil {
			result := sub2api.PublicUploadResult(v)
			confirmedWrites := false
			for _, key := range []string{"created", "updated"} {
				if count, _ := result[key].(float64); count > 0 {
					confirmedWrites = true
				}
			}
			if !confirmedWrites && (errors.Is(e, jobs.ErrTOTPRecoveryRequired) || errors.Is(e, jobs.ErrTOTPExportUnavailable)) {
				message := jobs.ErrTOTPRecoveryRequired.Error()
				if errors.Is(e, jobs.ErrTOTPExportUnavailable) {
					message = jobs.ErrTOTPExportUnavailable.Error()
				}
				writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": message, "outcome": "blocked", "uncertain": false, "selected": selectedCount, "uploaded": 0, "skipped": selectedCount, "result": map[string]any{"success": 0, "created": 0, "updated": 0}})
				return
			}
			var qualityGate *sub2api.AuthorizationGateError
			if !confirmedWrites && errors.As(e, &qualityGate) {
				// Preflight checks the whole selected batch before any Sub2 write.
				// Do not present eligible-file counts as attempted uploads.
				qualityBlocked := qualityGate.Reason != "authorization_changed" && !strings.HasPrefix(qualityGate.Reason, "inventory_")
				writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": sub2api.SafeError(e), "outcome": "blocked", "qualityBlocked": qualityBlocked, "uncertain": false, "selected": selectedCount, "uploaded": 0, "skipped": selectedCount, "result": map[string]any{"success": 0, "created": 0, "updated": 0}})
				return
			}
			// HTTP success from the upstream does not prove that a mutation
			// succeeded. Preserve confirmed progress and the uncertainty class
			// so the browser never invites replay of an unconfirmed creation.
			outcome := "failed"
			if sub2api.IsMutationOutcomeUnknown(e) {
				outcome = "unknown"
			}
			// Earlier single-account receipts remain valid if a later import
			// fails or its outcome can no longer be confirmed.
			for _, key := range []string{"success", "updated", "created"} {
				if confirmed, _ := result[key].(float64); confirmed > 0 {
					outcome = "partial"
					break
				}
			}
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"ok": false, "error": sub2api.SafeError(e), "outcome": outcome, "inventoryNotice": notice,
				"uncertain": sub2api.IsMutationOutcomeUnknown(e), "result": result,
				"selected": selectedCount, "uploaded": uploadedCount, "skipped": selectedCount - uploadedCount,
			})
			return
		}
		if err := s.finishManualRepairTransfers(repairUploads, repairUpdates); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "outcome": "partial", "error": "远端同步已完成，但本地待回传状态未能保存；请刷新核实，无需重新授权", "result": sub2api.PublicUploadResult(v), "inventoryNotice": notice})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "selected": selectedCount, "uploaded": uploadedCount, "skipped": selectedCount - uploadedCount, "groupIds": groupIDsToInts(req.GroupIDs), "result": v, "inventoryNotice": notice})
	case "/api/sub2api/monitor/check":
		if !s.monitor.Configuration().Enabled {
			writeError(w, 409, "请先启用 Sub2API 号池监控")
			return
		}
		result, e := s.monitorCheck(r.Context(), "manual")
		if errors.Is(e, errMonitorInterlock) {
			writeJSON(w, http.StatusConflict, map[string]any{"error": errMonitorInterlock.Error(), "outcome": "failed", "uncertain": false})
			return
		}
		if e != nil {
			writeError(w, 502, sub2api.SafeError(e))
			return
		}
		state := s.legacyMonitorView(r.Context(), s.publicMonitorState())
		state["ok"], state["result"] = true, result
		writeJSON(w, 200, state)
	default:
		writeError(w, 404, "unknown Sub2API route")
	}
}

func (s *Server) exportSource(w http.ResponseWriter, r *http.Request) {
	var req accountIDsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ids := req.IDs
	if len(ids) == 0 {
		ids = req.JobIDs
	}
	selected, ok := s.resolvePrivateSelection(w, ids, req.Accounts)
	if !ok {
		return
	}
	lines := []string{}
	for _, j := range selected {
		if err := s.jobs.CheckTOTPExportContext(r.Context(), j.ID); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if totpRecoveryBlocked(j) || (j.ResetTOTP && (j.Status == jobs.StatusQueued || isActiveStatus(j.Status))) {
			writeError(w, http.StatusConflict, "2FA 密钥正在修改或恢复未完成，暂不能导出账号资料")
			return
		}
		c, _, err := s.loadCurrentProfile(r.Context(), j)
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		pw, totp, mailURL, mailBody := c.Password, c.TOTPSecret, c.MailAPIURL, c.MailBody
		if j.LoginMode == "manual" && pw == "" && mailBody == "" && mailURL == "" {
			writeError(w, http.StatusConflict, "旧版本任务未保存原始登录资料，请重新导入后再导出")
			return
		}
		// Original account lines retain the supplied mail request body even when
		// restored legacy records have no method or the global method changed.
		if mailBody != "" {
			parts := []string{j.Email}
			if pw != "" {
				parts = append(parts, pw)
			}
			parts = append(parts, mailBody)
			if totp != "" {
				parts = append(parts, totp)
			}
			lines = append(lines, strings.Join(parts, "----"))
			continue
		}
		if pw != "" {
			parts := []string{j.Email, pw}
			if mailURL != "" {
				parts = append(parts, mailURL)
			}
			if totp != "" {
				parts = append(parts, totp)
			}
			lines = append(lines, strings.Join(parts, "----"))
			continue
		}
		if mailURL != "" {
			line := j.Email + "----" + mailURL
			if totp != "" {
				line += "----" + totp
			}
			lines = append(lines, line)
			continue
		}
		if totp != "" {
			lines = append(lines, j.Email+"--------"+totp)
		} else {
			lines = append(lines, j.Email)
		}
	}
	for _, j := range selected {
		if err := s.jobs.CheckTOTPExportContext(r.Context(), j.ID); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		if !s.jobs.MatchesAccountOperation(j) {
			writeError(w, http.StatusConflict, "账号资料已变化，请刷新后重新选择")
			return
		}
	}
	payload := []byte("\ufeff" + strings.Join(lines, "\n") + "\n")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="chatgpt-account-source-`+strconv.Itoa(len(lines))+`-accounts.txt"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	_, _ = w.Write(payload)
}

type jobExport struct {
	Type     string `json:"type"`
	Accounts []any  `json:"accounts"`
	Proxies  []any  `json:"proxies"`
}

var errJobExportMissing = errors.New("选中任务的导入文件不存在或无法读取")

// Validate the selected account's export without rewriting its original bytes.
// Batch/upload decoding retains vendor numbers exactly through json.Number.
func (s *Server) readJobExportData(ctx context.Context, job *jobs.Job) ([]byte, jobExport, error) {
	if _, err := jobs.NormalizeAuthorizationMethod(job.AuthorizationMethod); err != nil {
		return nil, jobExport{}, err
	}
	for _, name := range []string{"sub2api-import-oauth.json", "sub2api-data.json"} {
		path := filepath.Join(s.cfg.OutputRoot, job.ID, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		data, err := application.ReadSavedAuthorizationExport(ctx, s.cfg.OutputRoot, job.ID, name, 16<<20)
		if err != nil {
			return nil, jobExport{}, errors.New("选中任务的导入文件不存在或无法读取")
		}
		if authmaterial.ContainsLoginSessionJSON(data) {
			return nil, jobExport{}, errors.New("导入文件含已移除的登录会话材料，已停止导出或上传")
		}
		var doc jobExport
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if decoder.Decode(&doc) != nil || decoder.Decode(new(any)) != io.EOF || doc.Type != "sub2api-data" || len(doc.Accounts) != 1 {
			return nil, jobExport{}, errors.New("选中任务的导入文件格式不正确")
		}
		account, valid := doc.Accounts[0].(map[string]any)
		if !valid || sub2api.AccountEmail(account) != strings.ToLower(strings.TrimSpace(job.Email)) {
			return nil, jobExport{}, errors.New("导入文件与选中账号身份不一致，已停止导出或上传")
		}
		// The file may have changed since discovery, even at the same email.
		credentials, _ := account["credentials"].(map[string]any)
		extra, _ := account["extra"].(map[string]any)
		if _, err := protocol.InspectCodexExport(credentials, extra, job.Email); err != nil {
			return nil, jobExport{}, err
		}
		return data, doc, nil
	}
	return nil, jobExport{}, errJobExportMissing
}

func uniqueJSON(items []any) []any {
	seen := map[string]bool{}
	out := make([]any, 0, len(items))
	for _, item := range items {
		b, err := json.Marshal(item)
		if err != nil {
			continue
		}
		k := string(b)
		if !seen[k] {
			seen[k] = true
			out = append(out, item)
		}
	}
	return out
}

func safePathID(id string) bool {
	if id == "" || len(id) > 128 || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func base64URLEncode(b []byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	var out strings.Builder
	out.Grow((len(b)*8 + 5) / 6)
	var acc uint32
	bits := 0
	for _, v := range b {
		acc = (acc << 8) | uint32(v)
		bits += 8
		for bits >= 6 {
			bits -= 6
			out.WriteByte(alphabet[(acc>>bits)&63])
		}
	}
	if bits > 0 {
		out.WriteByte(alphabet[(acc<<(6-bits))&63])
	}
	return out.String()
}
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Body == nil {
		writeError(w, 400, "invalid JSON")
		return false
	}
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		writeError(w, 400, "invalid JSON")
		return false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeError(w, 400, "request must contain one JSON value")
		return false
	}
	// Reject duplicate fields before Go's typed/map decoders can overwrite a
	// removed authentication option or change an operation's intended meaning.
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || authmaterial.ValidateUnambiguousJSON(raw) != nil || rejectNestedRequestFieldAliases(raw, reflect.TypeOf(v)) != nil {
		writeError(w, 400, "invalid JSON")
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil {
		message := "invalid JSON"
		if errors.Is(err, errRemovedAuthenticationInputs) || errors.Is(err, errRemovedRemoteAuthentication) || errors.Is(err, errRemovedAuthenticationOperation) {
			message = err.Error()
		}
		writeError(w, 400, message)
		return false
	}
	return true
}

func monitorConfigurationError(err error) (int, map[string]any) {
	if errors.Is(err, errSub2ConnectionChanged) {
		return http.StatusConflict, map[string]any{"code": "conflict", "outcome": "failed", "uncertain": false, "error": err.Error()}
	}
	if errors.Is(err, privatefile.ErrDurabilityUncertain) {
		return http.StatusServiceUnavailable, map[string]any{"ok": false, "outcome": "unknown", "uncertain": true, "error": "监控配置已替换，但持久化未确认；请重新读取核对后明确保存，勿直接重复提交"}
	}
	return http.StatusBadRequest, map[string]any{"error": err.Error()}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
