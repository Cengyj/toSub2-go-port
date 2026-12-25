package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestFixtureObservationsMatchListedAccount(t *testing.T) {
	const id = "fixture-1"
	row := map[string]any{"id": id, "email": "one@example.invalid", "createdAt": "2026-12-18T09:00:00Z", "status": "completed"}
	selection := fixtureAccountSelection(row)
	if len(selection) != 24 || row["accountRecordVersion"] == nil || selection["accountRecordVersion"] != nil || row["accountVersion"] != selection["accountVersion"] {
		t.Fatal("compact selection disagrees with the visible account")
	}
	insights, quality := newInsightFixture(), newQualityFixture()
	snapshot := insights.snapshots[id]
	if snapshot.AccountVersion == "" || snapshot.AuthorizationRevision == "" || snapshot.AccountVersion != selection["accountVersion"] {
		t.Fatal("usage snapshot does not match the listed operation")
	}
	for _, observation := range []map[string]any{quality.snapshots[id], quality.idleManual(id)} {
		if observation["accountVersion"] != snapshot.AccountVersion || observation["authorizationRevision"] != snapshot.AuthorizationRevision {
			t.Fatal("probe snapshot does not match the listed account and grant")
		}
	}
	w := httptest.NewRecorder()
	insights.handle(w, httptest.NewRequest(http.MethodGet, "/api/account-insights/status?ids="+id, nil), func(w http.ResponseWriter, code int, value any) {
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Fatal(err)
		}
	})
	var status struct {
		SelectionAccounts map[string]map[string]string `json:"selectionAccounts"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &status) != nil || len(status.SelectionAccounts) != 1 ||
		status.SelectionAccounts[id]["accountVersion"] != snapshot.AccountVersion || status.SelectionAccounts[id]["authorizationRevision"] != snapshot.AuthorizationRevision {
		t.Fatal("selection availability omitted the original account or grant")
	}
}

func TestQualityFixtureUploadBlockedIsOptInAndPreservesWholeBatch(t *testing.T) {
	q := newQualityFixture()
	const body = `{"ids":["fixture-1","fixture-6"],"config":{"baseUrl":"https://synthetic.invalid"}}`
	write := func(w http.ResponseWriter, code int, data any) {
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(data); err != nil {
			t.Fatal(err)
		}
	}
	for _, enabled := range []bool{false, true, false} {
		q.configure(url.Values{"qualityBlocked": {map[bool]string{true: "true", false: "false"}[enabled]}})
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/sub2api/upload", strings.NewReader(body))
		handled := q.handle(response, request, write)
		if handled != enabled {
			t.Fatal("upload fault changed the default fixture route", enabled, handled)
		}
		if !enabled {
			continue
		}
		var result struct {
			OK             bool           `json:"ok"`
			Outcome        string         `json:"outcome"`
			QualityBlocked bool           `json:"qualityBlocked"`
			Uncertain      bool           `json:"uncertain"`
			Selected       int            `json:"selected"`
			Uploaded       int            `json:"uploaded"`
			Skipped        int            `json:"skipped"`
			Result         map[string]int `json:"result"`
			Error          string         `json:"error"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusConflict || result.OK || result.Outcome != "blocked" || !result.QualityBlocked || result.Uncertain || result.Selected != 2 || result.Uploaded != 0 || result.Skipped != 2 {
			t.Fatalf("invalid whole-batch blocked receipt: %#v", result)
		}
		if len(result.Result) != 3 || result.Result["success"] != 0 || result.Result["created"] != 0 || result.Result["updated"] != 0 || !strings.Contains(result.Error, "合成模型检测") {
			t.Fatal("blocked receipt claimed remote writes or lost its synthetic reason")
		}
	}
	if len(q.requests) != 1 || q.requests[0]["qualityBlocked"] != true || q.state()["qualityBlocked"] != false {
		t.Fatal("fixture fault was not isolated, recorded or resettable")
	}
	if len(q.runs) != 0 {
		t.Fatal("upload rejection unexpectedly scheduled a probe")
	}
}

