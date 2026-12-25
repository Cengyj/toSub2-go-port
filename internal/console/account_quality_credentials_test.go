package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

type qualityCredentialAPIDoer func(context.Context, transport.Request) (*transport.Response, error)

func (d qualityCredentialAPIDoer) Do(ctx context.Context, request transport.Request) (*transport.Response, error) {
	return d(ctx, request)
}

func TestCredentialQualityAPIRejectsAmbiguousScopesBeforeAdmission(t *testing.T) {
	s, calls := qualityAPIFixture(t, nil)
	id := "credential:" + strings.Repeat("a", 64)
	for _, malformed := range []string{"credential:", "credential:" + strings.Repeat("A", 64), "credential:" + strings.Repeat("a", 63), "credential:account-id", "account:normal-10", "credential:" + strings.Repeat("a", 64) + ":extra"} {
		w := accountInsightAPIRequest(s, http.MethodGet, "/api/account-quality?ids="+url.QueryEscape(malformed), "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("malformed typed scope accepted: %q HTTP %d", malformed, w.Code)
		}
	}
	for _, query := range []string{
		"id=" + id,
		"id=" + id + "&authorizationRevision=",
		"id=" + id + "&authorizationRevision=stale-generation",
		"id=" + id + "&authorizationRevision=" + strings.Repeat("A", 64),
		"id=" + id + "&authorizationRevision=r1&authorizationRevision=r2",
		"id=" + id + "&authorizationRevision=r1&unknown=true",
		"id=" + id + "&authorizationRevision=%20r1",
	} {
		for _, route := range []string{"models", "manual"} {
			w := accountInsightAPIRequest(s, http.MethodGet, "/api/account-quality/"+route+"?"+query, "")
			if w.Code != http.StatusBadRequest {
				t.Fatalf("ambiguous %s scope accepted: %s HTTP %d", route, query, w.Code)
			}
		}
	}
	for _, tc := range []struct{ route, body string }{
		{"refresh", `{"ids":["` + id + `"]}`},
		{"refresh", `{"ids":["` + id + `"],"authorizationRevisions":null}`},
		{"refresh", `{"ids":["` + id + `"],"authorizationRevisions":{"` + id + `":"r1","` + id + `":"r2"}}`},
		{"refresh", `{"ids":["` + id + `"],"authorizationRevisions":{"other":"r1"}}`},
		{"refresh", `{"ids":["` + id + `"],"authorizationRevisions":{"` + id + `":""}}`},
		{"refresh", `{"ids":["` + id + `"],"authorizationRevisions":{"` + id + `":1}}`},
		{"refresh", `{"all":true,"authorizationRevisions":{}}`},
		{"refresh", `{"ids":["normal-10"],"checkIds":{}}`},
		{"cancel", `{"ids":["` + id + `"],"authorizationRevisions":{"` + id + `":"r1"}}`},
		{"cancel", `{"ids":["` + id + `"],"authorizationRevisions":{"` + id + `":"r1"},"checkIds":{"` + id + `":"first","` + id + `":"second"}}`},
		{"manual", `{"id":"` + id + `","requestId":"credential-api-01","task":"pelican-svg"}`},
		{"manual", `{"id":"` + id + `","requestId":"credential-api-01","task":"pelican-svg","authorizationRevision":null}`},
		{"manual", `{"id":"` + id + `","requestId":"credential-api-01","task":"pelican-svg","authorizationRevision":"r1","authorizationRevision":"r2"}`},
		{"manual/cancel", `{"id":"` + id + `","requestId":"credential-api-01"}`},
	} {
		w := accountInsightAPIRequest(s, http.MethodPost, "/api/account-quality/"+tc.route, tc.body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("ambiguous %s submission accepted: HTTP %d %s", tc.route, w.Code, w.Body.String())
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid subject intent started a model request")
	}
}

func TestCredentialQualityAPIModelsUseSavedGeneration(t *testing.T) {
	s := newManualInventoryTestServer(t)
	t.Cleanup(s.Close)
	item := importManualSub2Credential(t, s, "quality-model-catalog")
	id, revision := application.CredentialSubjectID(item.ID), inventory.QueryRevision(item)
	var calls atomic.Int32
	s.quality.SetReadOnlyTransportFactory(func(string) (protocol.Doer, func(), error) {
		return qualityCredentialAPIDoer(func(_ context.Context, request transport.Request) (*transport.Response, error) {
			calls.Add(1)
			if request.Method != http.MethodGet || !strings.Contains(request.URL, "/backend-api/codex/models?") || request.Headers.Get("Authorization") != "Bearer synthetic-access-quality-model-catalog" || request.Headers.Get("Chatgpt-Account-Id") != item.Workspace || !request.SingleAttempt {
				t.Fatal("model catalog escaped the selected inventory authorization")
			}
			return &transport.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(`{"models":[{"slug":"synthetic-model","supported_reasoning_levels":[{"effort":"high"}]}]}`)}, nil
		}), func() {}, nil
	})
	manual := "/api/account-quality/manual?id=" + url.QueryEscape(id) + "&authorizationRevision="
	w := accountInsightAPIRequest(s, http.MethodGet, manual+revision, "")
	var idle application.ManualProbeRecord
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &idle) != nil || idle.State != "idle" ||
		idle.AuthorizationRevision != revision || idle.AccountVersion != "" || calls.Load() != 0 {
		t.Fatal("first credential probe read lost its original grant or attempted a model request", w.Code)
	}
	if w := accountInsightAPIRequest(s, http.MethodGet, manual+revision+"&accountVersion=unexpected", ""); w.Code != http.StatusBadRequest {
		t.Fatal("a credential read accepted account-only evidence", w.Code)
	}
	path := "/api/account-quality/models?id=" + url.QueryEscape(id) + "&authorizationRevision="
	stale := item
	stale.Generation++
	w = accountInsightAPIRequest(s, http.MethodGet, path+inventory.QueryRevision(stale), "")
	if w.Code != http.StatusConflict || calls.Load() != 0 {
		t.Fatal("stale catalog intent reached the network", w.Code, calls.Load())
	}
	w = accountInsightAPIRequest(s, http.MethodGet, path+url.QueryEscape(revision), "")
	var catalog protocol.AccountModelCatalog
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &catalog) != nil || catalog.AuthorizationRevision != revision || len(catalog.Models) != 1 || calls.Load() != 1 || len(s.jobs.List()) != 0 {
		t.Fatalf("typed catalog failed or created a Job: HTTP %d %s", w.Code, w.Body.String())
	}
	settings, err := s.quality.Service.Settings()
	if err != nil || settings.Enabled {
		t.Fatal("catalog changed the disabled quality policy", err)
	}
}
