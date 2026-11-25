package sub2api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Serialize lookup and writes for one backend across clients. Console handlers
// construct a new Client per request, so a mutex on Client would still allow
// two simultaneous uploads to create the same previously absent account.
var uploadLocks = struct {
	sync.Mutex
	entries map[string]*backendUploadLock
}{entries: map[string]*backendUploadLock{}}

type backendUploadLock struct {
	gate chan struct{}
	refs int
}

func lockBackendUpload(ctx context.Context, backend string) (func(), error) {
	uploadLocks.Lock()
	entry := uploadLocks.entries[backend]
	if entry == nil {
		entry = &backendUploadLock{gate: make(chan struct{}, 1)}
		uploadLocks.entries[backend] = entry
	}
	entry.refs++
	uploadLocks.Unlock()
	releaseRef := func() {
		uploadLocks.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(uploadLocks.entries, backend)
		}
		uploadLocks.Unlock()
	}
	select {
	case entry.gate <- struct{}{}:
		return func() { <-entry.gate; releaseRef() }, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

// Validate the local authorization declaration before dispatch.
var oauthCredentialFields = []string{
	"access_token", "refresh_token", "id_token", "email", "chatgpt_account_id",
	"account_id", "chatgpt_user_id", "user_id", "client_id", "token_type", "scope",
	"expires_at", "expires_in", "organization_id", "plan_type", "subscription_expires_at",
}

func oauthClientID(credentials, extra map[string]any) (string, error) {
	client := strings.TrimSpace(stringValue(credentials["client_id"]))
	metadata := strings.TrimSpace(stringValue(extra["client_id"]))
	if client != "" && metadata != "" && client != metadata {
		return "", errors.New("Sub2API account has conflicting OAuth client identities")
	}
	if client == "" {
		client = metadata
	}
	return client, nil
}

type oauthUploadAccount struct{ account map[string]any }

// A shared email or workspace does not identify an individual authorization.
// The same identity can also have multiple generations with no ordering proof.
type uploadIdentity struct{ email, client, user, workspace string }

func decodeOAuthUpload(payload any) ([]oauthUploadAccount, int, error) {
	data, err := json.Marshal(payload)
	if err != nil || len(data) > 16<<20 {
		return nil, 0, errors.New("invalid Sub2API upload payload")
	}
	var doc struct {
		Accounts []map[string]any `json:"accounts"`
	}
	if decodeJSONNumbers(data, &doc) != nil || len(doc.Accounts) == 0 || len(doc.Accounts) > 10000 {
		return nil, 0, errors.New("Sub2API upload requires OpenAI OAuth accounts")
	}
	accounts := make([]oauthUploadAccount, 0, len(doc.Accounts))
	seen := make(map[uploadIdentity][sha256.Size]byte)
	skipped := 0
	for _, account := range doc.Accounts {
		if stringValue(account["platform"]) != "openai" || stringValue(account["type"]) != "oauth" {
			return nil, 0, errors.New("Sub2API upload accepts only OpenAI OAuth accounts")
		}
		credentials, ok := account["credentials"].(map[string]any)
		if !ok || strings.TrimSpace(stringValue(credentials["access_token"])) == "" {
			return nil, 0, errors.New("Sub2API upload account lacks identity or OAuth credentials")
		}
		extra := cloneMap(account["extra"])
		if err := normalizeOAuthAuthorization(credentials, extra); err != nil {
			return nil, 0, err
		}
		account["extra"] = extra
		email := AccountEmail(account)
		if email == "" {
			return nil, 0, errors.New("Sub2API upload account lacks identity or OAuth credentials")
		}
		for _, key := range oauthCredentialFields {
			value, exists := credentials[key]
			if !exists {
				continue
			}
			// An explicitly unknown subscription date invalidates previous
			// enrichment. It is the only nullable authorization metadata field.
			if key == "subscription_expires_at" && value == nil {
				continue
			}
			if key == "expires_at" || key == "expires_in" {
				if _, valid := nonnegativeInteger(value); !valid {
					if _, err := time.Parse(time.RFC3339, stringValue(value)); key != "expires_at" || err != nil {
						return nil, 0, errors.New("Sub2API upload has invalid OAuth expiry")
					}
				}
				continue
			}
			if _, ok := value.(string); !ok {
				return nil, 0, errors.New("Sub2API upload has invalid OAuth credentials")
			}
		}
		credentials["email"] = email
		user := strings.TrimSpace(stringValue(credentials["chatgpt_user_id"]))
		if user == "" {
			user = strings.TrimSpace(stringValue(credentials["user_id"]))
		}
		identity := uploadIdentity{email: email, client: stringValue(credentials["client_id"]), user: user, workspace: oauthAccountID(credentials, extra)}
		tokens := [3]string{stringValue(credentials["access_token"]), stringValue(credentials["refresh_token"]), stringValue(credentials["id_token"])}
		material, _ := json.Marshal(tokens)
		generation := sha256.Sum256(material)
		if previous, exists := seen[identity]; exists {
			if previous != generation {
				return nil, 0, errScopedConflictingGrants
			}
			skipped++
			continue
		}
		seen[identity] = generation
		accounts = append(accounts, oauthUploadAccount{account: account})
	}
	return accounts, skipped, nil
}

// The remote importer matches the grant under the key's write permissions and
// validates the identity again while holding its transaction lock. List rows
// deliberately contain no grant identity and are never used as upsert keys.
func (c *Client) upsertOAuthAccounts(ctx context.Context, payload any, key string) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	backend, err := normalizeBaseURL(c.cfg.BaseURL)
	if err != nil {
		return nil, &uploadPreparationError{cause: err, stage: "validation"}
	}
	if err := ValidateScopedAdminKey(c.cfg.APIKey); err != nil {
		return nil, &uploadPreparationError{cause: err, stage: "validation"}
	}
	accounts, skipped, err := decodeOAuthUpload(payload)
	if err != nil {
		return nil, &uploadPreparationError{cause: err, stage: "validation"}
	}
	bodies := make([]map[string]any, len(accounts))
	for i, local := range accounts {
		bodies[i], err = BuildScopedCodexImport(local.account, true)
		if err != nil {
			return nil, &uploadPreparationError{cause: err, stage: "validation"}
		}
		if err = c.checkAuthorizationSync(ctx, local.account); err != nil {
			return nil, &uploadPreparationError{cause: err, stage: "authorization"}
		}
	}
	unlock, err := lockBackendUpload(ctx, backend)
	if err != nil {
		return nil, &uploadPreparationError{cause: err, stage: "authorization"}
	}
	defer unlock()
	if c.cfg.LockScopedImport != nil {
		release, err := c.cfg.LockScopedImport()
		if err != nil {
			return nil, &uploadPreparationError{stage: "authorization", cause: err}
		}
		defer release()
	}
	result := map[string]any{"ok": true, "created": float64(0), "updated": float64(0), "success": float64(0),
		"failed": float64(0), "unknown": float64(0), "not_attempted": float64(len(accounts)),
		"skipped": float64(skipped), "total": float64(len(accounts) + skipped), "account_ids": []any{}}
	for i, local := range accounts {
		if err = c.checkAuthorizationSync(ctx, local.account); err == nil && c.cfg.BeforeScopedImport != nil {
			err = c.cfg.BeforeScopedImport(ctx, local.account)
		}
		marker := map[string]any{}
		if err == nil {
			err = c.beginGrantTransfer(ctx, local.account, marker, "")
		}
		if err != nil {
			result["ok"] = false
			return result, &uploadPreparationError{cause: err, stage: "authorization"}
		}
		if proof := stringValue(marker[ProjectMarkerField]); proof != "" {
			bodies[i]["notes"] = proof
		}
		headers := make(http.Header)
		if validHeaderToken(key) {
			idempotencyKey := key
			if len(accounts) > 1 {
				idempotencyKey = fmt.Sprintf("%s-%d", key, i+1)
			}
			if validHeaderToken(idempotencyKey) {
				headers.Set("Idempotency-Key", idempotencyKey)
			}
		}
		var raw any
		err = c.requestWithOptions(ctx, http.MethodPost, scopedImportPath, bodies[i], &raw, requestOptions{Headers: headers})
		action, id := "", int64(0)
		if err == nil {
			action, id, err = ParseScopedImportReceipt(raw)
		}
		result["not_attempted"] = float64(len(accounts) - i - 1)
		if err != nil {
			result["ok"] = false
			if IsMutationOutcomeUnknown(err) {
				result["unknown"] = float64(1)
			} else {
				result["failed"] = float64(1)
			}
			return result, classifyMutationError(err)
		}
		result[action] = result[action].(float64) + 1
		result["success"] = result["success"].(float64) + 1
		result["account_ids"] = append(result["account_ids"].([]any), id)
	}
	return result, nil
}

