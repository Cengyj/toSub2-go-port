package console

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

func directoryFixture(t *testing.T) (*Server, inventory.Item, inventory.Item, *jobs.Job) {
	t.Helper()
	s := newManualInventoryTestServer(t)
	first := importManualSub2Credential(t, s, "directory-same")
	second := importManualSub2Credential(t, s, "directory-other")
	job, err := s.jobs.Submit(jobs.Spec{ID: first.ID, Email: first.Email, ImportOnly: true,
		Input: map[string]any{"password": "directory-private-login-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.jobs.Submit(jobs.Spec{ID: "directory-second-account", Email: "second-account@example.test", ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.jobs.Shutdown(context.Background()) })
	return s, first, second, job
}

func readDirectory(t *testing.T, s *Server, method, path string, body any) map[string]any {
	t.Helper()
	reply := frontendRequest(s, method, path, body, s.token)
	var response map[string]any
	if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &response) != nil {
		t.Fatalf("directory read: %s %d %s", path, reply.Code, reply.Body.String())
	}
	for _, forbidden := range []string{"directory-private-login-secret", "synthetic-access-", "synthetic-refresh-", "\"history\"", "\"material\""} {
		if bytes.Contains(reply.Body.Bytes(), []byte(forbidden)) {
			t.Fatal("directory exposed private material or full history", forbidden)
		}
	}
	return response
}

func TestAccountDirectoryMixedIdentityPaginationAndUnchangedJobContract(t *testing.T) {
	s, first, second, job := directoryFixture(t)
	legacy := readAccountSelectionPage(t, s, http.MethodGet, "/api/jobs?selection=compact", nil)
	if legacy["total"] != float64(2) {
		t.Fatal("pure credentials entered the original job contract")
	}
	all := readDirectory(t, s, http.MethodGet, "/api/account-directory?pageSize=2", nil)
	if all["selectionMode"] != "typed" || all["total"] != float64(4) || all["type"] != "all" {
		t.Fatal("mixed directory lost row types or total")
	}
	counts := all["counts"].(map[string]any)
	if counts["accounts"] != float64(2) || counts["credentials"] != float64(2) || counts["total"] != float64(4) {
		t.Fatal("same email or same raw ID merged distinct directory identities", counts)
	}
	selection := accountSelectionRows(t, all, "selection")
	if len(selection) != 4 {
		t.Fatal("directory selection was truncated to visible page")
	}
	byID := map[string]map[string]any{}
	for _, entry := range selection {
		id := entry["id"].(string)
		if byID[id] != nil {
			t.Fatal("duplicate typed identity")
		}
		byID[id] = entry
		if entry["type"] == "account" {
			if entry["credential"] != nil || entry["account"] == nil {
				t.Fatal("account variant mixed credential authority")
			}
			for _, key := range compactSelectionFields {
				if _, present := entry["account"].(map[string]any)[key]; !present {
					t.Fatal("account compact selection lost a capability", key)
				}
			}
		} else {
			if entry["type"] != "credential" || entry["account"] != nil {
				t.Fatal("credential variant acquired an account payload")
			}
			credential := entry["credential"].(map[string]any)
			for _, key := range []string{"revision", "generation", "email", "state", "actions", "compatible", "scopedReferences", "useTargetSettings", "importedAt"} {
				if _, present := credential[key]; !present {
					t.Fatal("credential selection missing its command version", key)
				}
			}
			for _, key := range []string{"canRetry", "canForceRelogin", "canSetupTotp", "canAddPassword", "canDownload", "input", "history"} {
				if _, present := credential[key]; present {
					t.Fatal("credential command index inherited account capability", key)
				}
			}
		}
	}
	if byID["account:"+job.ID] == nil || byID["credential:"+first.ID] == nil || byID["credential:"+second.ID] == nil {
		t.Fatal("typed ID collision hid a directory entry")
	}
	for page := 1; page <= 2; page++ {
		data := readDirectory(t, s, http.MethodGet, "/api/account-directory?pageSize=2&page="+strconv.Itoa(page), nil)
		visible := accountSelectionRows(t, data, "items")
		for i, row := range visible {
			selected := selection[(page-1)*2+i]
			if row["type"] != selected["type"] || row["id"] != selected["id"] {
				t.Fatal("page and cross-page index use different ordering")
			}
			kind := row["type"].(string)
			if row[kind].(map[string]any)["id"] != selected[kind].(map[string]any)["id"] {
				t.Fatal("page and cross-page index changed source identity")
			}
		}
	}
	if after := readAccountSelectionPage(t, s, http.MethodGet, "/api/jobs?selection=compact", nil); !reflect.DeepEqual(legacy, after) {
		t.Fatal("directory read changed existing job behavior")
	}
	if len(s.jobs.PublicAccounts()) != 2 {
		t.Fatal("directory projection admitted credentials to account manager")
	}
}

func TestAccountDirectoryFilteringSummaryAndFailClosedSources(t *testing.T) {
	s, first, _, _ := directoryFixture(t)
	filtered := readDirectory(t, s, http.MethodPost, "/api/account-directory/query", map[string]any{"emails": []string{strings.ToUpper(first.Email)}, "pageSize": 1})
	if filtered["total"] != float64(2) || filtered["counts"].(map[string]any)["total"] != float64(4) || len(filtered["selection"].([]any)) != 2 {
		t.Fatal("email filtering did not apply to both source identities")
	}
	query := readDirectory(t, s, http.MethodGet, "/api/account-directory?type=credentials&q=directory-same&source=sub2api&state=available", nil)
	if query["total"] != float64(1) || query["counts"].(map[string]any)["accounts"] != nil || query["counts"].(map[string]any)["credentials"] != float64(2) {
		t.Fatal("credential filters lost source totals")
	}
	if query["credentialCounts"].(map[string]any)["available"] != float64(2) {
		t.Fatal("filtered directory lost full-inventory state counts")
	}
	summary := readDirectory(t, s, http.MethodGet, "/api/account-directory/summary", nil)
	if summary["total"] != float64(4) || summary["items"] != nil || summary["selection"] != nil || summary["credentialCounts"] != nil {
		t.Fatal("summary copied directory rows or returned wrong count")
	}
	broken := filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items", strings.Repeat("f", 64)+".json")
	if err := os.WriteFile(broken, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/account-directory?pageSize=1", "/api/account-directory/summary", "/api/account-directory?type=credentials&q=no-match"} {
		reply := frontendRequest(s, http.MethodGet, path, nil, s.token)
		if reply.Code != http.StatusServiceUnavailable || !strings.Contains(reply.Body.String(), "credential_directory_unavailable") || strings.Contains(reply.Body.String(), "\"items\"") {
			t.Fatal("failed source became a partial successful directory", path, reply.Code)
		}
	}
	accounts := readDirectory(t, s, http.MethodGet, "/api/account-directory?type=accounts", nil)
	if accounts["total"] != float64(2) || accounts["counts"].(map[string]any)["credentials"] != nil {
		t.Fatal("independent accounts became unavailable or claimed empty credentials")
	}
	if value, present := accounts["credentialCounts"]; !present || value != nil {
		t.Fatal("excluded credentials reported known state counts")
	}
	source := accounts["sources"].(map[string]any)["credentials"].(map[string]any)
	if source["included"] != false || source["available"] != nil {
		t.Fatal("excluded source was presented as checked")
	}
}

func TestAccountDirectoryRetainsVisibleCredentialInspections(t *testing.T) {
	s, first, second, _ := directoryFixture(t)
	observed := time.Now().UTC().Truncate(time.Second)
	inspections := map[string]any{}
	for index, item := range []inventory.Item{first, second} {
		operation := "directory-existing-" + strconv.Itoa(index)
		claimed, err := s.inventory.ClaimSelected(t.Context(), "sub2api", "https://directory.example.invalid", 1, 0, operation,
			inventory.Selection{ID: item.ID, Revision: item.Revision})
		if err != nil {
			t.Fatal("claim fixture", err)
		}
		existing, err := s.inventory.Transition(t.Context(), item.ID, operation, inventory.Update{State: "existing", Code: "already_exists", RemoteID: strconv.Itoa(index + 1)})
		if err != nil {
			t.Fatal("existing remote fixture", err)
		}
		inspections[item.ID+"/"+operation] = map[string]any{
			"instance": claimed.Instance, "operationId": operation, "generation": claimed.Generation, "remoteId": existing.RemoteID,
			"state": "rejected", "reason": "upstream_401", "observedAt": observed, "lastProblemAt": observed,
		}
	}
	path := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "auto-inspections.json")
	encoded, err := json.Marshal(map[string]any{"schema": 1, "target": "sub2api", "items": inspections})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	for page := 1; page <= 2; page++ {
		data := readDirectory(t, s, http.MethodGet, "/api/account-directory?type=credentials&pageSize=1&page="+strconv.Itoa(page), nil)
		visible := accountSelectionRows(t, data, "items")
		inspection, ok := visible[0]["credential"].(map[string]any)["autoInspection"].(map[string]any)
		if !ok || inspection["state"] != "rejected" || inspection["observedAt"] != observed.Format(time.RFC3339) {
			t.Fatal("visible credential lost its scheduled inspection", inspection)
		}
		for _, row := range accountSelectionRows(t, data, "selection") {
			if row["credential"].(map[string]any)["autoInspection"] != nil {
				t.Fatal("cross-page command index copied inspection evidence")
			}
		}
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	broken := readDirectory(t, s, http.MethodGet, "/api/account-directory?type=credentials&pageSize=1", nil)
	inspection := accountSelectionRows(t, broken, "items")[0]["credential"].(map[string]any)["autoInspection"].(map[string]any)
	if inspection["state"] != "unavailable" || inspection["reason"] != "inspection_read_failed" {
		t.Fatal("unreadable inspection was presented as absent", inspection)
	}
	if summary := readDirectory(t, s, http.MethodGet, "/api/account-directory/summary", nil); summary["total"] != float64(4) {
		t.Fatal("summary depended on inspection history")
	}
}

func TestAccountDirectoryAuthMaintenanceAndStrictReadRequests(t *testing.T) {
	s, first, _, _ := directoryFixture(t)
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/account-directory", nil},
		{http.MethodGet, "/api/account-directory/summary", nil},
		{http.MethodPost, "/api/account-directory/query", map[string]any{"emails": []string{first.Email}}},
	} {
		if w := frontendRequest(s, route.method, route.path, route.body, "wrong-token"); w.Code != http.StatusForbidden {
			t.Fatal("directory bypassed console authentication")
		}
	}
	for _, path := range []string{"/api/account-directory?type=unknown", "/api/account-directory?type=all&type=accounts", "/api/account-directory?pageSize=101",
		"/api/account-directory?page=-1", "/api/account-directory?source=sub2api", "/api/account-directory?extra=true", "/api/account-directory/summary?page=1"} {
		if w := frontendRequest(s, http.MethodGet, path, nil, s.token); w.Code != http.StatusBadRequest {
			t.Fatal("invalid query accepted", path, w.Code)
		}
	}
	for _, body := range []map[string]any{{"type": nil}, {"emails": []string{"invalid"}}, {"operation": "relogin"}, {"page": 1.5}, {"type": "accounts", "state": "available"}} {
		if w := frontendRequest(s, http.MethodPost, "/api/account-directory/query", body, s.token); w.Code != http.StatusBadRequest {
			t.Fatal("invalid read body accepted", w.Code)
		}
	}
	if w := frontendRequest(s, http.MethodPost, "/api/account-directory", map[string]any{}, s.token); w.Code != http.StatusMethodNotAllowed {
		t.Fatal("directory root accepted mutation")
	}
	if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, s.token); w.Code != http.StatusOK {
		t.Fatal("maintenance setup failed", w.Code)
	}
	if state := s.maintenanceStatus(); !state.Drained {
		t.Fatal("fixture did not enter drained maintenance")
	}
	readDirectory(t, s, http.MethodGet, "/api/account-directory", nil)
	readDirectory(t, s, http.MethodPost, "/api/account-directory/query", map[string]any{"emails": []string{first.Email}})
	foreign := httptest.NewRequest(http.MethodGet, "/api/account-directory", nil)
	foreign.Host = "127.0.0.1"
	foreign.Header.Set("Origin", "https://foreign.example.invalid")
	foreign.Header.Set("X-Console-Token", s.token)
	reply := httptest.NewRecorder()
	s.Handler().ServeHTTP(reply, foreign)
	if reply.Code != http.StatusForbidden {
		t.Fatal("foreign origin read private directory")
	}
}

