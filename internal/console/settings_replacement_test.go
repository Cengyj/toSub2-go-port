package console

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

// PUT replaces the whole policy. An absent switch, exclusion list or retention
// period cannot stand in for an explicit false, empty list or zero.
func TestConsoleSettingsReplacementRequiresExplicitValues(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, file string
		initial, cleared     map[string]any
	}{
		{"queries", "/api/account-insights/settings", "account-insights/settings.json",
			map[string]any{"schemaVersion": 1, "revision": 0, "enabled": true, "automatic": true, "intervalMinutes": 5, "includeResetCredits": true, "excludedAccountIds": []string{"synthetic-first"}},
			map[string]any{"schemaVersion": 1, "revision": 1, "enabled": false, "automatic": false, "intervalMinutes": 5, "includeResetCredits": false, "excludedAccountIds": []string{}}},
		{"retention", "/api/account-trash/settings", "recycle-bin-settings.json",
			map[string]any{"schemaVersion": 1, "revision": 1, "retentionDays": 30},
			map[string]any{"schemaVersion": 1, "revision": 2, "retentionDays": 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, root := trashConsole(t)
			put := func(value map[string]any) int {
				return trashRequest(s, http.MethodPut, tc.endpoint, accountInsightJSON(t, value)).Code
			}
			t.Run("initial-revision", func(t *testing.T) {
				fresh, _, _ := trashConsole(t)
				missing := maps.Clone(tc.initial)
				delete(missing, "revision")
				if status := trashRequest(fresh, http.MethodPut, tc.endpoint, accountInsightJSON(t, missing)).Code; status != http.StatusBadRequest {
					t.Fatalf("initial write without revision returned %d", status)
				}
			})
			if status := put(tc.initial); status != http.StatusOK {
				t.Fatalf("initial write returned %d", status)
			}
			raw := accountInsightJSON(t, tc.cleared)
			for _, invalid := range []string{
				"null", "[]", raw + "{}",
				strings.Replace(raw, `"revision"`, `"Revision"`, 1),
				strings.Replace(raw, `"revision"`, `"revision":0,"revision"`, 1),
				strings.Replace(raw, `"revision"`, `"unexpected":false,"revision"`, 1),
			} {
				if status := trashRequest(s, http.MethodPut, tc.endpoint, invalid).Code; status != http.StatusBadRequest {
					t.Fatalf("malformed or ambiguous replacement returned %d", status)
				}
			}
			for key := range tc.initial {
				for _, variant := range []string{"missing", "null"} {
					t.Run(variant+"-"+key, func(t *testing.T) {
						fresh, _, dir := trashConsole(t)
						if w := trashRequest(fresh, http.MethodPut, tc.endpoint, accountInsightJSON(t, tc.initial)); w.Code != http.StatusOK {
							t.Fatal("could not seed policy")
						}
						path := filepath.Join(dir, tc.file)
						before, err := os.ReadFile(path)
						if err != nil {
							t.Fatal(err)
						}
						current := trashRequest(fresh, http.MethodGet, tc.endpoint, "").Body.String()
						bad := maps.Clone(tc.initial)
						bad["revision"] = tc.cleared["revision"]
						if variant == "missing" {
							delete(bad, key)
						} else {
							bad[key] = nil
						}
						if status := trashRequest(fresh, http.MethodPut, tc.endpoint, accountInsightJSON(t, bad)).Code; status != http.StatusBadRequest {
							t.Errorf("invalid settings returned %d", status)
						}
						if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) ||
							trashRequest(fresh, http.MethodGet, tc.endpoint, "").Body.String() != current {
							t.Fatal("rejected replacement changed the saved or active policy")
						}
					})
				}
			}
			if status := put(tc.cleared); status != http.StatusOK {
				t.Fatalf("explicitly clearing fields returned %d", status)
			}
			if status := put(tc.cleared); status != http.StatusConflict {
				t.Fatalf("stale replacement returned %d", status)
			}
			var saved map[string]any
			if err := json.Unmarshal(trashRequest(s, http.MethodGet, tc.endpoint, "").Body.Bytes(), &saved); err != nil {
				t.Fatal(err)
			}
			want := maps.Clone(tc.cleared)
			want["revision"] = tc.cleared["revision"].(int) + 1
			disk, err := os.ReadFile(filepath.Join(root, tc.file))
			var stored map[string]any
			if err != nil || json.Unmarshal(disk, &stored) != nil || accountInsightJSON(t, stored) != accountInsightJSON(t, want) ||
				accountInsightJSON(t, saved) != accountInsightJSON(t, want) {
				t.Fatal("explicit false, zero or empty list was lost")
			}
		})
	}
}