// The scoped account endpoint paginates only the resources visible to the
// current key. It reports total rather than a page count.
// scopedPages validates each response while walking the visible resource set.
func (c *Client) scopedPages(ctx context.Context, endpoint, filter string) ([]map[string]any, error) {
	const size = 100
	const limit = 100000
	rows := []map[string]any{}
	seen := make(map[int64]bool)
	var expectedTotal int64 = -1
	for page := 1; page <= limit/size; page++ {
		var raw any
		path := fmt.Sprintf("api/v1/admin/%s?page=%d&page_size=%d%s", endpoint, page, size, filter)
		if err := c.request(ctx, http.MethodGet, path, nil, &raw); err != nil {
			return nil, err
		}
		env, _ := raw.(map[string]any)
		data, _ := env["data"].(map[string]any)
		totalValue, isNumber := data["total"].(json.Number)
		total, validTotal := exactJSONInteger(totalValue)
		items, ok := data["items"].([]any)
		if !ok || env["code"] != json.Number("0") || !isNumber || !validTotal || total > limit ||
			data["page_size"] != json.Number("100") || data["page"] != json.Number(strconv.Itoa(page)) ||
			(expectedTotal >= 0 && total != expectedTotal) || int64(len(items)) != min(int64(size), total-int64(len(rows))) {
			return nil, errors.New("Sub2API 受限密钥列表分页不完整")
		}
		expectedTotal = total
		for _, item := range items {
			row, _ := item.(map[string]any)
			number, isNumber := row["id"].(json.Number)
			id, ok := exactJSONInteger(number)
			if !isNumber || !ok || id <= 0 || seen[id] {
				return nil, errors.New("Sub2API 受限列表包含重复或无效的 ID")
			}
			seen[id] = true
			rows = append(rows, row)
		}
		if int64(len(rows)) == total {
			return rows, nil
		}
	}
	return nil, errors.New("Sub2API 分页超过上限")
}

func (c *Client) completeOpenAIAccountList(ctx context.Context, filter string) ([]map[string]any, error) {
	rows, err := c.scopedPages(ctx, "accounts", "&platform=openai"+filter)
	for _, row := range rows {
		if row["platform"] != "openai" || stringValue(row["type"]) == "" {
			return nil, errors.New("Sub2API 受限账户列表返回范围外记录")
		}
	}
	return rows, err
}

// InventoryOAuthAccounts uses the same authorized, type-filtered population for
// the page totals and the records. The scoped endpoint ignores group_id.
func (c *Client) InventoryOAuthAccounts(ctx context.Context) ([]map[string]any, error) {
	return c.completeOpenAIAccountList(ctx, "&type=oauth")
}

func nonnegativeInteger(value any) (int64, bool) {
	if number, ok := value.(json.Number); ok {
		return exactJSONInteger(number)
	}
	if value == float64(0) || value == int(0) || value == int64(0) || value == "0" {
		return 0, true
	}
	n := intValue(value)
	return n, n > 0
}
