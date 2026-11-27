package inventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"tosub2-go-port/internal/accountplan"
	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/protocol"
)

type candidate struct {
	item        Item
	material    Material
	fingerprint string
	aliases     []string
}
type planned struct {
	ImportResult
	candidate *candidate
}

func object(raw []byte) (map[string]any, error) {
	var value map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&value) != nil || value == nil {
		return nil, ErrInvalid
	}
	return value, nil
}
func rejected(file, idx int, code string) planned {
	return planned{ImportResult: ImportResult{FileIndex: file, ItemIndex: idx, Status: "rejected", Code: code}}
}

func parseFiles(files []File) ([]planned, error) {
	if len(files) == 0 || len(files) > MaxFiles {
		return nil, ErrInvalid
	}
	var result []planned
	total := 0
	for i, file := range files {
		total += len(file.Data)
		// Each file, including an empty or rejected file, emits at least one
		// receipt. Never publish more entries than readBatch will accept.
		if total > MaxBatchBytes || len(result) >= MaxItems {
			return nil, ErrInvalid
		}
		raw := bytes.TrimSpace(file.Data)
		if len(raw) == 0 || len(file.Data) > MaxFileBytes || !utf8.Valid(raw) || !json.Valid(file.Data) {
			result = append(result, rejected(i+1, 0, "INVALID_FILE"))
			continue
		}
		// Arrays are split before item validation so one ambiguous item cannot
		// cause an otherwise valid sibling to be silently accepted or discarded.
		var entries []json.RawMessage
		var err error
		var container json.RawMessage
		var wrapperScoped bool
		switch raw[0] {
		case '[':
			if entries, err = entryList(raw, MaxItems-len(result)); err != nil {
				return nil, ErrInvalid
			}
		case '{':
			var envelope map[string]json.RawMessage
			if json.Unmarshal(raw, &envelope) != nil {
				return nil, ErrInvalid
			}
			if _, ok := envelope["accounts"]; !ok {
				entries = []json.RawMessage{raw}
				break
			}
			// Validate all wrapper keys separately from its items. Rebuild the
			// top level with an empty account list for exact key/depth checking.
			if !uniqueTop(raw) {
				result = append(result, rejected(i+1, 0, "AMBIGUOUS_WRAPPER"))
				continue
			}
			list := envelope["accounts"]
			delete(envelope, "accounts")
			container, _ = json.Marshal(envelope)
			if !supportedSub2Envelope(envelope) ||
				len(container) > MaxItemBytes || authmaterial.ContainsLoginSessionJSON(container) || !validProxies(envelope["proxies"]) || len(list) == 0 || list[0] != '[' {
				result = append(result, rejected(i+1, 0, "UNSUPPORTED_WRAPPER"))
				continue
			}
			wrapperFields, _ := object(container)
			if ambiguousFields(wrapperFields) {
				result = append(result, rejected(i+1, 0, "AMBIGUOUS_WRAPPER"))
				continue
			}
			wrapperScoped = sourceRefs(wrapperFields)
			if entries, err = entryList(list, MaxItems-len(result)); err != nil {
				return nil, err
			}
		default:
			result = append(result, rejected(i+1, 0, "UNSUPPORTED_FORMAT"))
			continue
		}
		if len(entries) == 0 {
			result = append(result, rejected(i+1, 0, "EMPTY_FILE"))
			continue
		}
		if len(result)+len(entries) > MaxItems {
			return nil, ErrInvalid
		}
		for j, entry := range entries {
			p := rejected(i+1, j+1, "INVALID_ITEM")
			if len(entry) <= MaxItemBytes && !authmaterial.ContainsLoginSessionJSON(entry) {
				value, code := parseEntry(entry, container)
				p.Code = code
				if value != nil {
					value.item.ScopedReferences = value.item.ScopedReferences || wrapperScoped
					value.material.Name = file.Name
					value.item.FileIndex, value.item.ItemIndex = i+1, j+1
					p.ID, p.Status, p.candidate = value.item.ID, "save_pending", value
				}
			}
			result = append(result, p)
		}
	}
	return result, nil
}