func TestQualityFixtureSeparatesCurrentAndExpiredCandyResults(t *testing.T) {
	q := newQualityFixture()
	if q.settings["minimumScore"] != 1 {
		t.Fatal("fixture still asks users for a six-task threshold")
	}
	for id, want := range map[string]int{"fixture-1": 1, "fixture-3": 0} {
		result := q.snapshots[id]["lastResult"].(map[string]any)
		if result["ruleVersion"] != "candy-v1" || result["total"] != 1 || result["score"] != want {
			t.Fatal("current fixture is not a candy observation", id)
		}
	}
	history := q.snapshots["fixture-4"]
	result := history["lastResult"].(map[string]any)
	if result["ruleVersion"] != "candy-v1" || result["total"] != 1 || history["stale"] != true || history["staleReason"] != "expired" {
		t.Fatal("expired candy result lost its original scale or stale identity")
	}
}

func TestQualityFixtureChecksSelectionsAndCancellationReceipts(t *testing.T) {
	q := newQualityFixture()
	q.settings["enabled"], q.hold, q.manualHold = false, true, true
	call := func(method, path, body string) int {
		t.Helper()
		w := httptest.NewRecorder()
		if !q.handle(w, httptest.NewRequest(method, "/api/account-quality"+path, strings.NewReader(body)), func(w http.ResponseWriter, code int, _ any) {
			w.WriteHeader(code)
		}) {
			t.Fatal("probe fixture did not handle the request")
		}
		return w.Code
	}
	for _, path := range []string{"/models?id=fixture-1", "/manual?id=fixture-1", "/manual?id=fixture-1&accountVersion=other", "/manual?id=fixture-1&requestId=missing&authorizationRevision=grant-fixture-1"} {
		if call(http.MethodGet, path, "") != http.StatusBadRequest {
			t.Fatal("unconfirmed account or drawing receipt was read")
		}
	}
	const refresh = `{"ids":["fixture-1"],"accountVersions":{"fixture-1":"account-fixture-1"},"authorizationRevisions":{"fixture-1":"grant-fixture-1"}}`
	const manual = `{"id":"fixture-3","accountVersion":"account-fixture-3","authorizationRevision":"grant-fixture-3","requestId":"drawing","task":"pelican-svg"}`
	for _, req := range []struct{ path, body string }{
		{"/refresh", `{"ids":["fixture-1"]}`},
		{"/refresh", strings.Replace(refresh, "grant-fixture-1", "wrong", 1)},
		{"/refresh", strings.Replace(refresh, "account-fixture-1", "wrong", 1)},
		{"/refresh", `{"all":true,"ids":[]}`},
		{"/manual", strings.Replace(manual, "grant-fixture-3", "wrong", 1)},
		{"/manual", strings.Replace(manual, "account-fixture-3", "wrong", 1)},
	} {
		if call(http.MethodPost, req.path, req.body) != http.StatusBadRequest || len(q.requests)+len(q.manualRuns)+len(q.runs) != 0 {
			t.Fatal("invalid selection admitted probe work")
		}
	}
	if call(http.MethodPost, "/refresh", refresh) != http.StatusAccepted || call(http.MethodPost, "/manual", manual) != http.StatusAccepted {
		t.Fatal("disabled automatic checks blocked an explicitly confirmed manual request")
	}
	const cancel = `{"ids":["fixture-1"],"checkIds":{"fixture-1":"synthetic-check-1"},"authorizationRevisions":{"fixture-1":"grant-fixture-1"}}`
	if call(http.MethodPost, "/cancel", strings.Replace(cancel, "synthetic-check-1", "another", 1)) != http.StatusBadRequest || len(q.runs) != 1 {
		t.Fatal("another receipt stopped the active check")
	}
	if call(http.MethodPost, "/cancel", cancel) != http.StatusOK || len(q.runs) != 0 || len(q.manualRuns) != 1 {
		t.Fatal("cancellation did not stop exactly the selected check")
	}
}

