package store_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
	"tosub2-go-port/internal/sub2api"
)

func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, e := os.ReadFile(filepath.Join("..", "..", "docs", "fixtures", "go-port-golden", name))
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func goldenObject(t *testing.T, name string) map[string]any {
	t.Helper()
	var data map[string]any
	if e := json.Unmarshal(golden(t, name), &data); e != nil {
		t.Fatal(e)
	}
	return data
}

func TestGoldenStoreAllSixFilesRoundtrip(t *testing.T) {
	for _, name := range []string{"job-meta.json", "login-checkpoint.json", "sub2api-import-oauth.json", "totp-setup-result.json", "password-add-result.json", "sub2api-monitor.json"} {
		t.Run(name, func(t *testing.T) {
			st, e := store.New(t.TempDir())
			if e != nil {
				t.Fatal(e)
			}
			if e = st.WriteBytes(context.Background(), name, golden(t, name)); e != nil {
				t.Fatal(e)
			}
			var got map[string]any
			if e = st.ReadJSON(context.Background(), name, &got); e != nil {
				t.Fatal(e)
			}
			expected := goldenObject(t, name)
			if !reflect.DeepEqual(expected, got) {
				t.Fatal("legacy JSON changed while reading")
			}
			// Persist an unknown extension without discarding nested legacy fields.
			expected["future_extension"] = map[string]any{"count": float64(7), "list": []any{true, "x"}}
			if e = st.WriteJSON(context.Background(), name, expected); e != nil {
				t.Fatal(e)
			}
			if e = st.ReadJSON(context.Background(), name, &got); e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(expected, got) {
				t.Fatal("store rewrote legacy values or unknown fields")
			}
			entries, e := os.ReadDir(st.Root)
			if e != nil {
				t.Fatal(e)
			}
			if len(entries) != 1 || entries[0].Name() != name {
				t.Fatal("temporary atomic write files leaked")
			}
			info, e := os.Stat(st.Path(name))
			if e != nil {
				t.Fatal(e)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
				t.Fatal("compatibility file not private")
			}
		})
	}
}

func TestGoldenRemovedMetadataDoesNotRecoverPrivateResults(t *testing.T) {
	root, e := store.New(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	jobID := "golden-resume"
	dir, e := store.New(filepath.Join(root.Root, jobID))
	if e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"job-meta.json", "login-checkpoint.json", "totp-setup-result.json", "password-add-result.json"} {
		if e = dir.WriteBytes(context.Background(), name, golden(t, name)); e != nil {
			t.Fatal(e)
		}
	}
	vault := credentials.NewMemoryStore()
	manager := jobs.NewManager(context.Background(), 1, root, nil)
	manager.SetCredentialStore(vault)
	if e = manager.Restore(context.Background()); e != nil {
		t.Fatal(e)
	}
	if _, ok := manager.Get(jobID); ok {
		t.Fatal("an obsolete per-directory record created a current job")
	}
	if _, err := vault.Load("fixture@example.com"); !os.IsNotExist(err) {
		t.Fatal("obsolete job imported private results", err)
	}
	for _, name := range []string{"job-meta.json", "login-checkpoint.json", "totp-setup-result.json", "password-add-result.json"} {
		data, err := os.ReadFile(dir.Path(name))
		if err != nil || string(data) != string(golden(t, name)) {
			t.Fatal("obsolete input mutated", name, err)
		}
	}
}

func TestGoldenCompletedOutputRestoresWithoutMetadata(t *testing.T) {
	// The original shape fixture has a placeholder client and malformed JWT.
	// Discovery must retain the owner independently of grant eligibility.
	const name = "sub2api-import-oauth.json"
	for _, tc := range []struct {
		name, client       string
		validToken, usable bool
	}{
		{"original", "app_fixture", false, false},
		{"foreign-client", "app_fixture", true, false},
		{"malformed-token", protocol.DefaultCodexClientID, false, false},
		{"registered", protocol.DefaultCodexClientID, true, true},
		{"legacy-without-client", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir, err := store.New(filepath.Join(root.Root, "golden-completed"))
			if err != nil {
				t.Fatal(err)
			}
			doc := goldenObject(t, name)
			account := doc["accounts"].([]any)[0].(map[string]any)
			extra := account["extra"].(map[string]any)
			if tc.client == "" {
				delete(extra, "client_id")
			} else {
				extra["client_id"] = tc.client
			}
			if tc.validToken {
				account["credentials"].(map[string]any)["id_token"] = "e30.e30.synthetic"
			}
			if err := dir.WriteJSON(t.Context(), name, doc); err != nil {
				t.Fatal(err)
			}
			manager := jobs.NewManager(t.Context(), 1, root, nil)
			if err := manager.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			job, ok := manager.Get("golden-completed")
			if !ok || job.Email != "fixture@example.com" || job.ResultSaved != tc.usable {
				t.Fatal("wrong owner or grant eligibility after recovery")
			}
			if tc.usable {
				if job.Status != jobs.StatusSucceeded || job.AuthorizationMethod != jobs.AuthorizationMethodChatGPT {
					t.Fatal("completed export was not recovered")
				}
			} else if job.AuthorizationMethod != jobs.AuthorizationMethodUnsupported {
				t.Fatal("incompatible grant was relabeled")
			}
		})
	}
}

func TestGoldenLegacyMonitorConfigurationRejected(t *testing.T) {
	dir, e := store.New(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = dir.WriteBytes(context.Background(), "sub2api-monitor.json", golden(t, "sub2api-monitor.json")); e != nil {
		t.Fatal(e)
	}
	monitor := sub2api.NewMonitorService(nil, sub2api.MonitorConfig{}, sub2api.MonitorHooks{}, dir.Path("sub2api-monitor.json"))
	if monitor.LoadError() == nil || monitor.Configuration().Enabled || monitor.Configuration().CredentialRef != "" {
		t.Fatal("legacy monitor configuration was used")
	}
	before, err := os.ReadFile(dir.Path("sub2api-monitor.json"))
	if err != nil || string(before) != string(golden(t, "sub2api-monitor.json")) {
		t.Fatal("unsupported configuration was rewritten", err)
	}
}