func TestAccountDirectoryCredentialsCannotUseAccountCommands(t *testing.T) {
	s, item, _, job := directoryFixture(t)
	config := privateSelectionConnections(t, s)
	typed := "credential:" + item.ID
	before, _ := s.jobs.Get(job.ID)
	type command struct {
		method, path string
		body         any
	}
	requests := []command{}
	for _, action := range []string{"input", "retry", "regenerate", "relogin", "setup-2fa", "complete-2fa", "add-password", "sms-number", "luban-number", "cancel", "expiration", "refresh-subscription"} {
		requests = append(requests, command{http.MethodPost, "/api/jobs/" + typed + "/" + action, map[string]any{"password": "cannot-change-account"}})
	}
	for _, action := range []string{"account-info", "totp-setup", "logs"} {
		requests = append(requests, command{http.MethodGet, "/api/jobs/" + typed + "/" + action, nil})
	}
	for _, ids := range [][]string{{job.ID, typed}, {typed, job.ID}} {
		for _, action := range []string{"relogin-batch", "reauthorize-batch", "setup-2fa-batch", "add-password-batch"} {
			requests = append(requests, command{http.MethodPost, "/api/jobs/" + action, map[string]any{"ids": ids}})
		}
		requests = append(requests, command{http.MethodPost, "/api/account-trash/move", map[string]any{"ids": ids}})
		rows := make([]map[string]any, len(ids))
		for i, id := range ids {
			rows[i] = localReadAccount(before)
			rows[i]["id"] = id
		}
		for _, path := range []string{localReadPath, "/api/jobs/export-source", "/api/cpa/upload", "/api/sub2api/upload"} {
			w := postPrivateSelection(s, path, map[string]any{"ids": ids, "accounts": rows}, config, "1")
			current, _ := s.jobs.Get(job.ID)
			if w.Code < 400 || !reflect.DeepEqual(before, current) || s.jobs.QueuePosition(job.ID) != 0 {
				t.Fatalf("credential ID reached a private account command or changed the account, path=%s HTTP %d", path, w.Code)
			}
		}
	}
	for _, request := range requests {
		w := frontendRequest(s, request.method, request.path, request.body, s.token)
		if w.Code < 400 {
			t.Fatal("credential ID reached account command", request.path, w.Code)
		}
		current, _ := s.jobs.Get(job.ID)
		if !reflect.DeepEqual(before, current) || s.jobs.QueuePosition(job.ID) != 0 {
			t.Fatal("rejected mixed request partially changed the real account", request.path)
		}
	}
	for _, body := range []map[string]any{
		{"id": typed, "email": job.Email, "password": "cannot-change-account"},
		{"type": "credential", "email": job.Email, "password": "cannot-change-account"},
		{"entryType": "credential", "email": job.Email},
		{"email": job.Email, "input": map[string]any{"inventoryId": item.ID, "password": "cannot-change-account"}},
	} {
		for _, route := range []string{"/api/jobs", "/api/jobs/batch"} {
			if w := frontendRequest(s, http.MethodPost, route, body, s.token); w.Code < 400 {
				t.Fatal("credential row converted into account creation/update", route, w.Code)
			}
		}
	}
	current, _ := s.jobs.Get(job.ID)
	if !reflect.DeepEqual(before, current) || len(s.jobs.List()) != 2 {
		t.Fatal("typed credential input mutated scheduler contents")
	}
	if w := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+item.ID+"/download", nil, s.token); w.Code != http.StatusOK {
		t.Fatal("capability separation removed the credential's legitimate download", w.Code)
	}
}

func TestAccountDirectorySameEmailMultipleCredentialWorkspacesRemainSeparate(t *testing.T) {
	s := newManualInventoryTestServer(t)
	for _, workspace := range []string{"workspace-one", "workspace-two"} {
		material, err := json.Marshal(map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
			"client_id": protocol.DefaultCodexClientID, "email": "shared-directory@example.test", "access_token": "synthetic-access-" + workspace,
			"refresh_token": "synthetic-refresh-" + workspace, "chatgpt_account_id": workspace, "chatgpt_user_id": "shared-user", "expires_at": "2099-01-01T00:00:00Z"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.inventory.Import(t.Context(), "directory-"+workspace, []inventory.File{{Name: workspace + ".json", Data: material}}); err != nil {
			t.Fatal(err)
		}
	}
	response := readDirectory(t, s, http.MethodPost, "/api/account-directory/query", map[string]any{"emails": []string{"shared-directory@example.test"}})
	if response["total"] != float64(2) || len(response["selection"].([]any)) != 2 || len(s.jobs.List()) != 0 {
		t.Fatal("same-email authorization identities were coalesced or converted into login jobs")
	}
}
