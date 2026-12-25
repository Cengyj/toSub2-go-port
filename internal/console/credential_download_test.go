package console

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/authmaterial"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
)

func confirmedPrivateSelection(s *Server, ids ...string) map[string]any {
	return map[string]any{"ids": ids, "accounts": confirmedAccountRows(s, ids...)}
}

func saveDownloadGrant(t *testing.T, s *Server, m *jobs.Manager, id, email, client string) []byte {
	t.Helper()
	if _, err := m.Submit(jobs.Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	account := map[string]any{"platform": "openai", "type": "oauth", "name": "old label", "vendor_id": json.Number("9007199254740993"),
		"credentials": map[string]any{"email": email, "client_id": client, "chatgpt_account_id": "workspace", "chatgpt_user_id": "member",
			"access_token": "fixture-access-" + id, "refresh_token": "fixture-refresh-" + id}}
	data, err := json.MarshalIndent(map[string]any{"type": "sub2api-data", "version": 1, "accounts": []any{account},
		"proxies": []any{map[string]any{"id": 42}}, "vendor_wrapper": json.Number("9007199254740995")}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.cfg.OutputRoot, id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub2api-import-oauth.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	m.UpdateResult(id, true, "")
	m.Emit(jobs.JobEvent{JobID: id, Status: jobs.StatusSucceeded})
	return data
}

func checkDownloadHeaders(t *testing.T, response *httptest.ResponseRecorder, filename, contentType string) {
	t.Helper()
	kind, params, err := mime.ParseMediaType(response.Header().Get("Content-Disposition"))
	media, _, _ := mime.ParseMediaType(response.Header().Get("Content-Type"))
	if response.Code != http.StatusOK || media != contentType || kind != "attachment" || err != nil ||
		params["filename"] != filename || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("download headers: HTTP %d, type %q, attachment %q", response.Code, media, params["filename"])
	}
}

func checkDownloadCredential(t *testing.T, data []byte, format, email, refresh string) {
	t.Helper()
	var grant struct {
		Type, Email  string
		RefreshToken string `json:"refresh_token"`
		ClientID     string `json:"client_id"`
		Member       string `json:"chatgpt_user_id"`
		Accounts     []struct {
			Name        string
			Credentials struct {
				Email        string
				RefreshToken string `json:"refresh_token"`
			}
		}
	}
	if err := json.Unmarshal(data, &grant); err != nil {
		t.Fatal("invalid grant JSON", err)
	}
	if format == "cpa" {
		if grant.Type != "codex" || grant.Email != email || grant.RefreshToken != refresh || grant.ClientID != protocol.DefaultCodexClientID || grant.Member == "" || len(grant.Accounts) != 0 {
			t.Fatal("CPA download lost the selected credential or its identity")
		}
	} else if grant.Type != "sub2api-data" || len(grant.Accounts) != 1 || grant.Accounts[0].Name != email ||
		!strings.EqualFold(grant.Accounts[0].Credentials.Email, email) || grant.Accounts[0].Credentials.RefreshToken != refresh {
		t.Fatal("Sub2API download lost the selected credential or its account name")
	}
}

func TestCredentialDownloadFormatsAndEmailFilenames(t *testing.T) {
	s, manager := newMonitorTestServer(t)
	const email = "person+tag@example.test"
	original := saveDownloadGrant(t, s, manager, "old", strings.ToUpper(email), protocol.DefaultCodexClientID)
	saveDownloadGrant(t, s, manager, "new", email, protocol.DefaultCodexClientID)
	saveDownloadGrant(t, s, manager, "foreign", "foreign@example.test", "other-client")
	if _, err := manager.Submit(jobs.Spec{ID: "waiting", Email: "waiting@example.test", ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	batch := func(query string, ids ...string) *httptest.ResponseRecorder {
		return frontendRequest(s, http.MethodPost, "/api/jobs/download-batch"+query, confirmedPrivateSelection(s, ids...), s.token)
	}
	name := email + ".json"
	for _, format := range []string{"sub2api", "cpa"} {
		t.Run(format, func(t *testing.T) {
			query := "?format=" + format
			for _, w := range []*httptest.ResponseRecorder{batch(query, "old"), batch(query, "waiting", "old")} {
				checkDownloadHeaders(t, w, name, "application/json")
				checkDownloadCredential(t, w.Body.Bytes(), format, email, "fixture-refresh-old")
				if format == "sub2api" && (!strings.Contains(w.Body.String(), "9007199254740993") || !strings.Contains(w.Body.String(), "9007199254740995") || !strings.Contains(w.Body.String(), `"proxies":[{"id":42}]`)) {
					t.Fatal("Sub2API export changed vendor fields or proxy data")
				}
			}
			w := batch(query, "old", "waiting", "new")
			checkDownloadHeaders(t, w, "credentials.zip", "application/zip")
			zipFile, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
			if err != nil || len(zipFile.File) != 2 {
				t.Fatal("invalid credential archive", err)
			}
			for i, entry := range zipFile.File {
				if entry.Name != []string{name, "2/" + name}[i] {
					t.Fatal("archive would overwrite a grant with the same email")
				}
				reader, err := entry.Open()
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(reader)
				_ = reader.Close()
				if err != nil {
					t.Fatal(err)
				}
				checkDownloadCredential(t, data, format, email, []string{"fixture-refresh-old", "fixture-refresh-new"}[i])
			}
		})
	}
	onDisk, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "old", "sub2api-import-oauth.json"))
	if err != nil || !bytes.Equal(onDisk, original) {
		t.Fatal("format selection modified the saved export", err)
	}
	for _, query := range []string{"", "?format=cpa", "?format=sub2api", "?file=sub2api-import-oauth.json"} {
		w := frontendRequest(s, http.MethodGet, "/api/jobs/old/download"+query, nil, s.token)
		assertLocalReadRefusal(t, w, http.StatusNotFound)
	}
	for _, query := range []string{"", "?format=text", "?format=", "?format=%zz", "?format=cpa&format=sub2api", "?format=sub2api&file=old"} {
		assertLocalReadRefusal(t, batch(query, "old"), http.StatusBadRequest)
		assertLocalReadRefusal(t, batch(query, "old", "new"), http.StatusBadRequest)
	}
	for _, format := range []string{"sub2api", "cpa"} {
		query := "?format=" + format
		assertLocalReadRefusal(t, batch(query, "old", "old"), http.StatusBadRequest)
		assertLocalReadRefusal(t, batch(query, "old", "foreign"), http.StatusConflict)
		assertLocalReadRefusal(t, batch(query, "foreign"), http.StatusConflict)
	}
}

func TestInventoryCredentialDownloadFormatsUseCurrentGrant(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "inventory-format")
	name, path := authmaterial.EmailFilename(item.Email), "/api/inventory/items/"+item.ID+"/download?"
	source, err := s.inventory.Download(t.Context(), item.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.inventory.Claim(t.Context(), "cpa", "https://target.example.invalid", 1, 1, "download-rotation")
	if err != nil {
		t.Fatal(err)
	}
	const refresh = "fixture-rotated-refresh"
	next, err := s.inventory.Refresh(t.Context(), item.ID, claimed.OperationID, func(inventory.Item) (protocol.TokenSet, error) {
		return protocol.TokenSet{AccessToken: "fixture-rotated-access", RefreshToken: refresh}, nil
	})
	if err != nil || next.Generation != 2 {
		t.Fatal("rotate synthetic grant", err)
	}
	roundtrip := newManualInventoryTestServer(t)
	for _, format := range []string{"cpa", "sub2api"} {
		w := frontendRequest(s, http.MethodGet, path+"version=current&format="+format, nil, "test")
		checkDownloadHeaders(t, w, name, "application/json")
		checkDownloadCredential(t, w.Body.Bytes(), format, item.Email, refresh)
		batch, err := roundtrip.inventory.Import(t.Context(), "roundtrip-"+format, []inventory.File{{Name: name, Data: w.Body.Bytes()}})
		if err != nil || len(batch.Results) != 1 || batch.Results[0].ID != item.ID {
			t.Fatal("downloaded file could not be imported with the same identity", err, batch.Results)
		}
	}
	w := frontendRequest(s, http.MethodGet, path+"version=source", nil, "test")
	checkDownloadHeaders(t, w, name, "application/json")
	if !bytes.Equal(w.Body.Bytes(), source) {
		t.Fatal("download original returned a converted or rotated grant")
	}
	for _, query := range []string{"version=source&format=cpa", "version=current&format=unknown"} {
		w = frontendRequest(s, http.MethodGet, path+query, nil, "test")
		if w.Code != http.StatusBadRequest || w.Header().Get("Content-Disposition") != "" || strings.Contains(w.Body.String(), refresh) {
			t.Fatal("invalid inventory format produced a download", w.Code)
		}
	}
}
