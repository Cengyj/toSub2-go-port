package jobs

import (
	"errors"

	"tosub2-go-port/internal/protocol"
)

const (
	AuthorizationMethodChatGPT = protocol.AuthorizationMethodChatGPT
	// Display-only state for a retained account without a usable Codex grant.
	AuthorizationMethodUnsupported = "unsupported"
)

var errUnknownAuthorizationClient = errors.New("不支持此授权，请重新登录获取 ChatGPT 授权")

// Omitted methods in older jobs use the default. Unknown values never do.
func NormalizeAuthorizationMethod(method string) (string, error) {
	if method != "" && method != AuthorizationMethodChatGPT {
		return "", errUnknownAuthorizationClient
	}
	return AuthorizationMethodChatGPT, nil
}

func AuthorizationMethodForValues(current string, values map[string]any) (string, error) {
	if value, exists := values["authorizationMethod"]; exists && value != AuthorizationMethodChatGPT {
		return "", errUnknownAuthorizationClient
	}
	return NormalizeAuthorizationMethod(current)
}

// Only a new, user-initiated login can replace an unsupported authorization.
// Editing metadata or retrying a previous operation cannot relabel it.
func (j *Job) authorizationForOperation(operation string, values map[string]any, manual bool) (string, error) {
	if operation == "relogin" && manual {
		return AuthorizationMethodForValues("", values)
	}
	if j.unsupportedOutput {
		return "", errUnknownAuthorizationClient
	}
	return AuthorizationMethodForValues(j.AuthorizationMethod, values)
}

// Return an empty method when the grant carries no client evidence, so
// authorization-sensitive callers can require positive identification.
func AuthorizationMethodForClientIdentity(credentials, extra map[string]any) (string, error) {
	present, compatible := protocol.CodexOAuthClient(credentials, extra, nil, nil)
	if !compatible {
		return "", errUnknownAuthorizationClient
	}
	if !present {
		return "", nil
	}
	return AuthorizationMethodChatGPT, nil
}
