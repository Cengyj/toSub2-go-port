package console

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/jobs"
)

func TestSMSNumberRequiresExplicitProviderAndCurrentPrompt(t *testing.T) {
	var requests atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(backend.Close)
	t.Setenv("LUBAN_SMS_API_BASE", backend.URL)
	t.Setenv("SMSBOWER_API_BASE", backend.URL)
	srv, manager := newMonitorTestServer(t)
	job, err := manager.Submit(jobs.Spec{ID: "sms-request", Email: "sms-request@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	manager.Emit(jobs.JobEvent{JobID: job.ID, Stage: "phone", Status: jobs.StatusWaitingInput})
	prior := &smsTestProvider{blocking: true}
	lease, _ := prior.GetNumber(t.Context())
	if !srv.installSMSLease(job.ID, prior, lease) {
		t.Fatal("existing lease fixture failed")
	}
	before, _ := manager.Get(job.ID)
	path := "/api/jobs/" + job.ID + "/"
	const key = "synthetic-private-key"
	config := map[string]any{"apiKey": key, "serviceId": "121949", "baseUrl": backend.URL}
	current := map[string]any{"providerId": "luban", "config": config}
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"top-level key and service", map[string]any{"apiKey": key, "serviceId": "121949"}},
		{"missing provider", map[string]any{"config": config}},
		{"empty provider", map[string]any{"providerId": "", "config": config}},
		{"incorrect provider case", map[string]any{"providerId": "LUBAN", "config": config}},
		{"unknown provider", map[string]any{"providerId": "other", "config": config}},
		{"missing config", map[string]any{"providerId": "luban"}},
		{"null config", map[string]any{"providerId": "luban", "config": nil}},
		{"mixed key", map[string]any{"providerId": "luban", "config": config, "apiKey": key}},
		{"mixed service", map[string]any{"providerId": "luban", "config": config, "serviceId": "999999"}},
		{"missing service", map[string]any{"providerId": "luban", "config": map[string]any{"apiKey": key}}},
		{"missing country", map[string]any{"providerId": "smsbower", "config": map[string]any{"apiKey": key}}},
		{"unsupported entries array", map[string]any{"providerId": "custom", "config": map[string]any{"entries": []string{"+12025550123----" + backend.URL}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := currentAccountRequest(srv, http.MethodPost, path+"sms-number", tc.body, srv.token)
			if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), key) {
				t.Fatal("invalid command was accepted or exposed credentials", w.Code)
			}
		})
	}
	if w := frontendRequest(srv, http.MethodPost, path+"luban-number", map[string]any{"apiKey": key, "serviceId": "121949"}, srv.token); w.Code != http.StatusNotFound {
		t.Fatal("removed Luban route still available", w.Code)
	}
	if w := frontendRequest(srv, http.MethodPost, path+"sms-number", current, srv.token); w.Code != http.StatusBadRequest {
		t.Fatal("missing account binding accepted", w.Code)
	}
	req := currentAccountCommand(srv, http.MethodPost, path+"sms-number", current, srv.token)
	req.Header.Del("X-Account-Prompt-Version")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatal("missing prompt version accepted", w.Code)
	}
	after, _ := manager.Get(job.ID)
	if requests.Load() != 0 || prior.releases.Load() != 0 || !after.SameAccountPrompt(before) || before.CurrentPhone != after.CurrentPhone || before.SMSStatus != after.SMSStatus {
		t.Fatal("invalid request affected a provider or the existing leased number")
	}
}

func TestSMSProviderOptionsAcceptsOnlyPost(t *testing.T) {
	var requests atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("action") {
		case "getPrices":
			fmt.Fprint(w, `{"1":{"dr":{"cost":0.1,"count":3}}}`)
		case "getCountries":
			fmt.Fprint(w, `{"1":{"id":1,"eng":"Fixture"}}`)
		default:
			t.Error("unexpected options request")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(backend.Close)
	srv, _ := newMonitorTestServer(t)
	body := map[string]any{"config": map[string]any{"apiKey": "fixture-options-key", "service": "dr", "baseUrl": backend.URL}}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		w := frontendRequest(srv, method, "/api/sms-providers/smsbower/options", body, "test")
		if w.Code != http.StatusNotFound || requests.Load() != 0 {
			t.Fatalf("%s returned status %d and made %d provider requests", method, w.Code, requests.Load())
		}
	}
	w := frontendRequest(srv, http.MethodPost, "/api/sms-providers/smsbower/options", body, "test")
	if w.Code != http.StatusOK || requests.Load() != 2 {
		t.Fatalf("POST options returned status %d with %d provider requests", w.Code, requests.Load())
	}
}
