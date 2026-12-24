package protocol

import (
	"errors"
	"strings"
)

const AuthorizationMethodChatGPT = "chatgpt"

func NormalizeAuthorizationMethod(method string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "", AuthorizationMethodChatGPT:
		return AuthorizationMethodChatGPT, nil
	default:
		return "", errors.New("unsupported authorization method")
	}
}

// ApplyAuthorizationMethod accepts legacy records without the method field.
// An explicit unsupported method must never be treated as a Codex grant.
func ApplyAuthorizationMethod(options *FlowOptions) error {
	method, err := NormalizeAuthorizationMethod(options.AuthorizationMethod)
	if err != nil {
		return err
	}
	options.AuthorizationMethod = method
	if options.ClientID == "" {
		options.ClientID = DefaultCodexClientID
	}
	if options.RedirectURI == "" {
		options.RedirectURI = DefaultCodexRedirectURI
	}
	return nil
}
