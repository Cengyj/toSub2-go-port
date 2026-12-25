package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

func TestSMSServiceLabelAcquisitionPersistenceAndCompletion(t *testing.T) {
	for _, tc := range []struct {
		name, provider, label string
		config                map[string]any
		complete              bool
	}{
		{"luban", "luban", "121949", map[string]any{"serviceId": "121949"}, false},
		{"smsbower-country", "smsbower", "Fixture Country / $0.20", map[string]any{"service": "dr", "country": "1001", "countryLabel": "Fixture Country / $0.20"}, true},
		{"smsbower-fallback", "smsbower", "dr / 1001", map[string]any{"country": "1001"}, false},
		{"custom", "custom", "2 个号码", map[string]any{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.provider == "luban" {
					if r.URL.Path == "/getNumber" {
						fmt.Fprint(w, "{\"code\":0,\"number\":\"+12025550123\",\"request_id\":\"fixture-order\"}")
					} else {
						fmt.Fprint(w, "{\"code\":0}")
					}
					return
				}
				if r.URL.Query().Get("action") == "getNumber" {
					fmt.Fprint(w, "ACCESS_NUMBER:fixture-order:12025550123")
				} else {
					fmt.Fprint(w, map[string]string{"1": "ACCESS_READY", "6": "ACCESS_ACTIVATION", "8": "ACCESS_CANCEL"}[r.URL.Query().Get("status")])
				}
			}))
			t.Cleanup(remote.Close)
			s, m := newMonitorTestServer(t)
			j, err := m.Submit(jobs.Spec{ID: "sms-label", Email: "sms-label@example.test"})
			if err != nil {
				t.Fatal(err)
			}
			m.Emit(jobs.JobEvent{JobID: j.ID, Stage: "phone", Status: jobs.StatusWaitingInput})
			if tc.provider == "custom" {
				tc.config["entries"] = "+12025550123----" + remote.URL + "\r\n+12025550124----" + remote.URL
			} else {
				tc.config["apiKey"], tc.config["baseUrl"] = "fixture-label-api-key", remote.URL+"/"
			}
			w := currentAccountRequest(s, http.MethodPost, "/api/jobs/"+j.ID+"/sms-number", map[string]any{"providerId": tc.provider, "config": tc.config}, "test")
			var body struct {
				Job map[string]any
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || body.Job["smsServiceLabel"] != tc.label {
				t.Fatalf("service label was lost after acquisition: status=%d label=%v want=%q", w.Code, body.Job["smsServiceLabel"], tc.label)
			}
			b, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "job-meta.json"))
			if err != nil {
				t.Fatal(err)
			}
			var metadata struct{ Jobs []map[string]any }
			if json.Unmarshal(b, &metadata) != nil || len(metadata.Jobs) != 1 || metadata.Jobs[0]["sms_service_label"] != tc.label {
				t.Fatal("service label did not persist in job metadata")
			}
			s.smsMu.Lock()
			lease := s.smsLeases[j.ID]
			s.smsMu.Unlock()
			if lease == nil {
				t.Fatal("missing acquired fixture lease")
			}
			s.finishSMS(j.ID, lease, tc.complete, "")
			current, _ := m.Get(j.ID)
			label := s.publicJob(current)["smsServiceLabel"]
			if tc.complete && label != tc.label {
				t.Fatalf("completed order lost service label: %v", label)
			}
			if !tc.complete && label != "" {
				t.Fatalf("released order retained service label: %v", label)
			}
		})
	}
}

func TestSMSServiceLabelRestoresOnlyCurrentMetadataName(t *testing.T) {
	for field, want := range map[string]string{"sms_service_label": "121949", "luban_service_id": ""} {
		t.Run(field, func(t *testing.T) {
			st, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			metadata := map[string]any{"id": "legacy-sms-label", "email": "restore-label@example.test", "status": "failed", "sms_provider_id": "luban", "sms_provider_name": "LubanSMS", "sms_status": "error", field: "121949"}
			if err := st.WriteJSON(context.Background(), "job-meta.json", jobMetadataFixture(metadata)); err != nil {
				t.Fatal(err)
			}
			s, m, _ := newPersistedSMSRestoreServer(t, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			j, ok := m.Get("legacy-sms-label")
			if !ok || s.publicJob(j)["smsServiceLabel"] != want {
				t.Fatalf("unexpected service label from %s, want %q", field, want)
			}
		})
	}
}
