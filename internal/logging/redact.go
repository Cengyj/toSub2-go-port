package logging

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"
)

const Redacted = "[REDACTED]"

// SensitiveKey treats camelCase, snake_case, dashes and case consistently.
// Callers must never pass unknown, unlabelled secrets in free-form messages.
func SensitiveKey(key string) bool {
	var b strings.Builder
	for _, r := range strings.ToLower(key) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	k := b.String()
	switch k {
	case "password", "newpassword", "oldpassword", "passwd", "totp", "totpsecret", "totpsetupsecret", "totpsetupuri", "2fakey", "secret", "apikey", "adminapikey", "sub2apiadminapikey", "authorization", "proxyauthorization", "cookie", "cookies", "setcookie", "otp", "emailotp", "phoneotp", "smsotp", "mfaotp", "verificationcode", "securitycode", "emailcode", "smscode", "phonecode", "mfacode", "codeverifier", "codechallenge", "csrf", "nonce", "credentials", "mailheaders", "mailrequestheaders", "mailrequestbody", "mailbody", "passwordaddresult", "authsessionloggingid", "clientauthsession", "oaiclientauthsession", "transportsession", "sessionref", "previoussessionref", "callbackurl", "authorizationcode", "oauthstate", "logincheckpoint", "loginsession", "cookieref", "cookiestate", "cookiesnapshot", "sessioncookies", "websession", "recoverycheckpoint", "preparationcheckpoint", "reauthenticationpreviouscheckpoint", "initialloginprogress", "authpage", "openaiauthpage":
		return true
	}
	for _, suffix := range []string{"password", "secret", "apikey", "token", "cookie"} {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

var urlPattern = regexp.MustCompile(`(?i)(?:https?|socks5h?|otpauth)://[^\s<>"'\x60]+`)
var authPattern = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[A-Za-z0-9_~+/=.-]+`)
var scopedAdminKeyPattern = regexp.MustCompile(`adm_sc_[0-9a-f]{24}_[0-9a-f]{64}`)
var openAICredentialPattern = regexp.MustCompile(`\b(?:sk-|rt_)[A-Za-z0-9_-]{16,}`)
var jwtPattern = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{3,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
var secretAssignment = regexp.MustCompile(`(?i)(["']?(?:[a-z0-9_-]*(?:password|secret|api[_-]?key|token|cookie)|credentials|authorization|proxy[_-]?authorization|set[_-]?cookie|code[_-]?verifier|code[_-]?challenge|totp|(?:openai[_-]?)?auth[_-]?page|auth[_-]?session[_-]?logging[_-]?id|(?:oai[_-]?)?client[_-]?auth[_-]?session|transport[_-]?session|(?:previous[_-]?)?session[_-]?ref|callback[_-]?url|authorization[_-]?code|oauth[_-]?state|login[_-]?checkpoint|login[_-]?session|cookie[_-]?(?:ref|state|snapshot)|session[_-]?cookies|web[_-]?session|(?:recovery|preparation)[_-]?checkpoint|reauthentication[_-]?previous[_-]?checkpoint|initial[_-]?login[_-]?progress|2fa[_-]?key|otp|email[_-]?otp|phone[_-]?otp|sms[_-]?otp|mfa[_-]?otp|(?:verification|email|sms|security|phone|mfa)[_-]?code|csrf|nonce)["']?\s*[:=]\s*)("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&}\]]+)`)

// Unquoted and single-quoted container assignments also appear in transport
// diagnostics. Consume their whole JSON value, including subsequent lines.
var authenticationContainer = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])["']?([a-z0-9_-]+)["']?\s*[:=]\s*[\[{]`)

var headerLines = regexp.MustCompile(`(?im)((?:^|\n)\s*(?:set-cookie|cookie|authorization|proxy-authorization|x-api-key|(?:openai[_-]?)?auth[_-]?page)\s*:\s*)[^\r\n]+`)
var contextualCode = regexp.MustCompile(`(?i)((?:(?:verification|security|email|phone|sms|mfa|2fa|one[- ]time)[ _-]*(?:code|otp)|\botp|\btotp|验证码|校验码)\s*(?:(?:is\s+)|[:=：为是]\s*|\s+))[A-Za-z0-9]{4,10}\b`)
var verificationSuffix = regexp.MustCompile(`(?i)\b[0-9]{6}(\s+for\s+verification\b)`)
var jsonAssignment = regexp.MustCompile(`"(?:\\.|[^"\\])*"\s*:\s*`)

// Decode the key and consume the whole JSON value. Regex replacement of the
// first line cannot protect pretty-printed arrays, escaped keys, or nested
// private objects. An unterminated private value hides the remaining fragment.
func redactJSONAssignments(text string) string {
	var out strings.Builder
	end := 0
	for _, match := range jsonAssignment.FindAllStringIndex(text, -1) {
		if match[0] < end {
			continue
		}
		keyText := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text[match[0]:match[1]]), ":"))
		var key string
		if json.Unmarshal([]byte(keyText), &key) != nil || !SensitiveKey(key) {
			continue
		}
		valueStart := match[1]
		if valueStart >= len(text) {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(text[valueStart:]))
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			if text[valueStart] != '{' && text[valueStart] != '[' && text[valueStart] != '"' {
				continue
			}
			out.WriteString(text[end:valueStart])
			out.WriteString(`"` + Redacted + `"`)
			return out.String()
		}
		out.WriteString(text[end:valueStart])
		out.WriteString(`"` + Redacted + `"`)
		end = valueStart + int(decoder.InputOffset())
	}
	if end == 0 {
		return text
	}
	out.WriteString(text[end:])
	return out.String()
}