func TestQualityFixtureHistoryIsOptionalStableAndDoesNotRunProbes(t *testing.T) {
	q := newQualityFixture()
	before, _ := json.Marshal(q.snapshots)
	if _, exists := q.snapshots["fixture-1"]["probeHistory"]; exists {
		t.Fatal("default fixture unexpectedly enabled list history")
	}
	q.configure(url.Values{"qualityHistory": {"true"}})
	response := httptest.NewRecorder()
	if !q.handle(response, httptest.NewRequest(http.MethodGet, "/api/account-quality?ids=fixture-1,fixture-2", nil), func(w http.ResponseWriter, code int, value any) {
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Fatal(err)
		}
	}) {
		t.Fatal("history snapshot route was not handled")
	}
	var body struct {
		Snapshots map[string]struct {
			History []struct {
				ID, Kind, Status, Verdict, Model, FinishedAt, ErrorCode string
				Score, Total                                            *int
				HTTPStatus                                              int
			} `json:"probeHistory"`
		} `json:"snapshots"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	history := body.Snapshots["fixture-1"].History
	if response.Code != http.StatusOK || len(history) != 5 || len(body.Snapshots["fixture-2"].History) != 0 {
		t.Fatal("optional history did not preserve the five-cell and empty-account states")
	}
	ids := map[string]bool{}
	previous := time.Time{}
	for _, entry := range history {
		at, err := time.Parse(time.RFC3339Nano, entry.FinishedAt)
		if err != nil || !at.After(previous) || ids[entry.ID] || entry.ID == "" || entry.Model == "" {
			t.Fatal("history lost completed chronology, identity or model")
		}
		ids[entry.ID], previous = true, at
	}
	for index, want := range map[int]int{0: 1, 1: 0, 4: 1} {
		entry := history[index]
		if entry.Kind != "candy" || entry.Status != "success" || entry.Score == nil || *entry.Score != want || entry.Total == nil || *entry.Total != 1 || (entry.Verdict == "normal") != (want == 1) {
			t.Fatal("candy history lost its actual single-question outcome", index)
		}
	}
	if entry := history[2]; entry.Kind != "pelican" || entry.Status != "success" || entry.Score != nil || entry.Total != nil {
		t.Fatal("drawing completion acquired a candy score")
	}
	if entry := history[3]; entry.Status != "failed" || entry.HTTPStatus != 429 || entry.ErrorCode != "rate_limited" || entry.Score != nil || entry.Total != nil {
		t.Fatal("rate-limited request acquired a measured score or lost its HTTP evidence")
	}
	enabled, _ := json.Marshal(q.snapshots)
	q.configure(url.Values{"qualityHistory": {"true"}})
	again, _ := json.Marshal(q.snapshots)
	if string(enabled) != string(again) {
		t.Fatal("re-enabling history duplicated or changed the fixed observations")
	}
	q.configure(url.Values{"qualityHistory": {"false"}})
	after, _ := json.Marshal(q.snapshots)
	if string(before) != string(after) || len(q.requests)+len(q.runs)+len(q.manualRuns)+len(q.manual) != 0 || q.revision != 1 {
		t.Fatal("history presentation changed normal snapshots or executed a probe")
	}
}

func TestManualFixtureCompletionIsSeparateFromCandyAndDeduplicatesRequests(t *testing.T) {
	q := newQualityFixture()
	before, _ := json.Marshal(q.snapshots)
	write := func(w http.ResponseWriter, code int, data any) {
		w.WriteHeader(code)
		if err := json.NewEncoder(w).Encode(data); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		if !q.handle(recorder, httptest.NewRequest(method, path, strings.NewReader(body)), write) {
			t.Fatal("manual fixture route was not handled")
		}
		var result map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return recorder.Code, result
	}
	if code, result := call(http.MethodGet, "/api/account-quality/manual?id=fixture-1&accountVersion=account-fixture-1", ""); code != 200 || result["state"] != "idle" {
		t.Fatal("unstarted manual fixture did not read as idle")
	}
	q.manualHold = true
	const request = `{"id":"fixture-1","accountVersion":"account-fixture-1","authorizationRevision":"grant-fixture-1","requestId":"synthetic-manual-request","task":"pelican-svg"}`
	if code, result := call(http.MethodPost, "/api/account-quality/manual", request); code != 202 || result["state"] != "running" || result["html"] != nil || result["svg"] != nil ||
		result["accountVersion"] != q.snapshots["fixture-1"]["accountVersion"] || result["authorizationRevision"] != q.snapshots["fixture-1"]["authorizationRevision"] {
		t.Fatal("manual receipt prematurely claimed a completed drawing")
	}
	started := q.manualRuns["fixture-1"]
	if code, _ := call(http.MethodPost, "/api/account-quality/manual", request); code != 202 || q.manualRuns["fixture-1"] != started {
		t.Fatal("duplicate manual request scheduled another drawing")
	}
	q.manualRuns["fixture-1"] = time.Now().Add(-2 * time.Second)
	if _, result := call(http.MethodGet, "/api/account-quality/manual?id=fixture-1&requestId=synthetic-manual-request&authorizationRevision=grant-fixture-1", ""); result["state"] != "running" {
		t.Fatal("hold scene did not retain the running task")
	}
	q.manualHold = false
	if code, result := call(http.MethodGet, "/api/account-quality/manual?id=fixture-1&requestId=synthetic-manual-request&authorizationRevision=grant-fixture-1", ""); code != 200 || result["state"] != "success" || result["html"] != syntheticPelicanHTML || result["svg"] != nil || result["finishedAt"] == nil || result["nextAllowedAt"] == nil {
		t.Fatal("completed manual fixture lost its HTML animation or lifecycle times")
	}
	if code, result := call(http.MethodPost, "/api/account-quality/manual", request); code != 200 || result["state"] != "success" || len(q.manualRuns) != 0 {
		t.Fatal("completed request replay scheduled another drawing")
	}
	after, _ := json.Marshal(q.snapshots)
	if string(before) != string(after) || len(q.runs) != 0 {
		t.Fatal("manual illustration changed candy scores or scheduled automatic probes")
	}
}

func TestManualFixtureCancellationCannotCancelAnotherRequest(t *testing.T) {
	q := newQualityFixture()
	q.manualHold = true
	write := func(w http.ResponseWriter, code int, data any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(data)
	}
	start := httptest.NewRecorder()
	q.handle(start, httptest.NewRequest(http.MethodPost, "/api/account-quality/manual", strings.NewReader(`{"id":"fixture-3","accountVersion":"account-fixture-3","authorizationRevision":"grant-fixture-3","requestId":"synthetic-manual","task":"pelican-svg"}`)), write)
	if start.Code != 202 {
		t.Fatal("eligible synthetic account could not start a manual illustration")
	}
	q.snapshots["fixture-3"]["authorizationRevision"] = "replacement-grant"
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"id":"fixture-3","requestId":"synthetic-manual"}`, 400},
		{`{"id":"fixture-3","requestId":"synthetic-manual","authorizationRevision":"grant-fixture-3","task":""}`, 400},
		{`{"id":"fixture-3","requestId":"stale-request","authorizationRevision":"grant-fixture-3"}`, 409},
		{`{"id":"fixture-3","requestId":"synthetic-manual","authorizationRevision":"replacement-grant"}`, 409},
		{`{"id":"fixture-3","requestId":"synthetic-manual","authorizationRevision":"grant-fixture-3"}`, 200},
	} {
		response := httptest.NewRecorder()
		q.handle(response, httptest.NewRequest(http.MethodPost, "/api/account-quality/manual/cancel", strings.NewReader(tc.body)), write)
		if response.Code != tc.want {
			t.Fatalf("manual cancellation returned %d, want %d", response.Code, tc.want)
		}
		if tc.want != 200 {
			if q.manual["fixture-3"]["state"] != "running" || len(q.manualRuns) != 1 {
				t.Fatal("stale cancellation changed another manual request")
			}
		} else if q.manual["fixture-3"]["state"] != "cancelled" || len(q.manualRuns) != 0 {
			t.Fatal("matching cancellation did not finish the manual task")
		}
	}
}

