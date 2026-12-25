package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/store"
)

func TestRestoreV2RejectsLossBeforeReplacingMetadata(t *testing.T) {
	const one = `{"id":"one","email":"first@example.test","status":"imported"}`
	const trash = `[{"id":"removed","email":"first@example.test","state":"trashed","deletedAt":"2026-12-01T00:00:00Z","jobs":[` + one + `]}]`
	const good = `{"version":2,"jobs":[` + one + `],"trash":[]}`
	const retained = `{"version":2,"jobs":[],"trash":` + trash + `}`
	for name, input := range map[string]string{
		"null-document":         "null",
		"single-record":         one,
		"unversioned":           `{"jobs":[` + one + `],"trash":[]}`,
		"version-zero":          `{"version":0,"jobs":[` + one + `],"trash":[]}`,
		"version-one":           `{"version":1,"jobs":[` + one + `],"trash":[]}`,
		"version-one-trash":     `{"version":1,"jobs":[],"trash":` + trash + `}`,
		"mixed-root":            `{"version":2,"jobs":[` + one + `],"trash":[],"email":"other@example.test"}`,
		"null-version":          `{"version":null,"jobs":[],"trash":[]}`,
		"negative-version":      `{"version":-1,"jobs":[],"trash":[]}`,
		"missing":               `{"version":2,"trash":[]}`,
		"null":                  `{"version":2,"jobs":null,"trash":[]}`,
		"invalid-row":           `{"version":2,"jobs":[` + one + `,{"id":"two","email":"second@example.test","created_at":"invalid"}],"trash":[]}`,
		"missing-email":         `{"version":2,"jobs":[` + one + `,{"id":"two"}],"trash":[]}`,
		"null-email":            `{"version":2,"jobs":[` + one + `,{"id":"two","email":null}],"trash":[]}`,
		"duplicate-id":          `{"version":2,"jobs":[` + one + `,{"id":"one","email":"second@example.test"}],"trash":[]}`,
		"root-version-alias":    `{"version":2,"Version":3,"jobs":[` + one + `],"trash":[]}`,
		"root-jobs-alias":       `{"version":2,"jobs":[],"Jobs":[` + one + `],"trash":[]}`,
		"root-trash-alias":      `{"version":2,"jobs":[],"trash":[],"Trash":` + trash + `}`,
		"spelling-version":      strings.Replace(good, `"version"`, `"Version"`, 1),
		"spelling-jobs":         strings.Replace(good, `"jobs"`, `"Jobs"`, 1),
		"spelling-trash":        strings.Replace(retained, `"trash"`, `"Trash"`, 1),
		"spelling-email":        strings.Replace(good, `"email"`, `"e_mail"`, 1),
		"spelling-equal-id":     strings.Replace(good, `"id":"one"`, `"id":"one","ID":"one"`, 1),
		"spelling-queued":       strings.Replace(good, `"status":"imported"`, `"status":"queued","operationStatus":"queued"`, 1),
		"spelling-paused":       strings.Replace(good, `"status"`, `"recoveryPaused":true,"status"`, 1),
		"spelling-receipt":      strings.Replace(good, `"status"`, `"totpIntentReceipts":{},"status"`, 1),
		"spelling-origin":       strings.Replace(good, `"status"`, `"logArchiveOrigin":"0001-01-01T00:00:00Z","status"`, 1),
		"spelling-expiry":       strings.Replace(good, `"status"`, `"subscriptionExpiresAt":"2035-01-01T00:00:00Z","status"`, 1),
		"spelling-phone":        strings.Replace(good, `"status"`, `"phoneRetryRequired":true,"status"`, 1),
		"spelling-retained":     strings.Replace(retained, `"status"`, `"oauthResultId":"synthetic","status"`, 1),
		"spelling-trash-jobs":   strings.Replace(retained, `"jobs":[{`, `"Jobs":[{`, 1),
		"spelling-trash-time":   strings.Replace(retained, `"deletedAt"`, `"DeletedAt"`, 1),
		"spelling-trash-review": strings.Replace(retained, `"state":"trashed"`, `"state":"purging","purgeStartedAt":"2026-12-02T00:00:00Z","purge_directory_review":["one"]`, 1),
		"entry-jobs-alias":      `{"version":2,"jobs":[],"trash":` + strings.Replace(trash, `"jobs":[`, `"Jobs":[{"id":"other","email":"first@example.test"}],"jobs":[`, 1) + `}`,
		"entry-id-alias":        `{"version":2,"jobs":[],"trash":` + strings.Replace(trash, `"id":"removed"`, `"id":"removed","ID":"replaced"`, 1) + `}`,
		"duplicate-list":        `{"version":2,"jobs":[` + one + `],"jobs":[],"trash":[]}`,
		"duplicate-trash":       `{"version":2,"jobs":[],"trash":` + trash + `,"tr\u0061sh":[]}`,
		"duplicate-field":       `{"version":2,"jobs":[{"id":"one","id":"two","email":"test@example.test"}],"trash":[]}`,
		"competing-alias":       `{"version":2,"jobs":[{"id":"one","ID":"two","email":"test@example.test"}],"trash":[]}`,
		"trash-alias":           `{"version":2,"jobs":[],"trash":` + strings.Replace(trash, `"id":"one"`, `"id":"one","ID":"two"`, 1) + `}`,
		"nested-duplicate":      `{"version":2,"jobs":[{"id":"first","email":"first@example.test","log_entries":[{"message":"first","message":"second"}]}],"trash":[]}`,
		"invalid-id":            `{"version":2,"jobs":[` + one + `,{"id":"..","email":"second@example.test"}],"trash":[]}`,
		"trash-id":              `{"version":2,"jobs":[{"id":"one","email":"second@example.test"}],"trash":` + trash + `}`,
		"trash-email":           `{"version":2,"jobs":[{"id":"two","email":"FIRST@example.test"}],"trash":` + trash + `}`,
		"not-directory":         good,
		"symlink":               good,
	} {
		t.Run(name, func(t *testing.T) {
			st, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			file, dir := st.Path("job-meta.json"), filepath.Join(st.Root, "one")
			if err := os.WriteFile(file, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "not-directory":
				if err := os.WriteFile(dir, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(t.TempDir(), dir); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			m := NewManager(t.Context(), 1, st, nil)
			m.SetCredentialStore(credentials.NewMemoryStore())
			err = m.Restore(t.Context())
			after, readErr := os.ReadFile(file)
			if err == nil || readErr != nil || !bytes.Equal(after, []byte(input)) || len(m.List()) != 0 || len(m.trash) != 0 || len(m.pending) != 0 {
				t.Fatalf("invalid restore changed state: error=%v unchanged=%v active=%d", err, bytes.Equal(after, []byte(input)), len(m.List()))
			}
			if strings.Contains(err.Error(), "@") || strings.Contains(err.Error(), st.Root) {
				t.Fatal("private metadata in diagnostic")
			}
			if name == "symlink" || name == "not-directory" {
				if err := os.Remove(dir); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(file, []byte(good), 0600); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err != nil || len(m.List()) != 1 || len(m.pending) != 0 {
				t.Fatal("retry after repair", err)
			}
		})
	}
}

func TestRestoreV2RetainsExplicitEmptyEmailWithoutReplay(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	m.SetCredentialStore(credentials.NewMemoryStore())
	if _, err := m.Submit(Spec{ID: "local-task"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		m = NewManager(t.Context(), 1, st, nil)
		m.SetCredentialStore(credentials.NewMemoryStore())
		if err := m.Restore(t.Context()); err != nil {
			t.Fatal(err)
		}
		j, ok := m.Get("local-task")
		if !ok || j.Email != "" || j.Status != StatusFailed || j.OperationStatus != "interrupted" || len(m.pending) != 0 {
			t.Fatal("empty-email job lost or replayed")
		}
		var doc struct {
			Jobs []json.RawMessage `json:"jobs"`
		}
		if err := st.ReadJSON(t.Context(), "job-meta.json", &doc); err != nil || len(doc.Jobs) != 1 {
			t.Fatal("lost persisted job", err)
		}
	}
}

func TestRestoreFailureSurvivesDeferredShutdown(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	input := []byte(`{"version":2,"jobs":[`)
	if err := os.WriteFile(st.Path("job-meta.json"), input, 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	m.SetCredentialStore(credentials.NewMemoryStore())
	if err := m.Restore(t.Context()); err == nil {
		t.Fatal("accepted truncated metadata")
	}
	err = m.Shutdown(t.Context())
	after, readErr := os.ReadFile(st.Path("job-meta.json"))
	if err == nil || readErr != nil || !bytes.Equal(after, input) {
		t.Fatalf("shutdown after failed recovery: %v unchanged=%v", err, bytes.Equal(after, input))
	}
}

func TestRestoreUncertaintyDoesNotTransferToANewRequest(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const file = "job-meta.json"
	input := []byte(`{"version":2,"jobs":[{"id":"original","email":"a@example.test","status":"queued"}],"trash":[]}`)
	if err := st.WriteBytes(t.Context(), file, input); err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, st, nil)
	defer m.cancel()
	m.SetCredentialStore(credentials.NewMemoryStore())
	writes := 0
	m.metadataWriter = func(ctx context.Context, name string, v any) error {
		writes++
		if err := st.WriteJSONWithLimit(ctx, name, v, MetadataJSONLimit); err != nil {
			return err
		}
		return store.ErrDurabilityUncertain
	}
	if err := m.Restore(t.Context()); !errors.Is(err, store.ErrDurabilityUncertain) || len(m.List()) != 0 {
		t.Fatal("wrong recovery receipt", err)
	}
	published, err := os.ReadFile(st.Path(file))
	if err != nil || bytes.Equal(input, published) {
		t.Fatal("missing replacement")
	}
	if _, err := m.Submit(Spec{ID: "later", ImportOnly: true}); !errors.Is(err, ErrAdmissionPersistence) || errors.Is(err, ErrAdmissionUncertain) {
		t.Fatal("a later rejection inherited the prior replacement status", err)
	}
	after, err := os.ReadFile(st.Path(file))
	if err != nil || writes != 1 || !bytes.Equal(after, published) || len(m.List()) != 0 || len(m.pending) != 0 {
		t.Fatal("new admission reached disk")
	}
	m.metadataWriter = nil
	if err := m.Restore(t.Context()); err != nil || len(m.List()) != 1 || len(m.pending) != 0 {
		t.Fatal("retry failed", err)
	}
	if job, ok := m.Get("original"); !ok || job.Status != StatusFailed || job.OperationStatus != "interrupted" {
		t.Fatal("restart lost or replayed interrupted work")
	}
}

func TestRestoreChecksEveryDirectoryBeforeRecovery(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]string
	for i := range 32 {
		records = append(records, map[string]string{"id": fmt.Sprint(i), "email": fmt.Sprintf("%d@example.test", i), "status": "imported"})
	}
	if err := st.WriteJSON(t.Context(), "job-meta.json", map[string]any{"version": 2, "jobs": records, "trash": []any{}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.Path("31"), []byte("wrong type"), 0600); err != nil {
		t.Fatal(err)
	}
	vault := &accountSnapshotCredentialStore{}
	m := NewManager(t.Context(), 1, st, nil)
	defer m.cancel()
	m.SetCredentialStore(vault)
	if err := m.Restore(t.Context()); err == nil || len(m.List()) != 0 || vault.calls.Load() != 0 {
		t.Fatal("invalid batch was partially processed", err, vault.calls.Load())
	}
}

func TestRestoreV2ConcurrentChangeRefusesStaleReplacement(t *testing.T) {
	const file = "job-meta.json"
	first := []byte(`{"version":2,"jobs":[{"id":"first","email":"first@example.test","status":"imported"}],"trash":[]}`)
	second := bytes.ReplaceAll(first, []byte("first"), []byte("later"))
	for _, mode := range []string{"replace", "in-place", "delete"} {
		t.Run(mode, func(t *testing.T) {
			st, err := store.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := st.WriteBytes(t.Context(), file, first); err != nil {
				t.Fatal(err)
			}
			path := st.Path(file)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			called := false
			vault := &restoreCommitFaultVault{beforeCommit: func() error {
				called = true
				switch mode {
				case "delete":
					return os.Remove(path)
				case "in-place":
					if err := os.WriteFile(path, second, 0600); err != nil {
						return err
					}
				default:
					if err := st.WriteBytes(t.Context(), file, second); err != nil {
						return err
					}
				}
				return os.Chtimes(path, info.ModTime(), info.ModTime())
			}}
			m := NewManager(t.Context(), 1, st, nil)
			defer m.cancel()
			m.SetCredentialStore(vault)
			err = m.Restore(t.Context())
			if !called || err == nil || errors.Is(err, store.ErrDurabilityUncertain) || len(m.List()) != 0 {
				t.Fatalf("published stale recovery: changed=%v err=%v", called, err)
			}
			got, readErr := os.ReadFile(path)
			if mode == "delete" {
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Fatal("recreated deleted document")
				}
			} else if readErr != nil || !bytes.Equal(got, second) {
				t.Fatal("overwrote newer metadata")
			}
			m.SetCredentialStore(credentials.NewMemoryStore())
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal("retry refused", err)
			}
			_, found := m.Get("later")
			if found != (mode != "delete") || len(m.pending) != 0 {
				t.Fatal("retry recovered stale data or scheduled work")
			}
		})
	}
}

func TestRestoreV2RetainsBothCollectionsAcrossRestarts(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"version":2,"jobs":[{"id":"active","email":"a@example.test","status":"imported"}],"trash":[{"id":"removed","email":"b@example.test","state":"trashed","deletedAt":"2026-12-01T00:00:00Z","jobs":[{"id":"before","email":"b@example.test"}]}]}`)
	if err := st.WriteBytes(t.Context(), "job-meta.json", raw); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		m := NewManager(t.Context(), 1, st, nil)
		m.SetCredentialStore(credentials.NewMemoryStore())
		err := m.Restore(t.Context())
		m.cancel()
		entry := m.trash["removed"]
		if err != nil || len(m.jobs) != 1 || m.jobs["active"] == nil || len(m.trash) != 1 || entry == nil || len(entry.Jobs) != 1 || entry.Jobs[0].ID != "before" || len(m.pending) != 0 {
			t.Fatal("restore lost active or retained history or scheduled work", err)
		}
	}
}
