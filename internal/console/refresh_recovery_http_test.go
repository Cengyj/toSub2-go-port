package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

const recoverySidecar = ".sub2api-import-oauth.json.refresh-grant-recovery.json"
const recoveryCanary = "Synthetic-private-rotated-grant-do-not-serve"

type unavailableRecoveryVault struct{ calls atomic.Int32 }

func (v *unavailableRecoveryVault) Load(string) (credentials.Credentials, error) {
	v.calls.Add(1)
	return credentials.Credentials{}, errors.New("locked synthetic credential service")
}
func (v *unavailableRecoveryVault) Save(string, credentials.Credentials) error {
	v.calls.Add(1)
	return errors.New("locked synthetic credential service")
}
func (v *unavailableRecoveryVault) Delete(string) error {
	v.calls.Add(1)
	return errors.New("locked synthetic credential service")
}

func refreshRecoveryHTTPFixture(t *testing.T, operation string, output bool) (*Server, *httptest.Server, *unavailableRecoveryVault, string) {
	t.Helper()
	t.Setenv("SUB2API_BASE_URL", "")
	t.Setenv("SUB2API_ADMIN_API_KEY", "")
	st, _ := store.New(t.TempDir())
	dir, _ := store.New(filepath.Join(st.Root, "pending-refresh"))
	write := func(name string, v any) {
		t.Helper()
		if err := dir.WriteJSON(context.Background(), name, v); err != nil {
			t.Fatal(err)
		}
	}
	write("job-meta.json", jobMetadataFixture(map[string]any{"id": "pending-refresh", "email": "refresh@example.test", "operation": operation, "status": "failed", "last_operation_type": operation, "last_error": "REFRESH_OUTPUT_PENDING: local save interrupted", "has_password": true}))
	if output {
		write("sub2api-import-oauth.json", map[string]any{"type": "sub2api-data", "accounts": []any{map[string]any{"credentials": map[string]any{"email": "refresh@example.test", "refresh_token": "old-visible-download-token"}}}})
	}
	write(recoverySidecar, map[string]any{"version": 1, "type": "tosub2-refresh-grant", "tokens": map[string]any{"access_token": recoveryCanary, "refresh_token": recoveryCanary}, "source": map[string]any{"sensitive": recoveryCanary}})
	// The jobs layer deliberately does not parse the private grant. Strict
	// validation and durable completion belong to the production runner tests.
	vault := &unavailableRecoveryVault{}
	m := jobs.NewManager(context.Background(), 1, st, nil)
	m.SetCredentialStore(vault)
	if err := m.Restore(context.Background()); err != nil {
		t.Fatal(err)
	}
	if vault.calls.Load() != 0 {
		t.Fatal("pending local refresh restoration read locked credentials")
	}
	s := NewServer(config.Config{OutputRoot: st.Root, StartupToken: "recovery-test-token"}, m, embed.FS{}, nil, credentials.NewMemoryStore())
	s.static = fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>static console</html>")}}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(s.Close)
	return s, srv, vault, dir.Root
}
func refreshRecoveryRequest(t *testing.T, srv *httptest.Server, method, path string, body any, version ...string) (int, []byte, http.Header) {
	t.Helper()
	var input []byte
	if body != nil {
		input, _ = json.Marshal(body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(input))
	req.Header.Set("X-Console-Token", "recovery-test-token")
	if len(version) != 0 {
		req.Header.Set("X-Account-Record-Version", version[0])
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), recoveryCanary) {
		t.Fatalf("private refresh sidecar exposed by %s %s", method, path)
	}
	return resp.StatusCode, b, resp.Header
}