// Sub2API 2.24.3 ExportData emits exported_at/proxies/accounts, omitting its
// optional type/version fields. Recognize that exact header independently of
// the versioned format; unknown explicit versions must never fall through.
func supportedSub2Envelope(envelope map[string]json.RawMessage) bool {
	_, hasType := envelope["type"]
	_, hasVersion := envelope["version"]
	if hasType || hasVersion {
		var typ string
		var version int
		return hasType && hasVersion && json.Unmarshal(envelope["type"], &typ) == nil && typ == "sub2api-data" &&
			json.Unmarshal(envelope["version"], &version) == nil && version == 1
	}
	var exportedAt string
	if json.Unmarshal(envelope["exported_at"], &exportedAt) != nil || envelope["proxies"] == nil {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, exportedAt)
	return err == nil
}

func entryList(raw []byte, maximum int) ([]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, err := d.Token(); err != nil {
		return nil, ErrInvalid
	}
	var result []json.RawMessage
	for d.More() {
		if len(result) >= maximum {
			return nil, ErrInvalid
		}
		var item json.RawMessage
		if d.Decode(&item) != nil {
			return nil, ErrInvalid
		}
		result = append(result, item)
	}
	return result, nil
}
func uniqueTop(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, err := d.Token(); err != nil {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		t, err := d.Token()
		k, ok := t.(string)
		if err != nil || !ok {
			return false
		}
		name := semanticKey(k)
		if seen[name] {
			return false
		}
		seen[name] = true
		var discard json.RawMessage
		if d.Decode(&discard) != nil {
			return false
		}
	}
	return true
}
func validProxies(raw json.RawMessage) bool {
	if raw == nil {
		return true
	}
	var proxies []map[string]json.RawMessage
	if json.Unmarshal(raw, &proxies) != nil || proxies == nil {
		return false
	}
	for _, proxy := range proxies {
		if proxy == nil {
			return false
		}
	}
	return true
}

func pick(src map[string]any, keys ...string) map[string]any {
	out := make(map[string]any)
	for _, k := range keys {
		if v, has := src[k]; has {
			out[k] = v
		}
	}
	return out
}

// The Go target schemas use several spellings for the same named fields.
// Unknown extension keys retain their exact spelling and JSON values.
var separators = strings.NewReplacer("_", "", "-", "")

func semanticKey(key string) string {
	fold := strings.ToLower(separators.Replace(key))
	switch fold {
	case "type", "version", "exportedat", "platform", "provider", "accounts", "proxies", "credentials", "extra", "clientid", "email", "accountid", "chatgptaccountid", "chatgptuserid", "accesstoken", "refreshtoken", "idtoken", "expiresat", "priority", "concurrency", "loadfactor", "ratemultiplier", "autopauseonexpired", "proxykey", "proxyid", "proxyurl", "groupid", "groupids", "groupnames":
		return fold
	}
	return key
}
func ambiguousFields(value any) bool {
	switch fields := value.(type) {
	case []any:
		for _, v := range fields {
			if ambiguousFields(v) {
				return true
			}
		}
	case map[string]any:
		seen := make(map[string]bool, len(fields))
		for k, v := range fields {
			name := semanticKey(k)
			if seen[name] || ambiguousFields(v) {
				return true
			}
			seen[name] = true
		}
	}
	return false
}
func sourceRefs(value any) bool {
	switch fields := value.(type) {
	case []any:
		for _, v := range fields {
			if sourceRefs(v) {
				return true
			}
		}
	case map[string]any:
		for k, v := range fields {
			switch strings.ToLower(separators.Replace(k)) {
			case "proxy", "proxies", "proxyref", "proxykey", "proxyid", "proxyurl", "group", "groups", "groupid", "groupids", "groupref", "groupkey", "groupkeys", "groupnames":
				switch x := v.(type) {
				case nil:
					continue
				case []any:
					if len(x) == 0 {
						continue
					}
				case string:
					if strings.TrimSpace(x) == "" {
						continue
					}
				}
				return true
			}
			if sourceRefs(v) {
				return true
			}
		}
	}
	return false
}
func identifiers(fold bool, values ...any) (string, bool) {
	var out string
	for _, v := range values {
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok || len(s) > 512 || strings.ContainsAny(s, "\r\n\t\x00") || s != strings.TrimSpace(s) {
			return "", false
		}
		if s == "" {
			continue
		}
		if fold {
			s = strings.ToLower(s)
		}
		if out != "" && s != out {
			return "", false
		}
		out = s
	}
	return out, true
}
func textField(m map[string]any, k string) string { v, _ := m[k].(string); return v }
func validLoadFactor(n json.Number) bool {
	value, err := n.Int64()
	return err == nil && value >= 1 && value <= 10000
}