func TestQualityFixtureModelCatalogHasEmptyAndFailureStatesWithoutGeneratingContent(t *testing.T) {
	q := newQualityFixture()
	call := func(path string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		q.handle(w, httptest.NewRequest(http.MethodGet, path, nil), func(w http.ResponseWriter, status int, value any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(value)
		})
		var value map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
			t.Fatal(err)
		}
		return w.Code, value
	}
	for _, id := range []string{"fixture-1", "fixture-3"} {
		status, value := call("/api/account-quality/models?id=" + id + "&accountVersion=" + fixtureAccountVersion(id))
		models, ok := value["models"].([]any)
		if status != 200 || value["source"] != "codex-models" || value["fetchedAt"] == nil || value["authorizationRevision"] != q.snapshots[id]["authorizationRevision"] || !ok || len(models) != 3 {
			t.Fatal("synthetic catalog missing real response contract")
		}
		first := models[0].(map[string]any)
		if first["id"] != q.settings["model"] || first["displayName"] == nil || len(first["reasoningEfforts"].([]any)) == 0 {
			t.Fatal("catalog entry has no selectable model/effort")
		}
	}
	q.modelsEmpty = true
	if status, value := call("/api/account-quality/models?id=fixture-1&accountVersion=account-fixture-1&authorizationRevision=grant-fixture-1"); status != 200 || len(value["models"].([]any)) != 0 || value["message"] == nil {
		t.Fatal("empty catalog fabricated default model options")
	}
	q.modelsError = true
	if status, value := call("/api/account-quality/models?id=fixture-1&accountVersion=account-fixture-1&authorizationRevision=grant-fixture-1"); status != 503 || value["code"] != "models_unavailable" {
		t.Fatal("failed catalog claimed a successful default")
	}
	if len(q.requests) != 0 || len(q.runs) != 0 || len(q.manualRuns) != 0 {
		t.Fatal("catalog lookup generated model content")
	}
}