func TestConsoleRejectsNullQueryExclusionsWithoutChangingDisk(t *testing.T) {
	s, _, root := trashConsole(t)
	if err := s.insights.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "account-insights", "settings.json")
	legacy := []byte(`{"schemaVersion":1,"revision":9,"enabled":true,"automatic":false,"intervalMinutes":7,"includeResetCredits":false,"excludedAccountIds":null}`)
	if err := privatefile.Write(t.Context(), path, legacy); err != nil {
		t.Fatal(err)
	}
	s.initializeAccountInsights()
	const endpoint = "/api/account-insights/settings"
	w := trashRequest(s, http.MethodGet, endpoint, "")
	var current map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &current) != nil ||
		current["enabled"] != false || current["persistenceWarning"] == nil || current["persistenceWarning"] == "" ||
		accountInsightJSON(t, current["excludedAccountIds"]) != "[]" {
		t.Fatal("an incomplete saved policy did not disable queries with a visible warning")
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, legacy) {
		t.Fatal("loading incomplete query settings rewrote the file")
	}
}

func TestConsoleQuerySettingsPreserveEmptyExclusionsOnFailedDisable(t *testing.T) {
	s, _, root := trashConsole(t)
	if err := s.insights.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "account-insights", "settings.json")
	policy := []byte(`{"schemaVersion":1,"revision":9,"enabled":true,"automatic":false,"intervalMinutes":7,"includeResetCredits":false,"excludedAccountIds":[]}`)
	if err := privatefile.Write(t.Context(), path, policy); err != nil {
		t.Fatal(err)
	}
	s.initializeAccountInsights()
	const endpoint = "/api/account-insights/settings"
	w := trashRequest(s, http.MethodGet, endpoint, "")
	var current map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &current) != nil ||
		current["revision"] != float64(9) || current["enabled"] != true || accountInsightJSON(t, current["excludedAccountIds"]) != "[]" {
		t.Fatal("explicit empty query exclusions changed during readback")
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, policy) {
		t.Fatal("reading the saved policy rewrote it")
	}
	// Fail the replacement before rename. The running process still disables
	// queries, and the browser must be able to adopt that complete response.
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	current["enabled"] = false
	put := accountInsightJSON(t, current)
	refused := trashRequest(s, http.MethodPut, endpoint, put)
	var response struct {
		Outcome  string         `json:"outcome"`
		Settings map[string]any `json:"settings"`
	}
	if refused.Code != http.StatusServiceUnavailable || json.Unmarshal(refused.Body.Bytes(), &response) != nil ||
		response.Outcome != "failed" || response.Settings["enabled"] != false || response.Settings["revision"] != float64(9) ||
		accountInsightJSON(t, response.Settings["excludedAccountIds"]) != "[]" || response.Settings["persistenceWarning"] == nil {
		t.Fatal("failed disable did not expose the visible policy and explicit empty exclusions")
	}
	if data, err := os.ReadFile(path + ".old"); err != nil || !bytes.Equal(data, policy) {
		t.Fatal("the original policy was lost after a failed replacement")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".old", path); err != nil {
		t.Fatal(err)
	}
	saved := trashRequest(s, http.MethodPut, endpoint, put)
	if saved.Code != http.StatusOK {
		t.Fatalf("retrying the disable returned %d", saved.Code)
	}
	vm := frontendInsightsVM(t, "hooks/accountInsights.js")
	for key, reply := range map[string]string{"initial": w.Body.String(), "refusal": refused.Body.String(), "retry": saved.Body.String()} {
		if err := vm.Set(key, reply); err != nil {
			t.Fatal(err)
		}
	}
	frontendPollingRun(t, vm, `options={...options,active:false};var hook=renderHook(options);`)
	frontendPollingRun(t, vm, `ok(requests[0],JSON.parse(initial));`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);hook.setDraft({...hook.settings,enabled:false});hook=renderHook(options);hook.saveSettings();
requests[1].resolve({ok:false,status:503,json:async()=>JSON.parse(refusal)});
`)
	frontendPollingRun(t, vm, `
hook=renderHook(options);assert(!hook.settings.enabled&&hook.persistenceWarning&&hook.settings.revision===9&&requests.length===2,"failed disable lost the safe runtime state or replayed");
hook.saveSettings();assert(JSON.parse(requests[2].options.body).revision===9,"explicit retry changed the base revision");ok(requests[2],JSON.parse(retry));
`)
	frontendPollingRun(t, vm, `hook=renderHook(options);assert(!hook.settings.enabled&&!hook.persistenceWarning&&!hook.uncertain&&hook.settings.revision===10,"verified retry did not settle the disable");unmount();`)
	if err := s.insights.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.initializeAccountInsights()
	if restart := trashRequest(s, http.MethodGet, endpoint, ""); restart.Code != http.StatusOK || !bytes.Equal(restart.Body.Bytes(), saved.Body.Bytes()) {
		t.Fatal("restart did not restore the explicitly confirmed disable")
	}
}
