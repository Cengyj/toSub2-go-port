package console

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
)

func TestTOTPBatchRejectsLegacyPasswordToggleWithoutMutation(t *testing.T) {
	for _, reset := range []bool{false, true} {
		for _, method := range []string{"", "chatgpt"} {
			for _, password := range []bool{true, false} {
				t.Run(fmt.Sprintf("reset-%t/method-%s/password-%t", reset, method, password), func(t *testing.T) {
					s, m := newMonitorTestServer(t)
					m.SetCredentialStore(credentials.NewMemoryStore())
					j := importTOTPActionFixture(t, m, "totp-password-choice", reset)
					other := importTOTPActionFixture(t, m, "totp-password-second", reset)
					body := map[string]any{"ids": []string{j.ID, other.ID}, "resetTotp": reset, "requirePasswordLogin": password}
					if method != "" {
						body["reloginAfterTotp"], body["authorizationMethod"] = true, method
					}
					before := m.List()
					w := currentAccountRequest(s, http.MethodPost, "/api/jobs/setup-2fa-batch", body, "test")
					if w.Code != http.StatusBadRequest || !reflect.DeepEqual(before, m.List()) {
						t.Fatalf("obsolete password toggle admitted or mutated a batch: HTTP %d", w.Code)
					}
					delete(body, "requirePasswordLogin")
					w = currentAccountRequest(s, http.MethodPost, "/api/jobs/setup-2fa-batch", body, "test")
					current, _ := m.Get(j.ID)
					if w.Code != http.StatusOK || current.Status != jobs.StatusQueued || current.ResetTOTP != reset {
						t.Fatalf("current 2FA batch rejected or reset choice lost: HTTP %d status=%s", w.Code, current.Status)
					}
					for _, id := range []string{j.ID, other.ID} {
						in, _ := m.InputCopy(id)
						queued, _ := m.Get(id)
						if _, exists := in["requirePasswordLogin"]; exists || queued.Status != jobs.StatusQueued {
							t.Fatal("legacy password toggle affected batch admission")
						}
					}
					if method != "" && (current.AuthorizationMethod != method || !current.ReloginAfterTOTP) {
						t.Fatal("initial password selection changed the follow-up authorization provider")
					}
					if !m.Cancel(j.ID) {
						t.Fatal("fixture did not remain queued")
					}
					if _, err := m.QueueOperation(j.ID, "relogin", nil); err != nil {
						t.Fatal(err)
					}
					input, _ := m.InputCopy(j.ID)
					if _, exists := input["requirePasswordLogin"]; exists {
						t.Fatal("new independent operation inherited the previous 2FA password choice")
					}
				})
			}
		}
	}
}
