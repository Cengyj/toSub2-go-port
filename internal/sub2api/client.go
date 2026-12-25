// Package sub2api contains the authenticated Sub2API admin client and monitor.
package sub2api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

type Config struct {
	CodexFingerprintMode  string `json:"codexFingerprintMode,omitempty"`
	OpenAIRequestTimezone string `json:"openaiRequestTimezone"`
	BaseURL               string `json:"baseUrl"`
	APIKey                string `json:"-"`
	// Timeout limits each attempt (30 seconds by default). Explicit longer
	// windows are honored; the finite retry budget is independent, and an earlier
	// caller deadline still stops the entire operation immediately.
	Timeout           time.Duration                  `json:"-"`
	GroupIDs          []int                          `json:"groupIds"`
	ExcludedPlanTypes []string                       `json:"excludedPlanTypes"`
	OnRetry           func(transport.ReadRetryEvent) `json:"-"`
	// BeforeAuthorizationSync validates the exact incoming authorization before
	// an upload or repair can write credentials. The application owns policy;
	// this client owns enforcing the same boundary for both mutation paths.
	BeforeAuthorizationSync func(context.Context, map[string]any) error `json:"-"`
	LockScopedImport        func() (func() error, error)                `json:"-"`
	// BeforeScopedImport checks local ownership before a remote server-selected
	// upsert. The server does not expose the candidate ID before this call.
	BeforeScopedImport  func(context.Context, map[string]any) error                                `json:"-"`
	StartGrantTransfer  func(context.Context, map[string]any) (func(uploadErr error) error, error) `json:"-"`
	ProjectUploadMarker func(context.Context, map[string]any, string) (string, error)              `json:"-"`
	// OnAccountUpdated correlates each confirmed update with its local grant
	// after transfer and recovery. The binding stays out of public batch data.
	OnAccountUpdated func(email string, id int64) `json:"-"`
	// BeforeReloginSchedule opts a manual relogin into restoring scheduling
	// after a confirmed account 401. Recheck the server-selected ID under
	// the upload lock. Ordinary imports leave this nil and preserve the switch.
	BeforeReloginSchedule func(ctx context.Context, id string) error `json:"-"`
	// BeforeRepairMutation lets the monitor persist its restart fence only
	// after read-only preparation has passed. It runs before each actual repair
	// write, including lifecycle requests when credentials already match.
	BeforeRepairMutation func(context.Context) error `json:"-"`
}
type Client struct {
	cfg  Config
	http *http.Client
}

