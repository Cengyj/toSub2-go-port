package sub2api

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"tosub2-go-port/internal/protocol"
)

const scopedImportPath = "api/v1/admin/accounts/import/codex-session"

var (
	ErrScopedBPS               = errors.New("Sub2API 受限导入无法写入 BPS 路由设置，请在目标服务处理 BPS 授权")
	errScopedConflictingGrants = errors.New("同批次包含同一身份的多份不同授权，请选定当前授权后上传")
	errScopedLoadFactor        = errors.New("Sub2API 负载因子须为 1 到 10000 的整数，也可以留空")
	errScopedBillingRate       = errors.New("Sub2API 受限导入新建账号仅支持计费倍率 1")
)

// BuildScopedCodexImport projects one locally validated grant onto the scoped
// Codex session parser. Source extensions do not become management options.
func BuildScopedCodexImport(row map[string]any, updateExisting bool) (map[string]any, error) {
	credentials := cloneMap(row["credentials"])
	extra := cloneMap(row["extra"])
	if row["platform"] != "openai" || row["type"] != "oauth" || stringValue(credentials["access_token"]) == "" {
		return nil, errors.New("Sub2API 受限导入需要 OpenAI OAuth 授权")
	}
	if err := normalizeOAuthAuthorization(credentials, extra); err != nil {
		return nil, err
	}
	if stringValue(credentials["client_id"]) == protocol.DefaultBPSClientID || extra["openai_excel_bps"] == true {
		return nil, ErrScopedBPS
	}
	content := map[string]any{}
	for _, key := range []string{"access_token", "refresh_token", "id_token", "client_id", "email", "chatgpt_account_id", "chatgpt_user_id", "account_id", "user_id", "plan_type", "organization_id"} {
		if value := stringValue(credentials[key]); value != "" {
			content[key] = value
		}
	}
	if expiry := credentials["expires_at"]; expiry != nil {
		if when, err := time.Parse(time.RFC3339, stringValue(expiry)); err == nil {
			content["expires_at"] = when.UTC().Format(time.RFC3339)
		} else if n, ok := nonnegativeInteger(expiry); ok {
			content["expires_at"] = time.Unix(n, 0).UTC().Format(time.RFC3339)
		} else {
			return nil, errors.New("Sub2API 授权到期时间无效")
		}
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"name":            strings.ToLower(strings.TrimSpace(stringValue(credentials["email"]))),
		"content":         string(encoded),
		"update_existing": updateExisting,
		"group_ids":       []int{},
	}
	for _, key := range []string{"group_ids", "proxy_id", "concurrency", "priority", "load_factor", "rate_multiplier", "auto_pause_on_expired", "expires_at"} {
		if v := row[key]; v != nil {
			body[key] = v
		}
	}
	if raw := body["load_factor"]; raw != nil {
		v, ok := nonnegativeInteger(raw)
		if _, text := raw.(string); text || !ok || v < 1 || v > 10000 {
			return nil, errScopedLoadFactor
		}
		body["load_factor"] = v
	}
	if raw := body["rate_multiplier"]; raw != nil {
		v, ok := nonnegativeInteger(raw)
		if _, text := raw.(string); text || !ok || v != 1 {
			return nil, errScopedBillingRate
		}
		body["rate_multiplier"] = 1
	}
	permitted := map[string]any{}
	for _, key := range []string{"codex_fingerprint_mode", "openai_oauth_responses_websockets_v2_enabled", "openai_oauth_responses_websockets_v2_mode"} {
		if v := extra[key]; v != nil {
			permitted[key] = v
		}
	}
	if len(permitted) > 0 {
		body["extra"] = permitted
	}
	// A base URL from an imported grant has source-service scope. Model
	// mappings are supplied by local upload options.
	if mapping := credentials["model_mapping"]; mapping != nil {
		body["credential_extras"] = map[string]any{"model_mapping": mapping}
	}
	return body, nil
}

// ParseScopedImportReceipt verifies the aggregate counts against the single
// entry's action and account ID. A 200 reply can carry a business rejection.
func ParseScopedImportReceipt(raw any) (string, int64, error) {
	env, _ := raw.(map[string]any)
	data, _ := env["data"].(map[string]any)
	items, _ := data["items"].([]any)
	if env["code"] != json.Number("0") || data["total"] != json.Number("1") || len(items) != 1 {
		return "", 0, ErrMutationOutcomeUnknown
	}
	item, _ := items[0].(map[string]any)
	action := stringValue(item["action"])
	if item["index"] != json.Number("1") || (action != "created" && action != "updated" && action != "failed") {
		return "", 0, ErrMutationOutcomeUnknown
	}
	for _, name := range []string{"created", "updated", "skipped", "failed"} {
		want := json.Number("0")
		if action == name {
			want = json.Number("1")
		}
		if data[name] != want {
			return "", 0, ErrMutationOutcomeUnknown
		}
	}
	if action == "failed" {
		if _, supplied := item["account_id"]; supplied {
			return "", 0, ErrMutationOutcomeUnknown
		}
		// The scoped handler maps database/commit errors to a generic service
		// failure. Only its closed, known rejection messages prove no write.
		switch item["message"] {
		case "操作未授权", "请求参数无效", "账户不存在", "账户正在处理，请稍后重试":
			return "", 0, ErrMutationRejected
		default:
			return "", 0, ErrMutationOutcomeUnknown
		}
	}
	n, ok := item["account_id"].(json.Number)
	id, valid := exactJSONInteger(n)
	if !ok || !valid || id <= 0 {
		return "", 0, ErrMutationOutcomeUnknown
	}
	return action, id, nil
}
