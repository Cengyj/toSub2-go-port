package protocol

import (
	"net/http"
	"net/url"
	"strings"
)

// The provider's SPA carries auth_page between UI routes and sends it as
// OpenAI-Auth-Page on API calls. It is private, operation-local continuation
// material, not an OAuth state or a reusable account/session identifier.
func (f *Flow) authPageToken(ref string) string {
	base, err := url.Parse(f.Options.AuthBase + "/")
	if err != nil || base.Host == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil || u.User != nil || u.Fragment != "" || u.Opaque != "" || strings.TrimSpace(ref) != ref {
		return ""
	}
	u = base.ResolveReference(u)
	if !sameOrigin(u, base) {
		return ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	values := query["auth_page"]
	if err != nil || len(values) != 1 || values[0] == "" {
		return ""
	}
	for _, c := range values[0] {
		if c < 0x21 || c > 0x7e {
			return ""
		}
	}
	return values[0]
}

func (f *Flow) authPageHeaders(ref string) http.Header {
	h := make(http.Header)
	if token := f.authPageToken(ref); token != "" {
		h.Set("OpenAI-Auth-Page", token)
	}
	return h
}

func (f *Flow) withAuthPage(target, ref string) string {
	token := f.authPageToken(ref)
	if token == "" {
		return target
	}
	u, err := url.Parse(target)
	base, _ := url.Parse(f.Options.AuthBase)
	if err != nil || !sameOrigin(u, base) {
		return target
	}
	query := u.Query()
	query.Set("auth_page", token)
	u.RawQuery = query.Encode()
	return u.String()
}