func TestQualityFixtureCapturesPerRunOptionsWithoutChangingGlobalSettings(t *testing.T) {
	q := newQualityFixture()
	q.manualHold = true
	before, _ := json.Marshal(q.settings)
	call := func(path, body string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		q.handle(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)), func(w http.ResponseWriter, status int, value any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(value)
		})
		var value map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &value); err != nil {
			t.Fatal(err)
		}
		return w.Code, value
	}
	const manual = `{"id":"fixture-3","accountVersion":"account-fixture-3","authorizationRevision":"grant-fixture-3","requestId":"synthetic-options-manual","task":"pelican-svg","options":{"model":"synthetic-visual-fixture-only","reasoningEffort":"medium"}}`
	if status, value := call("/api/account-quality/manual", manual); status != 202 || value["model"] != "synthetic-visual-fixture-only" || value["reasoningEffort"] != "medium" {
		t.Fatal("manual task ignored explicit model or effort")
	}
	if status, _ := call("/api/account-quality/manual", strings.Replace(manual, `"medium"`, `"high"`, 1)); status != 409 {
		t.Fatal("different manual options reused request identity")
	}
	if status, _ := call("/api/account-quality/refresh", `{"ids":["fixture-1"],"accountVersions":{"fixture-1":"account-fixture-1"},"authorizationRevisions":{"fixture-1":"grant-fixture-1"},"options":{"model":"synthetic-fast-fixture-only","reasoningEffort":"low"}}`); status != 202 {
		t.Fatal("one-off candy model rejected")
	}
	q.runs["fixture-1"] = time.Now().Add(-7 * time.Second)
	q.tick()
	if q.snapshots["fixture-1"]["lastResult"].(map[string]any)["model"] != "synthetic-fast-fixture-only" {
		t.Fatal("automatic task read global model after accepting override")
	}
	for _, options := range []string{`null`, `{}`, `{"model":"m"}`, `{"model":"m","reasoningEffort":""}`, `{"model":"m","reasoningEffort":"high","extra":true}`, `{"model":"m","model":"other","reasoningEffort":"high"}`} {
		if status, _ := call("/api/account-quality/refresh", `{"ids":["fixture-6"],"accountVersions":{"fixture-6":"account-fixture-6"},"authorizationRevisions":{"fixture-6":"grant-fixture-6"},"options":`+options+`}`); status != 400 {
			t.Fatal("malformed override silently fell back to settings")
		}
	}
	after, _ := json.Marshal(q.settings)
	if string(before) != string(after) {
		t.Fatal("one-off options modified saved global policy")
	}
}

func TestCandyFixtureOneOffResultIsIndependentRatherThanExpired(t *testing.T) {
	q := newQualityFixture()
	q.runs["fixture-1"] = time.Now().Add(-7 * time.Second)
	q.runOptions["fixture-1"] = map[string]string{"model": "synthetic-selected-model", "reasoningEffort": "low"}
	q.tick()
	if q.snapshots["fixture-1"]["stale"] != true || q.snapshots["fixture-1"]["staleReason"] != "options_changed" {
		t.Fatal("fresh independent observation was described as expired or a default-policy pass")
	}
	q.runs["fixture-1"] = time.Now().Add(-7 * time.Second)
	q.runOptions["fixture-1"] = map[string]string{"model": q.settings["model"].(string), "reasoningEffort": q.settings["reasoningEffort"].(string)}
	q.tick()
	if q.snapshots["fixture-1"]["stale"] != false || q.snapshots["fixture-1"]["staleReason"] != nil {
		t.Fatal("default-parameter observation retained the independent-result reason")
	}
}
