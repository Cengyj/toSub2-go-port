package protocol

import (
	"errors"
	"strings"
)

var ErrOAuthExportIdentity = errors.New("OAuth 授权身份信息冲突或无效，请核实当前已保存授权")

// ValidateOAuthExportIdentity checks evidence already carried by a grant,
// independently of optional model inference. It performs no network request
// and does not validate JWT signatures. Opaque tokens and missing legacy
// metadata remain supported; explicit contradictions are never inferred away.
func ValidateOAuthExportIdentity(credentials, extra map[string]any, expectedEmail string) error {
	_, _, err := checkedExportClaims(credentials, extra, expectedEmail, "")
	return err
}

// OAuthExportClaims contains private, request-local evidence. Consistency of
// the supplied grant does not verify a JWT signature or authorize any action.
type OAuthExportClaims struct {
	Access, ID map[string]any     `json:"-"`
	Metadata   OAuthTokenMetadata `json:"-"`
}

// InspectOAuthExport returns the same claims used by the export identity
// checks, so converters never have to decode either token a second time.
func InspectOAuthExport(credentials, extra map[string]any, expectedEmail string) (OAuthExportClaims, error) {
	return inspectClientExport(credentials, extra, expectedEmail, "")
}

func inspectClientExport(credentials, extra map[string]any, expectedEmail, expectedClient string) (OAuthExportClaims, error) {
	access, id, err := checkedExportClaims(credentials, extra, expectedEmail, expectedClient)
	if err != nil {
		return OAuthExportClaims{}, err
	}
	return OAuthExportClaims{Access: access, ID: id, Metadata: oauthTokenMetadata(access, id)}, nil
}

// InspectCodexExport accepts a legacy export without client metadata but
// rejects explicit evidence of another application. CPA additionally requires
// positive client identification. CLI callers may have their own client.
func InspectCodexExport(credentials, extra map[string]any, expectedEmail string) (OAuthExportClaims, error) {
	return inspectClientExport(credentials, extra, expectedEmail, DefaultCodexClientID)
}

func checkedExportClaims(credentials, extra map[string]any, expectedEmail, expectedClient string) (map[string]any, map[string]any, error) {
	access, err := exportTokenClaims(credentials, "access_token")
	if err != nil {
		return nil, nil, err
	}
	id, err := exportTokenClaims(credentials, "id_token")
	if err != nil {
		return nil, nil, err
	}
	if err := checkExportIdentity(credentials, extra, access, id, expectedEmail, expectedClient); err != nil {
		return nil, nil, err
	}
	return access, id, nil
}

func checkExportIdentity(credentials, extra, access, id map[string]any, expectedEmail, expectedClient string) error {
	email := strings.TrimSpace(expectedEmail)
	member := ""
	for _, source := range append([]map[string]any{credentials, extra}, append(exportIdentityFields(access), exportIdentityFields(id)...)...) {
		if err := bindExportIdentity(&email, source, true, "email"); err != nil {
			return err
		}
		// A workspace can contain several members. Bind explicit ChatGPT
		// member evidence too; OIDC sub and generic user_id use other namespaces.
		if err := bindExportIdentity(&member, source, false, "chatgpt_user_id"); err != nil {
			return err
		}
	}
	if client, err := exportClientIdentity(credentials, extra, access, id); err != nil || expectedClient != "" && client != "" && client != expectedClient {
		return ErrOAuthExportIdentity
	}
	account := ""
	for _, source := range []map[string]any{credentials, extra} {
		if err := bindExportIdentity(&account, source, false, "chatgpt_account_id", "account_id"); err != nil {
			return err
		}
	}
	accessAccount := ""
	for _, source := range exportIdentityFields(access) {
		if err := bindExportIdentity(&accessAccount, source, false, "chatgpt_account_id", "account_id"); err != nil {
			return err
		}
	}
	if accessAccount != "" {
		// Refresh can retain an older ID token for a previous workspace. The
		// current access token is authoritative for that account binding.
		if account != "" && account != accessAccount {
			return ErrOAuthExportIdentity
		}
		return nil
	}
	for _, source := range exportIdentityFields(id) {
		if err := bindExportIdentity(&account, source, false, "chatgpt_account_id", "account_id"); err != nil {
			return err
		}
	}
	return nil
}

