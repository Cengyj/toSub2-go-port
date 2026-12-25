package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/privatefile"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

const directoryBrowserSharedEmail = "directory-shared@example.invalid"

type directoryBrowserFixture struct {
	server      *Server
	credentials []inventory.Item
	accounts    []*jobs.Job
	material    map[string][]byte
}

// The only material is synthetic. No worker or remote adapter is started.
// Interleaved timestamps exercise a real mixed page rather than concatenating
// the first page of each independent repository in the browser.
func newDirectoryBrowserFixture(t *testing.T, count int) directoryBrowserFixture {
	t.Helper()
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	disk, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	vault := &inventoryBrowserVault{&lockedSMSVault{values: map[string]credentials.Credentials{}}, protector}
	manager := jobs.NewManager(t.Context(), 1, disk, nil)
	manager.SetCredentialStore(vault)
	s := NewServer(config.Config{Host: "127.0.0.1", OutputRoot: disk.Root, StartupToken: "synthetic-directory"}, manager, embed.FS{}, nil, vault)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.CloseContext(ctx); err != nil {
			t.Error(err)
		}
		if err := manager.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := s.InitializationError(); err != nil {
		t.Fatal(err)
	}
	fixture := directoryBrowserFixture{server: s, material: map[string][]byte{}}
	for n := range count {
		email := fmt.Sprintf("directory-credential-%02d@example.invalid", n)
		if n < 2 {
			email = directoryBrowserSharedEmail
		}
		data, err := json.Marshal(map[string]any{
			"platform": "openai", "type": "oauth", "concurrency": 1, "priority": 0,
			"credentials": map[string]any{"client_id": protocol.DefaultCodexClientID, "email": email,
				"access_token": fmt.Sprintf("synthetic-directory-access-%d", n), "refresh_token": fmt.Sprintf("synthetic-directory-refresh-%d", n),
				"chatgpt_account_id": fmt.Sprintf("directory-workspace-%02d", n), "chatgpt_user_id": fmt.Sprintf("directory-user-%02d", n),
				"expires_at": "2099-01-01T00:00:00Z"},
		})
		if err != nil {
			t.Fatal(err)
		}
		batch, err := s.inventory.Import(t.Context(), fmt.Sprintf("directory-batch-%02d", n), []inventory.File{{Name: fmt.Sprintf("credential-%02d.json", n), Data: data}})
		if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
			t.Fatalf("synthetic credential import %d failed: %v", n, err)
		}
		item, err := s.inventory.Get(t.Context(), batch.Results[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		fixture.credentials = append(fixture.credentials, item)
		fixture.material[item.ID] = data
		id, email := fmt.Sprintf("directory-account-%02d", n), fmt.Sprintf("directory-account-%02d@example.invalid", n)
		if n == 0 {
			// A real account and a credential deliberately share the raw ID and
			// email. Only the typed wrapper may distinguish this pair in the UI.
			id, email = item.ID, directoryBrowserSharedEmail
		}
		account, err := manager.Submit(jobs.Spec{ID: id, Email: email, ImportOnly: true,
			Input: map[string]any{"password": fmt.Sprintf("Synthetic-directory-password-%02d!", n)}})
		if err != nil {
			t.Fatal(err)
		}
		fixture.accounts = append(fixture.accounts, account)
	}
	account, err := manager.Submit(jobs.Spec{ID: "directory-extra-account", Email: "directory-extra@example.invalid", ImportOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	fixture.accounts = append(fixture.accounts, account)
	return fixture
}

func TestFrontendAccountDirectoryInBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "account-directory.jsx")
	for _, width := range []int{1440, 390, 320} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			fixture := newDirectoryBrowserFixture(t, 23)
			s := fixture.server
			handler := s.Handler()
			credentialSubjects := map[string]bool{}
			for _, item := range fixture.credentials {
				credentialSubjects["credential:"+item.ID] = true
			}
			var mu sync.Mutex
			requests := map[string]int{}
			var writes, legacyLists, credentialAccountRequests int
			faultPath := filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items", fixture.credentials[0].ID+".json")
			original, err := os.ReadFile(faultPath)
			if err != nil {
				t.Fatal(err)
			}
			inventoryBrowserScenarioWithBudget(t, assets, width, map[bool]string{true: "dark", false: "light"}[width == 390], http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/fixture/counts" {
					mu.Lock()
					defer mu.Unlock()
					writeJSON(w, http.StatusOK, map[string]any{"accounts": len(fixture.accounts), "credentials": len(fixture.credentials),
						"sharedEmail": directoryBrowserSharedEmail, "sharedRawId": fixture.credentials[0].ID,
						"sharedCredentials": []string{fixture.credentials[0].ID, fixture.credentials[1].ID}, "writes": writes,
						"requests": requests, "legacyLists": legacyLists, "credentialAccountRequests": credentialAccountRequests})
					return
				}
				if r.URL.Path == "/api/test-fixture/directory-storage" {
					var body struct{ State string }
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					data := original
					if body.State == "unreadable" {
						data = []byte("{")
					} else if body.State != "restored" {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if err := privatefile.Write(r.Context(), faultPath, data); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
					return
				}
				mu.Lock()
				requests[r.Method+" "+r.URL.Path]++
				if r.URL.Path == "/api/inventory/items" || r.URL.Path == "/api/jobs" || r.URL.Path == "/api/jobs/query" || r.URL.Path == "/api/account-summary" {
					legacyLists++
				}
				if r.Method != http.MethodGet && r.URL.Path != "/api/account-directory/query" {
					writes++
				}
				if r.Header.Get("X-Directory-Test-Phase") == "credentials" {
					if strings.HasPrefix(r.URL.Path, "/api/jobs/") || strings.Contains(r.URL.Path, "subscription") {
						credentialAccountRequests++
					}
					if strings.HasPrefix(r.URL.Path, "/api/account-insights") || strings.HasPrefix(r.URL.Path, "/api/account-quality") {
						// Observation endpoints are shared. The typed subject, rather
						// than the endpoint name, owns this read-only credential view.
						for _, field := range []string{"ids", "id"} {
							for _, id := range strings.Split(r.URL.Query().Get(field), ",") {
								if id != "" && !credentialSubjects[id] {
									credentialAccountRequests++
								}
							}
						}
					}
				}
				mu.Unlock()
				handler.ServeHTTP(w, r)
			}), 25000)
			mu.Lock()
			defer mu.Unlock()
			if writes != 0 || legacyLists != 0 || credentialAccountRequests != 0 || requests["GET /api/account-directory"] == 0 || requests["POST /api/account-directory/query"] == 0 {
				t.Fatalf("directory boundary: writes=%d legacy=%d credential account requests=%d requests=%v", writes, legacyLists, credentialAccountRequests, requests)
			}
			if len(s.jobs.List()) != len(fixture.accounts) {
				t.Fatal("browsing credentials created an account job")
			}
			data, err := os.ReadFile(faultPath)
			if err != nil || !bytes.Equal(data, original) {
				t.Fatal("fault recovery did not restore original credential metadata", err)
			}
			t.Logf("directory reads=%d exact queries=%d no legacy list, account request from credential view, or business write", requests["GET /api/account-directory"], requests["POST /api/account-directory/query"])
		})
	}
}