func New(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	cfg.GroupIDs = append([]int(nil), cfg.GroupIDs...)
	cfg.ExcludedPlanTypes = NormalizeExcludedPlanTypes(cfg.ExcludedPlanTypes)
	cfg.OpenAIRequestTimezone = strings.TrimSpace(cfg.OpenAIRequestTimezone)
	if cfg.OpenAIRequestTimezone == "" {
		cfg.OpenAIRequestTimezone = DefaultOpenAIRequestTimezone
	}
	return &Client{cfg: cfg, http: &http.Client{Timeout: cfg.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// RemoteError contains status only: response bodies and URLs can contain tokens.
type RemoteError struct{ StatusCode int }

func (e *RemoteError) Error() string { return fmt.Sprintf("Sub2API returned HTTP %d", e.StatusCode) }
func IsRemoteStatus(err error, code int) bool {
	var e *RemoteError
	return errors.As(err, &e) && e.StatusCode == code
}
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	var recovery *UploadRecoveryError
	if errors.As(err, &recovery) {
		return recovery.Error()
	}
	var gate *AuthorizationGateError
	if errors.As(err, &gate) {
		return gate.Error()
	}
	if errors.Is(err, protocol.ErrOAuthExportIdentity) {
		return protocol.ErrOAuthExportIdentity.Error()
	}
	if errors.Is(err, errScopedLoadFactor) {
		return errScopedLoadFactor.Error()
	}
	if errors.Is(err, errScopedBillingRate) {
		return errScopedBillingRate.Error()
	}
	if errors.Is(err, errScopedConflictingGrants) {
		return errScopedConflictingGrants.Error()
	}
	if errors.Is(err, ErrScopedRepairIdentity) {
		return ErrScopedRepairIdentity.Error()
	}
	if errors.Is(err, ErrScopedAdminKey) {
		return ErrScopedAdminKey.Error()
	}
	if errors.Is(err, ErrInvalidOpenAIRequestTimezone) {
		return ErrInvalidOpenAIRequestTimezone.Error()
	}
	if errors.Is(err, ErrMutationOutcomeUnknown) {
		return ErrMutationOutcomeUnknown.Error()
	}
	if errors.Is(err, ErrMutationRejected) {
		return ErrMutationRejected.Error()
	}
	var preparation *uploadPreparationError
	if errors.As(err, &preparation) {
		// Only our closed stage text and the already-sanitized cause may be
		// public. Upstream bodies, URLs and arbitrary error strings stay private.
		return preparation.Error() + "：" + SafeError(preparation.cause)
	}
	var remote *RemoteError
	if errors.As(err, &remote) {
		switch remote.StatusCode {
		case http.StatusUnauthorized:
			return "Sub2API 管理密钥无效或已失效 (HTTP 401)"
		case http.StatusForbidden:
			return "Sub2API 管理密钥权限不足 (HTTP 403)"
		case http.StatusLocked:
			return "Sub2API 目标管理服务已锁定 (HTTP 423)"
		}
		return remote.Error()
	}
	if errors.Is(err, context.Canceled) {
		return "Sub2API operation canceled"
	}
	var network *transport.TransportError
	if errors.As(err, &network) && transport.IsRetryableReadError(err) {
		return "Sub2API " + transport.ReadFailureMessage(err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "Sub2API operation timed out"
	}
	return "Sub2API operation failed"
}

func normalizeBaseURL(raw string) (string, error) {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u == nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("invalid Sub2API base URL")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

type requestOptions struct{ Headers http.Header }

func (c *Client) request(ctx context.Context, method, path string, body any, out any) error {
	return c.requestWithOptions(ctx, method, path, body, out, requestOptions{})
}
func (c *Client) requestWithOptions(ctx context.Context, method, path string, body any, out any, options requestOptions) error {
	base, err := normalizeBaseURL(c.cfg.BaseURL)
	if err != nil {
		return err
	}
	if err := ValidateScopedAdminKey(c.cfg.APIKey); err != nil {
		return err
	}
	u, err := url.Parse(base + "/" + strings.TrimLeft(path, "/"))
	if err != nil {
		return errors.New("invalid Sub2API request path")
	}
	var requestBody []byte
	if body != nil {
		b, e := json.Marshal(body)
		if e != nil {
			return errors.New("invalid Sub2API request body")
		}
		requestBody = b
	}
	if ctx == nil {
		ctx = context.Background()
	}
	attemptTimeout := c.cfg.Timeout
	totalTimeout := attemptTimeout*time.Duration(transport.DefaultNetworkRetries+1) + transport.DefaultNetworkRetryDelay*time.Duration(transport.DefaultNetworkRetries)
	ctx, cancel := context.WithTimeout(ctx, totalTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(string(requestBody)))
	if err != nil {
		return errors.New("invalid Sub2API request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	// Sub2API's admin API uses x-api-key. Never place the key in a URL, body,
	// error, or persisted metadata.
	req.Header.Set("x-api-key", c.cfg.APIKey)
	for key, values := range options.Headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	request := transport.Request{Method: method, URL: u.String(), Headers: req.Header, Body: requestBody, Timeout: attemptTimeout, RetryBeforeSend: method != http.MethodGet && method != http.MethodHead}
	// Reads can recover after a lost response. Mutations retry only when the
	// transport proves that no connection was established for the request.
	responseLimit := int64(16 << 20)
	if out == nil {
		responseLimit = 0
	}
	resp, err := transport.DoHTTPWithRetry(ctx, c.http, request, responseLimit, transport.DefaultNetworkRetries, transport.DefaultNetworkRetryDelay, c.cfg.OnRetry)
	if err != nil {
		// Keep transport evidence and the cancellation sentinel together. A
		// deadline while dialing must remain distinguishable from a sent write
		// whose result is unknown.
		return fmt.Errorf("Sub2API request failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &RemoteError{StatusCode: resp.StatusCode}
	}
	if out == nil {
		return nil
	}
	b := resp.Body
	if len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	if decodeJSONNumbers(b, out) != nil {
		return errors.New("Sub2API returned invalid JSON")
	}
	return nil
}

// Remote credentials and extra are extensible JSON and are written back during
// authorization updates. Preserve number literals instead of rounding unknown
// settings through float64, and require exactly one unambiguous JSON document.
// Duplicate identity or outcome fields cannot authorize a mutation or confirm it.
func decodeJSONNumbers(data []byte, out any) error {
	if err := authmaterial.ValidateUniqueJSONFields(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("invalid trailing JSON data")
	}
	return nil
}
func (c *Client) Groups(ctx context.Context) (any, error) {
	var v any
	if err := c.request(ctx, http.MethodGet, "api/v1/admin/groups/all?platform=openai", nil, &v); err != nil {
		return nil, err
	}
	env, _ := v.(map[string]any)
	items, ok := env["data"].([]any)
	if env["code"] != json.Number("0") || !ok {
		return nil, errors.New("Sub2API 受限分组列表无效")
	}
	rows := sanitizeGroups(items)
	if len(rows) != len(items) {
		return nil, errors.New("Sub2API 受限分组列表包含无效资源")
	}
	return rows, nil
}

func (c *Client) Proxies(ctx context.Context) (any, error) {
	rows, err := c.scopedPages(ctx, "proxies", "", nil)
	if err != nil {
		return nil, err
	}
	items := make([]any, len(rows))
	for i, row := range rows {
		items[i] = row
	}
	return sanitizeProxies(items), nil
}

func sanitizeGroups(v any) []map[string]any {
	out := []map[string]any{}
	for _, item := range asItems(v) {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := intValue(m["id"])
		if id <= 0 {
			continue
		}
		name := stringValue(m["name"])
		if name == "" {
			name = fmt.Sprintf("号池 %d", id)
		}
		status := stringValue(m["status"])
		if status == "" {
			status = "active"
		}
		out = append(out, map[string]any{"id": id, "name": name, "status": status})
	}
	return out
}
func sanitizeProxies(v any) []map[string]any {
	out := []map[string]any{}
	for _, item := range asItems(v) {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := intValue(m["id"])
		if id <= 0 {
			continue
		}
		name, status := stringValue(m["name"]), stringValue(m["status"])
		if name == "" {
			name = fmt.Sprintf("代理 %d", id)
		}
		if status == "" {
			status = "active"
		}
		out = append(out, map[string]any{"id": id, "name": name, "protocol": stringValue(m["protocol"]), "host": stringValue(m["host"]), "port": intValue(m["port"]), "ipAddress": stringValue(m["ip_address"]), "status": status})
	}
	return out
}
func asItems(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case map[string]any:
		if a, ok := x["data"].([]any); ok {
			return a
		}
	}
	return nil
}
func (c *Client) Upload(ctx context.Context, payload any) (any, error) {
	return c.UploadWithOptions(ctx, payload, NewIdempotencyKey())
}

// UploadWithOptions uses one scoped Codex import request per grant and
// verifies the action and remote ID from each individual receipt.
func (c *Client) UploadWithOptions(ctx context.Context, payload any, idempotencyKey string) (any, error) {
	return c.upsertOAuthAccounts(ctx, payload, idempotencyKey)
}

func validHeaderToken(value string) bool {
	return value != "" && len(value) <= 256 && !strings.ContainsAny(value, "\r\n")
}

// ScopedAccountData validates the account detail or mutation receipt for the
// requested ID. The status in a deletion receipt belongs to the former account.
func ScopedAccountData(v any, id string) (map[string]any, bool) {
	env, _ := v.(map[string]any)
	data, _ := env["data"].(map[string]any)
	remoteID, ok := data["id"].(json.Number)
	n, valid := exactJSONInteger(remoteID)
	return data, ok && valid && n > 0 && env["code"] == json.Number("0") &&
		remoteID.String() == id && stringValue(data["status"]) != ""
}

// AccountPublic omits free-form notes and model mappings. The scoped DTO
// does not expose grant email or plan, even if its display name is an email.
func (c *Client) AccountPublic(ctx context.Context, id string) (map[string]any, error) {
	row, err := c.openAIOAuthDetail(ctx, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": intValue(row["id"]), "groupIds": readGroupIDs(row), "status": row["status"]}, nil
}

func (c *Client) openAIOAuthDetail(ctx context.Context, id string) (map[string]any, error) {
	var raw any
	if err := c.request(ctx, http.MethodGet, "api/v1/admin/accounts/"+url.PathEscape(id), nil, &raw); err != nil {
		return nil, err
	}
	row, ok := ScopedAccountData(raw, id)
	if !ok || row["platform"] != "openai" || row["type"] != "oauth" {
		return nil, errors.New("Sub2API 查询未返回对应的 OpenAI OAuth 账号")
	}
	return row, nil
}

func (c *Client) Update(ctx context.Context, id string, payload any) (any, error) {
	var raw any
	if err := c.request(ctx, http.MethodPut, "api/v1/admin/accounts/"+url.PathEscape(id), payload, &raw); err != nil {
		return nil, classifyMutationError(err)
	}
	row, ok := ScopedAccountData(raw, id)
	if !ok {
		return nil, ErrMutationOutcomeUnknown
	}
	return map[string]any{"id": intValue(row["id"]), "status": row["status"]}, nil
}

// ErrorAccounts reads OpenAI OAuth errors in the visible groups.
func (c *Client) ErrorAccounts(ctx context.Context, groupIDs []int) ([]map[string]any, error) {
	return c.openAIOAuthAccounts(ctx, groupIDs, true)
}

// OpenAIAccounts includes every visible OpenAI OAuth account status.
func (c *Client) OpenAIAccounts(ctx context.Context) ([]map[string]any, error) {
	return c.openAIOAuthAccounts(ctx, nil, false)
}

func (c *Client) openAIOAuthAccounts(ctx context.Context, groupIDs []int, errorsOnly bool) ([]map[string]any, error) {
	filter := "&platform=openai&type=oauth"
	if errorsOnly {
		filter += "&status=error"
	}
	return c.scopedPages(ctx, "accounts", filter, func(account map[string]any) (bool, error) {
		platform := stringValue(account["platform"])
		kind := stringValue(account["type"])
		if platform == "" || kind == "" || strings.TrimSpace(platform) != platform || strings.TrimSpace(kind) != kind {
			return false, errors.New("Sub2API 账号列表缺少可识别的平台或账号类型")
		}
		if platform != "openai" || kind != "oauth" {
			return false, nil
		}
		if errorsOnly {
			status := stringValue(account["status"])
			if strings.TrimSpace(status) == "" {
				return false, errors.New("Sub2API 未返回 OAuth 账号状态")
			}
			if status != "error" {
				return false, nil
			}
		}
		return len(groupIDs) == 0 || inGroups(account, groupIDs), nil
	})
}
func inGroups(account map[string]any, wanted []int) bool {
	return groupsContain(readGroupIDs(account), wanted)
}
func AccountEmail(account map[string]any) string {
	for _, parent := range []string{"credentials", "extra"} {
		if m, ok := account[parent].(map[string]any); ok {
			if v, ok := m["email"].(string); ok {
				v = strings.ToLower(strings.TrimSpace(v))
				if emailRe.FindString(v) == v && v != "" {
					return v
				}
			}
		}
	}
	// Public monitor summaries contain only a top-level email. For remote
	// accounts, credentials.email and extra.email remain authoritative.
	if v, ok := account["email"].(string); ok {
		v = strings.ToLower(strings.TrimSpace(v))
		if emailRe.FindString(v) == v && v != "" {
			return v
		}
	}
	if v, ok := account["name"].(string); ok {
		return strings.ToLower(emailRe.FindString(v))
	}
	return ""
}
func (c *Client) Accounts(ctx context.Context) (any, error) {
	return c.OpenAIAccounts(ctx)
}

// InventoryOAuthAccounts uses the same OAuth-only population as the account
// reader. The scoped endpoint exposes group membership in each returned row.
func (c *Client) InventoryOAuthAccounts(ctx context.Context) ([]map[string]any, error) {
	return c.OpenAIAccounts(ctx)
}

// ValidateBaseURL exposes the same validation used before every admin request.
func ValidateBaseURL(raw string) (string, error) { return normalizeBaseURL(raw) }
