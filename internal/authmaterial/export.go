package authmaterial

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

var errInvalidJSON = errors.New("invalid or ambiguous JSON")
var keyNormalizer = strings.NewReplacer("_", "", "-", "", " ", "")

const maxAuthDepth = 64

// ValidateUnambiguousJSON checks every object before a typed decoder can discard
// duplicate fields. It never includes remote field names or values in errors.
func ValidateUnambiguousJSON(data []byte) error { return inspectJSON(data, 0, false) }

// ValidateUniqueJSONFields rejects duplicate object fields while preserving
// encoding/json's syntax and nesting limits for opaque provider metadata.
// Existing authentication/export boundaries retain their stricter depth limit.
func ValidateUniqueJSONFields(data []byte) error {
	if !validProviderJSON(data) {
		return errInvalidJSON
	}
	return nil
}

// Export containers intentionally preserve vendor metadata, but cannot serve as
// an alternate archive for authentication cookies or unfinished OAuth inputs.
// This rejects a contaminated export instead of deleting unknown business data.
func ContainsLoginSessionJSON(data []byte) bool {
	return inspectJSON(data, 0, true) != nil
}

func loginSessionKey(key string) bool {
	switch strings.ToLower(keyNormalizer.Replace(key)) {
	case "cookie", "cookies", "setcookie", "cookieref", "cookiestate", "cookiesnapshot", "sessioncookies", "logincheckpoint", "loginsession", "websession", "callbackurl", "codeverifier", "codechallenge", "oauthstate", "authorizationcode", "clientauthsession", "oaiclientauthsession", "pendingoauthcode", "authsessionloggingid", "transportsession", "sessionref", "previoussessionref", "recoverycheckpoint", "preparationcheckpoint", "reauthenticationpreviouscheckpoint", "initialloginprogress":
		return true
	}
	return false
}

// A complete JSON container encoded in a string is another export boundary.
// Preserve ordinary text, including strings that only look like JSON.
func encodedContainer(value string) []byte {
	value = strings.TrimSpace(value)
	if value == "" || (value[0] != '{' && value[0] != '[') {
		return nil
	}
	data := []byte(value)
	if !json.Valid(data) {
		return nil
	}
	return data
}

// Keep the portable decoder as a reference for differential tests as well as
// for toolchains without jsontext.
func inspectDocument(data []byte, depth int, rejectSessions bool, maxDepth int) error {
	return inspectPortable(data, depth, rejectSessions, maxDepth, nil, nil)
}

func inspectPortable(data []byte, depth int, rejectSessions bool, maxDepth int, schema *metadataSchema, collection *metadataCollection) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := inspectValue(decoder, depth, rejectSessions, maxDepth, schema, collection); err != nil {
		return errInvalidJSON
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errInvalidJSON
	}
	return nil
}

func inspectValue(decoder *json.Decoder, depth int, rejectSessions bool, maxDepth int, schema *metadataSchema, collection *metadataCollection) error {
	if depth > maxDepth {
		return errInvalidJSON
	}
	token, err := decoder.Token()
	if err != nil {
		return errInvalidJSON
	}
	delim, container := token.(json.Delim)
	if !container {
		if value, ok := token.(string); ok && rejectSessions {
			if encoded := encodedContainer(value); encoded != nil {
				return inspectDocument(encoded, depth+1, true, maxDepth)
			}
		}
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			token, err := decoder.Token()
			key, ok := token.(string)
			key, child := schema.member(key)
			if err != nil || !ok || seen[key] || (rejectSessions && loginSessionKey(key)) {
				return errInvalidJSON
			}
			seen[key] = true
			if collection != nil && depth == len(collection.path) && !collection.add() {
				return errInvalidJSON
			}
			var nested *metadataCollection
			if collection != nil && depth < len(collection.path) && strings.EqualFold(key, collection.path[depth]) {
				nested = collection
			}
			if err := inspectValue(decoder, depth+1, rejectSessions, maxDepth, child, nested); err != nil {
				return err
			}
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
			return errInvalidJSON
		}
	case '[':
		if schema != nil {
			schema = schema.elem
		}
		for decoder.More() {
			if collection != nil && depth == len(collection.path) && !collection.add() {
				return errInvalidJSON
			}
			if err := inspectValue(decoder, depth+1, rejectSessions, maxDepth, schema, nil); err != nil {
				return err
			}
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
			return errInvalidJSON
		}
	default:
		return errInvalidJSON
	}
	return nil
}