// CodexOAuthClient checks the supplied fields and decoded token claims for
// the registered Codex application. Missing client evidence is distinguishable
// from an explicit conflict, so a caller can require positive identification.
func CodexOAuthClient(credentials, extra, access, id map[string]any) (present, compatible bool) {
	client, err := exportClientIdentity(credentials, extra, access, id)
	if err != nil || client != "" && client != DefaultCodexClientID {
		return false, false
	}
	return client != "", true
}

// Generic export validation also supports explicitly configured CLI clients.
func exportClientIdentity(credentials, extra, access, id map[string]any) (string, error) {
	client := ""
	for _, source := range []map[string]any{credentials, extra} {
		if err := bindExportIdentity(&client, source, false, "client_id"); err != nil {
			return "", err
		}
	}
	for _, source := range []map[string]any{access, id} {
		if err := bindExportIdentity(&client, source, false, "client_id", "azp"); err != nil {
			return "", err
		}
	}
	// Access-token aud identifies the resource, not the OAuth application.
	// ID-token aud is its recipient client and can be an audience list.
	return bindExportAudience(client, id)
}

func bindExportAudience(client string, id map[string]any) (string, error) {
	audience, present := id["aud"]
	if !present || audience == nil {
		return client, nil
	}
	audiences, ok := audience.([]any)
	if !ok {
		audiences = []any{audience}
	}
	if len(audiences) == 0 {
		return "", ErrOAuthExportIdentity
	}
	if len(audiences) > 1 {
		// Multiple recipients are valid, but the authorized party must bind
		// the application. Other resource audiences are not client IDs.
		party, _ := id["azp"].(string)
		if strings.TrimSpace(party) == "" || strings.TrimSpace(party) != client {
			return "", ErrOAuthExportIdentity
		}
	}
	matched := false
	for _, value := range audiences {
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return "", ErrOAuthExportIdentity
		}
		if client == "" {
			client = strings.TrimSpace(text)
		}
		matched = matched || strings.TrimSpace(text) == client
	}
	if !matched {
		return "", ErrOAuthExportIdentity
	}
	return client, nil
}

func exportIdentityFields(claims map[string]any) []map[string]any {
	fields := []map[string]any{claims}
	for _, key := range []string{"https://api.openai.com/auth", "auth", "https://api.openai.com/profile"} {
		if nested, ok := claims[key].(map[string]any); ok {
			fields = append(fields, nested)
		}
	}
	return fields
}

func bindExportIdentity(bound *string, source map[string]any, fold bool, keys ...string) error {
	for _, key := range keys {
		raw, present := source[key]
		if !present || raw == nil {
			continue
		}
		value, ok := raw.(string)
		if !ok {
			return ErrOAuthExportIdentity
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if *bound != "" && *bound != value && !(fold && strings.EqualFold(*bound, value)) {
			return ErrOAuthExportIdentity
		}
		*bound = value
	}
	return nil
}

func exportTokenClaims(credentials map[string]any, key string) (map[string]any, error) {
	raw, present := credentials[key]
	if !present || raw == nil || raw == "" {
		return nil, nil
	}
	token, ok := raw.(string)
	if !ok || strings.ContainsAny(token, " \t\r\n\x00") {
		return nil, ErrOAuthExportIdentity
	}
	if strings.Count(token, ".") != 2 {
		return nil, nil
	}
	claims, err := DecodeJWTClaims(token)
	if err != nil {
		return nil, ErrOAuthExportIdentity
	}
	return claims, nil
}