func redactAuthenticationContainers(text string) string {
	var out strings.Builder
	end := 0
	for _, match := range authenticationContainer.FindAllStringSubmatchIndex(text, -1) {
		if match[0] < end || !SensitiveKey(text[match[2]:match[3]]) {
			continue
		}
		valueStart := match[1] - 1
		if strings.HasPrefix(text[valueStart:], Redacted) {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(text[valueStart:]))
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			out.WriteString(text[end:valueStart])
			out.WriteString(Redacted)
			return out.String()
		}
		out.WriteString(text[end:valueStart])
		out.WriteString(Redacted)
		end = valueStart + int(decoder.InputOffset())
	}
	if end == 0 {
		return text
	}
	out.WriteString(text[end:])
	return out.String()
}

// URL credentials include userinfo, API-key parameters and OAuth callback
// values. Keep the original spelling of service addresses and public options.
func SensitiveURLParameter(key string) bool {
	switch strings.ToLower(key) {
	case "key", "code", "state", "sig", "signature", "x-amz-signature":
		return true
	}
	return SensitiveKey(key)
}

func redactURL(raw string) string {
	// Text in JSON diagnostics may have a JSON-escaped ampersand. Split
	// parameters on the decoded separator even when their keys are escaped.
	raw = strings.ReplaceAll(raw, `\u0026`, "&")
	u, err := url.Parse(strings.ReplaceAll(raw, Redacted, url.QueryEscape(Redacted)))
	if err != nil {
		return Redacted
	}
	modified := false
	if _, present := u.User.Password(); present {
		u.User = url.UserPassword(u.User.Username(), Redacted)
		modified = true
	}
	redactParams := func(parameters string) string {
		pairs := strings.Split(parameters, "&")
		for i, pair := range pairs {
			k, v, ok := strings.Cut(pair, "=")
			key, err := url.QueryUnescape(k)
			if ok && v != "" && err == nil && SensitiveURLParameter(key) {
				pairs[i] = k + "=" + url.QueryEscape(Redacted)
				modified = true
			}
		}
		return strings.Join(pairs, "&")
	}
	u.RawQuery = redactParams(u.RawQuery)
	if strings.Contains(u.Fragment, "=") {
		u.Fragment = redactParams(u.Fragment)
	}
	if modified {
		return u.String()
	}
	return raw
}

func RedactText(text string) string {
	text = redactJSONAssignments(text)
	text = redactAuthenticationContainers(text)
	text = headerLines.ReplaceAllString(text, "${1}"+Redacted)
	text = urlPattern.ReplaceAllStringFunc(text, redactURL)
	text = authPattern.ReplaceAllString(text, "[AUTH REDACTED]")
	text = jwtPattern.ReplaceAllString(text, Redacted)
	text = openAICredentialPattern.ReplaceAllString(text, Redacted)
	text = scopedAdminKeyPattern.ReplaceAllString(text, Redacted)
	// Every secretAssignment match requires a literal ':' or '=' separator.
	// Most ordinary event lines have neither character;
	// avoid the large alternation only when a match is impossible. Independent
	// URL, bearer/JWT, contextual OTP and known-secret protections still run.
	if strings.ContainsAny(text, ":=") {
		text = secretAssignment.ReplaceAllString(text, "${1}"+Redacted)
	}
	text = contextualCode.ReplaceAllString(text, "${1}"+Redacted)
	return verificationSuffix.ReplaceAllString(text, Redacted+"${1}")
}

func RedactKnown(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, Redacted)
		}
	}
	return RedactText(text)
}
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	msg := RedactText(err.Error())
	runes := []rune(msg)
	if len(runes) > 512 {
		return string(runes[:512])
	}
	return msg
}

// RedactValue returns a separate JSON-safe value; it never mutates source data.
// Depth and collection limits avoid recursive/cyclic values and unbounded logs.
func RedactValue(value any) any { return redactReflect(reflect.ValueOf(value), 0) }
func redactReflect(v reflect.Value, depth int) any {
	if !v.IsValid() {
		return nil
	}
	if depth > 12 {
		return Redacted
	}
	if v.CanInterface() {
		switch x := v.Interface().(type) {
		case error:
			return SafeError(x)
		case time.Time:
			return x
		case []byte:
			return Redacted
		}
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		return redactReflect(v.Elem(), depth+1)
	case reflect.String:
		return RedactText(v.String())
	case reflect.Bool:
		return v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return v.Uint()
	case reflect.Float32, reflect.Float64:
		return v.Float()
	case reflect.Map:
		out := map[string]any{}
		it := v.MapRange()
		count := 0
		for it.Next() {
			count++
			if count > 1000 {
				out["_truncated"] = true
				break
			}
			k := fmt.Sprint(it.Key().Interface())
			if SensitiveKey(k) {
				out[k] = Redacted
			} else {
				out[k] = redactReflect(it.Value(), depth+1)
			}
		}
		return out
	case reflect.Slice, reflect.Array:
		limit := v.Len()
		if limit > 1000 {
			limit = 1000
		}
		out := make([]any, limit)
		for i := 0; i < limit; i++ {
			out[i] = redactReflect(v.Index(i), depth+1)
		}
		return out
	case reflect.Struct:
		out := map[string]any{}
		typ := v.Type()
		for i := 0; i < v.NumField(); i++ {
			f := typ.Field(i)
			if f.PkgPath != "" {
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			if SensitiveKey(name) {
				out[name] = Redacted
			} else {
				out[name] = redactReflect(v.Field(i), depth+1)
			}
		}
		return out
	default:
		return Redacted
	}
}