// This is the HTTP boundary behind the disabled credential-row controls. A
// typed ID cannot fall back to a same-email account or mutate its credentials.
func TestFrontendAccountDirectoryTypedIDsHTTPBoundary(t *testing.T) {
	fixture := newDirectoryBrowserFixture(t, 2)
	s := fixture.server
	rawID := fixture.credentials[0].ID
	typed := "credential:" + rawID
	typedRow := localReadAccount(fixture.accounts[0])
	typedRow["id"] = typed
	beforeJobs := s.jobs.List()
	beforeMaterial, err := s.inventory.Download(t.Context(), rawID, false)
	if err != nil {
		t.Fatal(err)
	}
	beforeMetadata, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "job-meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/jobs", map[string]any{"id": typed, "email": directoryBrowserSharedEmail, "password": "Unaccepted-synthetic-value!"}},
		{http.MethodPost, "/api/jobs", map[string]any{"type": "credential", "email": directoryBrowserSharedEmail, "credential": map[string]any{"id": rawID}}},
		{http.MethodPost, "/api/jobs/" + typed + "/relogin", map[string]any{}},
		{http.MethodPost, "/api/jobs/" + typed + "/setup-2fa", map[string]any{}},
		{http.MethodPost, "/api/jobs/" + typed + "/add-password", map[string]any{}},
		{http.MethodPost, "/api/jobs/relogin-batch", map[string]any{"ids": []string{fixture.accounts[1].ID, typed}}},
		{http.MethodPost, "/api/jobs/reauthorize-batch", map[string]any{"ids": []string{typed}}},
		{http.MethodPost, "/api/jobs/setup-2fa-batch", map[string]any{"ids": []string{typed}}},
		{http.MethodPost, "/api/jobs/add-password-batch", map[string]any{"ids": []string{typed}}},
		{http.MethodPost, "/api/jobs/export-source", localReadBody(typedRow)},
		{http.MethodPost, localReadPath, localReadBody(typedRow)},
		{http.MethodGet, "/api/jobs/" + typed + "/account-info", nil},
		{http.MethodGet, "/api/jobs/" + typed + "/logs", nil},
	}
	for _, request := range requests {
		t.Run(strings.TrimPrefix(request.method+request.path, "/api/"), func(t *testing.T) {
			response := frontendRequest(s, request.method, request.path, request.body, "synthetic-directory")
			if response.Code != http.StatusBadRequest && response.Code != http.StatusNotFound {
				t.Fatalf("typed credential input was not rejected at the account boundary: HTTP %d, %s", response.Code, response.Body.String())
			}
		})
	}
	afterMetadata, err := os.ReadFile(filepath.Join(s.cfg.OutputRoot, "job-meta.json"))
	if err != nil || !bytes.Equal(beforeMetadata, afterMetadata) || !reflect.DeepEqual(beforeJobs, s.jobs.List()) {
		t.Fatal("rejected typed credential command changed account state", err)
	}
	material, err := s.inventory.Download(t.Context(), rawID, false)
	if err != nil || !bytes.Equal(material, beforeMaterial) {
		t.Fatal("rejected account command changed credential material", err)
	}
}