func TestRestoredPendingRefreshRetryAndRegeneratePreserveLocalOperation(t *testing.T) {
	for _, operation := range []string{"refresh", "regenerate", "reauthorize"} {
		for _, action := range []string{"retry", "regenerate"} {
			t.Run(operation+"_"+action, func(t *testing.T) {
				s, srv, vault, _ := refreshRecoveryHTTPFixture(t, operation, true)
				m := s.jobs
				j, _ := m.Get("pending-refresh")
				if j.Status != jobs.StatusFailed || !j.ResultSaved || j.Operation != operation {
					t.Fatal("restart lost failed refresh state or old download")
				}
				code, b, _ := refreshRecoveryRequest(t, srv, "GET", "/api/jobs", nil)
				if code != 200 {
					t.Fatal(code)
				}
				var page struct{ Jobs []map[string]any }
				if err := json.Unmarshal(b, &page); err != nil || len(page.Jobs) != 1 {
					t.Fatal("cannot inspect restored job", err)
				}
				if page.Jobs[0]["canRetry"] != true || page.Jobs[0]["canRegenerate"] != true || page.Jobs[0]["canDownload"] != true {
					t.Fatal("pending saved grant has no recovery action")
				}
				response := currentAccountRequest(s, http.MethodPost, "/api/jobs/pending-refresh/"+action, map[string]any{}, s.token)
				if strings.Contains(response.Body.String(), recoveryCanary) {
					t.Fatal("recovery action exposed the private refresh sidecar")
				}
				if response.Code != http.StatusOK && response.Code != http.StatusAccepted {
					t.Fatalf("recovery action %d: %s", response.Code, response.Body.String())
				}
				want := operation
				if action == "regenerate" {
					want = "regenerate"
				}
				j, _ = m.Get(j.ID)
				if j.Operation != want || j.Status != jobs.StatusQueued {
					t.Fatalf("saved grant routed into %q instead of %q", j.Operation, want)
				}
				if vault.calls.Load() != 0 {
					t.Fatal("local recovery action required locked credentials")
				}
				operations := make(chan string, 1)
				m.SetRunner(func(_ context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
					operations <- j.Operation
					return errors.New("fixture stops before remote I/O")
				})
				m.Start()
				defer m.Shutdown(context.Background())
				select {
				case got := <-operations:
					if got != want {
						t.Fatal("scheduler changed recovery operation")
					}
				case <-time.After(time.Second):
					t.Fatal("recovery operation did not run")
				}
			})
		}
	}
}

func TestRefreshRecoverySidecarNeverEntersPublicResponsesOrDownloads(t *testing.T) {
	for _, output := range []bool{false, true} {
		t.Run(map[bool]string{false: "output_missing", true: "old_output_exists"}[output], func(t *testing.T) {
			s, srv, _, dir := refreshRecoveryHTTPFixture(t, "refresh", output)
			manager := s.jobs
			pending, ok := manager.Get("pending-refresh")
			if !ok {
				t.Fatal("pending refresh fixture is unavailable")
			}
			selected := localReadBody(localReadAccount(pending))
			beforeSidecar, err := os.ReadFile(filepath.Join(dir, recoverySidecar))
			if err != nil {
				t.Fatal(err)
			}
			// Local refresh recovery needs no vault access, but exporting an old
			// grant must still verify that no TOTP quarantine is active. A locked
			// vault therefore blocks every download without exposing the sidecar.
			if code, _, header := refreshRecoveryRequest(t, srv, http.MethodPost, localReadPath, selected); code != http.StatusConflict || header.Get("Content-Disposition") != "" {
				t.Fatal("locked vault exposed an unverified download", code)
			}
			// Make only the synthetic export boundary readable, then exercise the
			// original fixed-filename privacy checks for missing and saved outputs.
			manager.SetCredentialStore(credentials.NewMemoryStore())
			if code, _, _ := refreshRecoveryRequest(t, srv, http.MethodGet, "/api/jobs/pending-refresh/logs", nil, pending.AccountRecordVersion()); code != http.StatusOK {
				t.Fatal("log read failed", code)
			}
			requests := []struct {
				method, path string
				body         any
			}{
				{"GET", "/api/jobs", nil}, {"POST", "/api/jobs/query", map[string]any{"emails": []string{"refresh@example.test"}}},
				{"POST", "/api/jobs/export-source", selected},
				{"GET", "/pending-refresh/" + recoverySidecar, nil}, {"GET", "/" + recoverySidecar, nil},
			}
			for _, request := range requests {
				refreshRecoveryRequest(t, srv, request.method, request.path, request.body)
			}
			for _, path := range []string{"/api/jobs/pending-refresh/download", "/api/jobs/pending-refresh/download?file=" + recoverySidecar} {
				code, _, h := refreshRecoveryRequest(t, srv, http.MethodGet, path, nil)
				if code != http.StatusNotFound || h.Get("Content-Disposition") != "" {
					t.Fatal("retired download route exposed a file", code)
				}
			}
			if code, _, h := refreshRecoveryRequest(t, srv, http.MethodPost, localReadPath+"&file="+recoverySidecar, selected); code != http.StatusBadRequest || h.Get("Content-Disposition") != "" {
				t.Fatal("download accepted a private filename override", code)
			}
			code, b, h := refreshRecoveryRequest(t, srv, http.MethodPost, localReadPath, selected)
			if output {
				if code != http.StatusOK || !json.Valid(b) || !strings.Contains(string(b), "old-visible-download-token") || h.Get("Content-Disposition") == "" {
					t.Fatal("ordinary saved output is not downloadable", code)
				}
			} else if code != http.StatusConflict || h.Get("Content-Disposition") != "" {
				t.Fatal("missing output allowed an unexpected download", code)
			}
			data, err := os.ReadFile(filepath.Join(dir, recoverySidecar))
			if err != nil || !bytes.Equal(data, beforeSidecar) || !strings.Contains(string(data), recoveryCanary) {
				t.Fatal("read-only responses modified private grant")
			}
		})
	}
}
