package console

import (
	"net/http"
	"os"
	"testing"

	"tosub2-go-port/internal/accountlock"
)

func TestPoolConnectionWritersRespectPeerExecutionLease(t *testing.T) {
	for _, kind := range []string{"cpa", "sub2api", "protected-sub2api"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := sharedMonitorFixture(t)
			connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
			before, err := os.ReadFile(s.poolMonitorFile())
			if err != nil {
				t.Fatal(err)
			}
			cpaRevision, cpaReference := s.cpa.Revision, s.cpa.CredentialRef
			identity, err := accountlock.DirectoryIdentity(s.cfg.OutputRoot)
			if err != nil {
				t.Fatal(err)
			}
			release, err := accountlock.AcquireShared("https://pool-monitor-interlock.invalid", identity)
			if err != nil {
				t.Fatal(err)
			}
			held := true
			defer func() {
				if held {
					_ = release()
				}
			}()
			method, path := http.MethodPost, "/api/cpa/settings"
			var body any = map[string]any{"baseUrl": "https://cpa.synthetic.invalid", "adminApiKey": "replacement-fixture-key", "revision": cpaRevision}
			if kind == "sub2api" {
				path = "/api/sub2api/monitor"
				body = map[string]any{"config": map[string]any{"baseUrl": "https://sub2.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}}
			} else if kind == "protected-sub2api" {
				method, path = http.MethodPut, "/api/integration-settings/sub2api"
				body = map[string]any{"revision": 0, "config": map[string]any{"baseUrl": "https://sub2.synthetic.invalid", "adminApiKey": fixtureScopedKey, "groupIds": []int{7}}}
			}
			response := frontendRequest(s, method, path, body, s.token)
			if response.Code != http.StatusConflict {
				t.Fatalf("connection writer escaped shared task lease: %d %s", response.Code, response.Body)
			}
			after, err := os.ReadFile(s.poolMonitorFile())
			if err != nil || string(after) != string(before) || s.cpa.Revision != cpaRevision || s.cpa.CredentialRef != cpaReference {
				t.Fatal("refused connection write changed policy or credentials", err)
			}
			_ = release()
			held = false
			if kind != "protected-sub2api" {
				response = frontendRequest(s, method, path, body, s.token)
				if response.Code != http.StatusOK {
					t.Fatalf("connection writer did not recover after lease: %d %s", response.Code, response.Body)
				}
			}
		})
	}
}
