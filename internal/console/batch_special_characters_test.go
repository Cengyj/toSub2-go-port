package console

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
)

func TestBatchSpecialCharactersRemainPasswords(t *testing.T) {
	const email = "special@example.test"
	const factor = "JBSWY3DPEHPK3PXP"
	passwords := []string{
		"sample%aF9!tail", "%00%20%3D%26%FF", "%", "%0", "%zz", "x%3Dy",
		"key=value", "x=y&z=2", "a+b/c==", "=", "==", "a&b=c", "p@ss!#$%^&*()_+",
		"  leading and trailing  ", "a\tb", "a  b", "a::b|c,d;e；f，g", "a~~b##c^^d**e",
		"quote'\"\\/{}[]<>?", "中文🔐＋％", "a---b", "a----b", "e2JhZA==", "W2JhZA==",
	}
	for ch := byte('!'); ch <= '~'; ch++ {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789", rune(ch)) {
			passwords = append(passwords, "start"+string(ch)+"end", string(ch)+"sample9", "sample9"+string(ch), string(ch))
		}
	}
	for b := 0; b < 256; b++ {
		passwords = append(passwords, fmt.Sprintf("sample%%%02Xtail", b))
	}
	for i, password := range passwords {
		t.Run(fmt.Sprintf("case-%02d", i), func(t *testing.T) {
			for _, suffix := range []string{"", "----" + factor, "----" + factor + "----2030-07-18 08:00"} {
				entries, err := parseBatchEntries(email+"----"+password+suffix, "", nil, "")
				if strings.Contains(suffix, "2030") {
					if err == nil || !strings.Contains(err.Error(), "轮转") || len(entries) != 0 {
						t.Fatal("old expiry field was not rejected before parsing the password")
					}
					continue
				}
				if err != nil || len(entries) != 1 {
					t.Fatalf("unexpected parse error with suffix length %d: %v", len(suffix), err)
				}
				in := entries[0].Input
				if entries[0].Email != email || in["password"] != password || in["mailRequestBody"] != "" || in["mailRequestMethod"] == http.MethodPost {
					t.Fatalf("password changed or routed to mailbox with suffix length %d", len(suffix))
				}
				if suffix != "" && in["totpSecret"] != factor {
					t.Fatal("neighboring fields changed")
				}
			}
		})
	}
}

func TestBatchMailboxBodyDetectionPreservesOriginalBytes(t *testing.T) {
	const email = "mail@example.test"
	const password = "dummy%aF=9!&"
	for _, body := range []string{
		"mailbox=synthetic", "mailbox_id%3Dfixture%26page%3D1", "page=1&mailbox_id=fixture",
		"  {\"mailbox\":\"synthetic\"}  ", "%7B%22mailbox%22%3A%22demo%22%7D", "eyJtYWlsYm94X2lkIjoiaWQtYSJ9",
	} {
		for _, fields := range []string{password + "----" + body, body + "----" + password} {
			entries, err := parseBatchEntries(email+"----"+fields, "", nil, "auto")
			if err != nil || len(entries) != 1 {
				t.Fatal("mailbox format rejected", err)
			}
			in := entries[0].Input
			if in["password"] != password || in["mailRequestBody"] != body || in["mailRequestMethod"] != http.MethodPost {
				t.Fatal("mailbox payload or password was changed or swapped")
			}
		}
	}
	entries, err := parseBatchEntries(email+"----"+password+"----opaque-body", "", nil, "mail-post")
	if err != nil || len(entries) != 1 || entries[0].Input["password"] != password || entries[0].Input["mailRequestBody"] != "opaque-body" {
		t.Fatal("explicit POST format lost the opaque body", err)
	}
}

func TestBatchAmbiguousMailboxDoesNotGuessOrEcho(t *testing.T) {
	const body = "mailbox=special-fixture"
	const password = `{"key":"private-fixture"}`
	const line = "ambiguous@example.test----" + password + "----" + body
	if _, err := parseBatchEntries(line, "", nil, "auto"); err == nil || strings.Contains(err.Error(), "fixture") {
		t.Fatal("ambiguous mailbox fields must fail without echoing input")
	}
	entries, err := parseBatchEntries(line, "", nil, "mail-post")
	if err != nil || len(entries) != 1 || entries[0].Input["password"] != password || entries[0].Input["mailRequestBody"] != body {
		t.Fatal("explicit POST did not preserve password-first order")
	}
	entries, err = parseBatchEntries("forced@example.test----"+body, "", nil, "account")
	if err != nil || len(entries) != 1 || entries[0].Input["password"] != body || entries[0].Input["mailRequestBody"] != "" {
		t.Fatal("explicit password format lost a mailbox-shaped password")
	}
}

func TestBatchSpecialPasswordReimportClearsMisclassifiedBody(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	vault := credentials.NewMemoryStore()
	manager.SetCredentialStore(vault)
	const email = "reimport@example.test"
	const password = "  Synthetic%Af!&=+  "
	const factor = "JBSWY3DPEHPK3PXP"
	for _, format := range []string{"mail-post", ""} {
		response := frontendRequest(s, http.MethodPost, "/api/jobs/batch", map[string]any{
			"text": email + "----" + password + "----" + factor, "importFormat": format,
		}, "test")
		if response.Code != http.StatusCreated || strings.Contains(response.Body.String(), "Synthetic") || strings.Contains(response.Body.String(), factor) {
			t.Fatal("unexpected status or private material in import response", response.Code)
		}
		saved, err := vault.Load(email)
		if err != nil || saved.TOTPSecret != factor {
			t.Fatal("missing stored fixture")
		}
		if format == "mail-post" && saved.MailBody != password {
			t.Fatal("fixture did not establish a previous mailbox body")
		}
		if format == "" && (saved.Password != password || saved.MailBody != "" || saved.MailMethod == http.MethodPost) {
			t.Fatal("reimport failed to separate password from mailbox configuration")
		}
	}
	if a := manager.ActivitySnapshot(); a.Queued != 0 || a.Running != 0 {
		t.Fatal("import unexpectedly started a job")
	}
}
