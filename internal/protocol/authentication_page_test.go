package protocol

import "testing"

func TestAuthenticationPageHeaderOnlyUsesUnambiguousSameOriginContinuation(t *testing.T) {
	f := NewFlow(nil, FlowOptions{AuthBase: "https://auth.example"})
	for _, tc := range []struct{ ref, want string }{
		{"https://auth.example/email-verification?auth_page=fixture-page", "fixture-page"},
		{"/mfa-challenge/factor?auth_page=fixture-next", "fixture-next"},
		{"https://AUTH.example:443/log-in/password?auth_page=fixture-page", "fixture-page"},
		{"https://other.example/log-in/password?auth_page=private-foreign", ""},
		{"https://auth.example:444/log-in/password?auth_page=private-port", ""},
		{"http://auth.example/log-in/password?auth_page=private-downgrade", ""},
		{"https://user@auth.example/log-in/password?auth_page=private-user", ""},
		{"/log-in/password?auth_page=private-page#fragment", ""},
		{"/log-in/password?auth_page=private-one&auth_page=private-two", ""},
		{"/log-in/password?auth_page=private%0D%0AInjected%3Avalue", ""},
		{"/log-in/password?auth_page=%GG", ""},
		{"/log-in/password", ""},
	} {
		if got := f.authPageHeaders(tc.ref).Get("OpenAI-Auth-Page"); got != tc.want {
			t.Fatal("page header accepted an untrusted or ambiguous continuation")
		}
	}
	const foreign = "https://other.example/log-in/password"
	if f.withAuthPage(foreign, "/email-verification?auth_page=private-page") != foreign {
		t.Fatal("page continuation transferred to another origin")
	}
}
