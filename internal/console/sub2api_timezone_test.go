package console

import (
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func TestScopedImportOmitsTimezoneAndUnlistedExtensions(t *testing.T) {
	for _, source := range []string{"plain", "with-extra"} {
		for _, timezone := range []string{"", "Asia/Shanghai"} {
			t.Run(source+"/"+timezone, func(t *testing.T) {
				s, m := newMonitorTestServer(t)
				var uploads atomic.Int32
				remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != scopedImportEndpoint {
						t.Error("unexpected upload route")
						http.NotFound(w, r)
						return
					}
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["content"] == nil {
						t.Error("missing scoped import content", err)
						w.WriteHeader(400)
						return
					}
					extra, _ := body["extra"].(map[string]any)
					for _, restricted := range []string{"openai_request_timezone", "retain"} {
						if _, present := extra[restricted]; present {
							t.Error("sent unsupported import setting", restricted)
						}
					}
					uploads.Add(1)
					writeScopedReceipt(w, "created", 5)
				}))
				defer remote.Close()
				config := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey}
				if timezone != "" {
					config["openaiRequestTimezone"] = timezone
				}
				job, err := m.Submit(jobs.Spec{ID: "timezone-upload", Email: "timezone@example.test", ImportOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				if source == "with-extra" {
					writeMonitorOutputFixture(t, s.cfg.OutputRoot, job.ID, []map[string]any{{
						"platform": "openai", "type": "oauth", "credentials": map[string]any{"email": job.Email, "access_token": "fixture-token"},
						"extra": map[string]any{"retain": true, "openai_request_timezone": "Europe/London"},
					}})
				} else if err := writeFlowExport(s.cfg.OutputRoot, job.ID, job.Email); err != nil {
					t.Fatal(err)
				}
				m.UpdateResult(job.ID, true, "")
				m.Emit(jobs.JobEvent{JobID: job.ID, Status: jobs.StatusSucceeded})
				saveSub2UploadSettings(t, s.integrationSettings, 0, config)
				body := map[string]any{"config": config, "ids": []string{job.ID}}
				response := postWithUploadRevision(s, "/api/sub2api/upload", body, sub2TestHeader, "1")
				if response.Code != http.StatusOK || uploads.Load() != 1 {
					t.Fatal("timezone upload failed", response.Code, response.Body.String())
				}
			})
		}
	}
}

func TestMonitorRequestTimezonePersistsAndRequiresVersionedUpdates(t *testing.T) {
	s, m := newMonitorTestServer(t)
	post := func(zone string) string {
		t.Helper()
		response := applyTestSub2Connection(t, s, map[string]any{"baseUrl": "https://zone.example.invalid", "adminApiKey": fixtureScopedKey, "openaiRequestTimezone": zone})
		if response.Code != http.StatusOK {
			t.Fatal("monitor timezone save failed", response.Code)
		}
		var result struct {
			Timezone string `json:"openaiRequestTimezone"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Timezone
	}
	if s.publicMonitorState()["openaiRequestTimezone"] != "America/Los_Angeles" {
		t.Fatal("new monitor has no default request timezone")
	}
	if got := post(" Asia/Shanghai "); got != "Asia/Shanghai" {
		t.Fatal("custom timezone not saved", got)
	}
	for _, body := range []map[string]any{
		{"config": map[string]any{"groupIds": []int{7}}}, {"openaiRequestTimezone": "Europe/London"},
	} {
		if w := frontendRequest(s, http.MethodPost, "/api/sub2api/monitor", body, s.token); w.Code != http.StatusBadRequest {
			t.Fatal("unversioned patch was accepted", w.Code)
		}
	}
	restored := NewServer(s.cfg, m, embed.FS{}, s.logger, s.monitorVault)
	t.Cleanup(restored.Close)
	if restored.monitorConfig.OpenAIRequestTimezone != "Asia/Shanghai" || restored.monitor.Configuration().OpenAIRequestTimezone != "Asia/Shanghai" || restored.publicMonitorState()["openaiRequestTimezone"] != "Asia/Shanghai" {
		t.Fatal("saved request timezone was not restored")
	}
	if got := post("Europe/London"); got != "Europe/London" {
		t.Fatal("timezone not updated", got)
	}
	if got := post(" "); got != "America/Los_Angeles" {
		t.Fatal("explicit blank did not restore default", got)
	}
}

func TestSub2APIInvalidRequestTimezoneDoesNotSendHTTPOrChangeMonitor(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	job := savedManualUploadFixture(t, s, manager, "invalid-timezone")
	var requests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { requests.Add(1) }))
	defer remote.Close()
	cfg := map[string]any{"baseUrl": remote.URL, "adminApiKey": fixtureScopedKey, "openaiRequestTimezone": "Asia/Shanghai"}
	if w := applyTestSub2Connection(t, s, cfg); w.Code != http.StatusOK {
		t.Fatal("valid connection was refused", w.Code)
	}
	for _, invalid := range []any{"Invalid/Zone", "Local", nil, 1, true, []any{"Asia/Shanghai"}, map[string]any{}} {
		cfg["openaiRequestTimezone"] = invalid
		body := map[string]any{"config": cfg, "ids": []string{job.ID}}
		upload := postWithUploadRevision(s, "/api/sub2api/upload", body, sub2TestHeader, "1")
		save := applyTestSub2Connection(t, s, cfg)
		if save.Code != http.StatusBadRequest || upload.Code != http.StatusBadRequest || requests.Load() != 0 || s.monitorConfig.OpenAIRequestTimezone != "Asia/Shanghai" {
			t.Fatal("invalid timezone made a request or changed settings", save.Code, upload.Code)
		}
	}
}
