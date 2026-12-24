package logging

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAuthenticationPageContinuationIsPrivateInEveryDiagnosticForm(t *testing.T) {
	const secret = "page-continuation-canary"
	for _, key := range []string{"auth_page", "auth-page", "authPage", "OpenAI-Auth-Page", "openai_auth_page", "OpenAIAuthPage"} {
		t.Run(key, func(t *testing.T) {
			if !SensitiveKey(key) || !SensitiveURLParameter(key) {
				t.Fatal("authentication page key is not private")
			}
			structured := map[string]any{"headers": map[string]any{key: secret}, "status": "running"}
			encoded, err := json.Marshal(RedactValue(structured))
			if err != nil || strings.Contains(string(encoded), secret) || !strings.Contains(string(encoded), "running") {
				t.Fatal("structured diagnostic exposed page continuation or erased public status")
			}
			if structured["headers"].(map[string]any)[key] != secret {
				t.Fatal("redaction mutated request headers")
			}
			for _, sample := range []string{
				"request " + key + "=" + secret + "; complete",
				"request " + key + ":'" + secret + "'; complete",
				"request\n" + key + ": " + secret + " another-page-fragment\nStatus: complete",
				`response={"` + key + `":"` + secret + `","status":"complete"}`,
				"https://auth.example/email-verification?" + key + "=" + secret + "&view=complete",
			} {
				got := RedactText(sample)
				if strings.Contains(got, secret) || strings.Contains(got, "another-page-fragment") || !strings.Contains(got, "complete") {
					t.Fatalf("page continuation leaked or public diagnostic lost for %s", key)
				}
			}
		})
	}
	if got := RedactText("https://auth.example/log-in/password?auth%5Fpage=" + secret + "&view=complete"); strings.Contains(got, secret) || !strings.Contains(got, "view=complete") {
		t.Fatal("escaped URL page parameter leaked")
	}
}