func validateTypes(doc map[string]any, text, numbers, booleans []string) bool {
	for _, k := range text {
		if v, ok := doc[k]; ok {
			if _, ok := v.(string); !ok {
				return false
			}
		}
	}
	for _, k := range numbers {
		if v, ok := doc[k]; ok {
			if _, ok := v.(json.Number); !ok {
				return false
			}
		}
	}
	for _, k := range booleans {
		if v, ok := doc[k]; ok {
			if _, ok := v.(bool); !ok {
				return false
			}
		}
	}
	return true
}
func normalizedExpiry(v any) (time.Time, bool) {
	if v == nil {
		return time.Time{}, true
	}
	var s string
	switch x := v.(type) {
	case string:
		if x == "" {
			return time.Time{}, true
		}
		if t, e := time.Parse(time.RFC3339Nano, x); e == nil {
			return t.UTC(), true
		}
		s = x
	case json.Number:
		s = x.String()
	default:
		return time.Time{}, false
	}
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil || n < 0 || n > 253402300799 {
		return time.Time{}, false
	}
	return time.Unix(n, 0).UTC(), true
}

func parseEntry(raw, container json.RawMessage) (*candidate, string) {
	doc, err := object(raw)
	if err != nil {
		return nil, "UNSUPPORTED_FORMAT"
	}
	if ambiguousFields(doc) {
		return nil, "AMBIGUOUS_FIELDS"
	}
	for _, key := range []string{"platform", "provider"} {
		if p, ok := doc[key]; ok && p != "openai" && p != "codex" {
			return nil, "UNSUPPORTED_PROVIDER_OR_FORMAT"
		}
	}
	var cred, extra, account map[string]any
	if value, present := doc["extra"]; present {
		var ok bool
		if extra, ok = value.(map[string]any); !ok {
			return nil, "INVALID_EXTRA"
		}
	}
	var source string
	switch {
	case doc["type"] == "codex" && len(container) == 0:
		source = "cpa"
		cred = pick(doc, "access_token", "refresh_token", "id_token", "email", "account_id", "chatgpt_account_id", "chatgpt_user_id", "client_id", "plan_type", "last_refresh", "openai_excel_bps")
		if v, ok := doc["expired"]; ok {
			cred["expires_at"] = v
		}
		account = map[string]any{"platform": "openai", "type": "oauth", "credentials": cred}
		if extra != nil {
			account["extra"] = extra
		}
	case doc["type"] == "oauth" && doc["platform"] == "openai":
		source = "sub2api"
		cred, _ = doc["credentials"].(map[string]any)
		account = doc
	default:
		return nil, "UNSUPPORTED_PROVIDER_OR_FORMAT"
	}
	if cred == nil || !validateTypes(cred, []string{"access_token", "refresh_token", "id_token", "email", "client_id", "account_id", "chatgpt_account_id", "chatgpt_user_id", "plan_type", "last_refresh", "organization_id", "subscription_expires_at"}, nil, []string{"openai_excel_bps"}) ||
		!validateTypes(doc, []string{"name"}, []string{"concurrency", "priority", "rate_multiplier", "weight"}, []string{"auto_pause_on_expired", "disabled"}) ||
		!validateTypes(extra, []string{"chatgpt_user_id", "organization_id", "plan_type", "openai_oauth_responses_websockets_v2_mode", "privacy_mode"}, nil, []string{"openai_long_context_billing_enabled", "openai_oauth_responses_websockets_v2_enabled", "openai_excel_bps"}) {
		return nil, "INVALID_FIELD_TYPE"
	}
	if value := account["load_factor"]; value != nil {
		number, ok := value.(json.Number)
		if !ok || !validLoadFactor(number) {
			return nil, "INVALID_FIELD_TYPE"
		}
	}
	for _, key := range []string{"access_token", "refresh_token", "id_token"} {
		if strings.IndexFunc(textField(cred, key), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return nil, "INVALID_GRANT_OR_IDENTITY"
		}
	}
	for _, key := range []string{"concurrency", "priority", "weight"} {
		if n, ok := doc[key].(json.Number); ok {
			if _, e := n.Int64(); e != nil {
				return nil, "INVALID_FIELD_TYPE"
			}
		}
	}
	if v, ok := cred["expires_at"]; ok && v == nil {
		return nil, "INVALID_EXPIRY"
	}
	expires, ok := normalizedExpiry(cred["expires_at"])
	if !ok {
		return nil, "INVALID_EXPIRY"
	}
	// Existing converter independently checks grant/client evidence including
	// ID-token audiences and conflicting user-supplied provider declarations.
	if _, err = cpa.BuildAuthFile(account); err != nil {
		if errors.Is(err, cpa.ErrUnsupportedAuthorization) {
			return nil, "INCOMPATIBLE_OAUTH_CLIENT"
		}
		return nil, "INVALID_GRANT_OR_IDENTITY"
	}
	tokens := protocol.TokenSet{AccessToken: textField(cred, "access_token"), RefreshToken: textField(cred, "refresh_token"), IDToken: textField(cred, "id_token")}
	meta := protocol.ExtractOAuthTokenMetadata(tokens)
	email, ok := identifiers(true, cred["email"], extra["email"], meta.Email)
	if !ok {
		return nil, "IDENTITY_CONFLICT"
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 320 {
		return nil, "INVALID_EMAIL"
	}
	user, ok := identifiers(false, cred["chatgpt_user_id"], extra["chatgpt_user_id"])
	if !ok {
		return nil, "IDENTITY_CONFLICT"
	}
	// Compare explicitly named person claims in each token. OIDC sub and
	// generic user_id are separate namespaces from chatgpt_user_id.
	for _, token := range []string{tokens.AccessToken, tokens.IDToken} {
		claims, _ := protocol.DecodeJWTClaims(token)
		for _, scope := range []string{"", "auth", "https://api.openai.com/auth"} {
			fields := claims
			if scope != "" {
				fields, _ = claims[scope].(map[string]any)
			}
			if user, ok = identifiers(false, user, fields["chatgpt_user_id"]); !ok {
				return nil, "IDENTITY_CONFLICT"
			}
		}
	}
	workspace, ok := identifiers(false, cred["chatgpt_account_id"], cred["account_id"], extra["chatgpt_account_id"], extra["account_id"], meta.ChatGPTAccountID)
	if !ok || workspace == "" {
		return nil, "IDENTITY_CONFLICT"
	}
	for _, field := range []string{email, user, workspace} {
		for _, secret := range []string{tokens.AccessToken, tokens.RefreshToken, tokens.IDToken} {
			if secret != "" && (secret == field || len(secret) >= 12 && strings.Contains(field, secret)) {
				return nil, "INVALID_PUBLIC_IDENTITY"
			}
		}
	}
	if meta.ExpiresAt > 0 {
		jwtExpiry := time.Unix(meta.ExpiresAt, 0).UTC()
		if expires.IsZero() || jwtExpiry.Before(expires) {
			expires = jwtExpiry
		}
	}
	client := protocol.DefaultCodexClientID
	id := IdentityID(client, user, workspace, email)
	fingerprint := hashParts("grant-v1", tokens.AccessToken, tokens.RefreshToken)
	safeCred := pick(cred, "access_token", "refresh_token", "id_token", "plan_type", "last_refresh", "organization_id", "subscription_expires_at", "expires_at")
	safeCred["email"], safeCred["chatgpt_account_id"], safeCred["client_id"] = email, workspace, client
	if user != "" {
		safeCred["chatgpt_user_id"] = user
	}
	safeExtra := pick(extra, "openai_long_context_billing_enabled", "openai_oauth_responses_websockets_v2_enabled", "openai_oauth_responses_websockets_v2_mode", "privacy_mode")
	safeExtra["email"], safeExtra["client_id"], safeExtra["chatgpt_account_id"] = email, client, workspace
	if user != "" {
		safeExtra["chatgpt_user_id"] = user
	}
	safeAccount := pick(account, "concurrency", "priority", "load_factor", "rate_multiplier", "auto_pause_on_expired")
	safeAccount["name"], safeAccount["platform"], safeAccount["type"] = "oauth---"+email, "openai", "oauth"
	safeAccount["credentials"], safeAccount["extra"] = safeCred, safeExtra
	current, err := json.Marshal(safeAccount)
	if err != nil {
		return nil, "INVALID_ITEM"
	}
	scoped := sourceRefs(doc)
	i := Item{ID: id, ClientID: client, Email: email, UserID: user, Workspace: workspace, Plan: accountplan.FromAccount(account), Source: source, Compatible: []string{"cpa", "sub2api"}, ScopedReferences: scoped, ExpiresAt: expires}
	return &candidate{item: i, material: Material{Schema: 1, ID: id, Generation: 1, Format: source, Source: raw, Container: container, Current: current}, fingerprint: fingerprint, aliases: []string{
		hashParts("email", client, workspace, email),
		hashParts("access", tokens.AccessToken),
		hashParts("refresh", tokens.RefreshToken),
	}}, "PARSED"
}
