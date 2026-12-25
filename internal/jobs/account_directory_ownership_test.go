package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

var sharedDirectoryFixtures = []string{
	"credentials", "account-insights", "account-quality", "console-settings",
	"credential-inventory", "inventory-control-v1", "pool-children-v1", "pool-pipeline-v1",
}

func putDirectorySentinel(t *testing.T, path string) func() {
	t.Helper()
	const marker = "synthetic unrelated local state"
	if err := os.WriteFile(path, []byte(marker), 0600); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if after, err := os.ReadFile(path); err != nil || string(after) != marker {
			t.Error("unrelated data changed")
		}
	}
}

func TestAccountDirectoryOwnershipAdmission(t *testing.T) {
	ids := append([]string{
		"CrEdEnTialS", "account-insights.", "job-meta.json", "maintenance.json",
		"recycle-bin-settings.json", "pool-monitor.json", "sub2api-monitor.json", "cpa-settings.json",
		"ordinary.backup", "other-directory", "directory-link",
	}, sharedDirectoryFixtures...)
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			switch id {
			case "ordinary.backup":
				defer putDirectorySentinel(t, st.Path(id))()
			case "directory-link":
				if err := os.Symlink(t.TempDir(), st.Path(id)); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			case "other-directory":
				discoveryFixture(t, st.Root, id, "other@example.test", StatusImported, false, false)
			}
			const email = "owner@example.test"
			if _, err := m.Submit(Spec{ID: "existing", Email: email, ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			spec := Spec{ID: id, Email: email, ImportOnly: true, Input: map[string]any{"manualExpiresAt": "2027-05-01T00:00:00Z"}}
			if job, created, err := m.SubmitUniqueEmail(spec); err == nil || created || job != nil {
				t.Error("conflicting identity selected an existing account")
			}
			if existing, _ := m.Get("existing"); existing.ManualExpiresAt != "" {
				t.Error("conflicting identity changed an existing account")
			}
			if job, err := m.Submit(spec); err == nil || job != nil || len(m.List()) != 1 {
				t.Error("conflicting identity admitted")
			}
		})
	}
}

func TestAccountDirectoryOwnershipSharedDirectories(t *testing.T) {
	for _, action := range []string{"restart", "rescan", "purge"} {
		t.Run(action, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			const email = "same@example.test"
			for _, id := range sharedDirectoryFixtures {
				discoveryFixture(t, st.Root, id, email, StatusImported, false, false)
				defer putDirectorySentinel(t, filepath.Join(st.Root, id, "marker"))()
			}
			switch action {
			case "restart":
				if err := m.Restore(t.Context()); err != nil {
					t.Fatal(err)
				}
			case "rescan":
				if err := m.SyncOutputs(t.Context(), true); err != nil {
					t.Fatal(err)
				}
			case "purge":
				for _, id := range []string{"Legacy.account-1_2", ".legacy", "credentials-v2", "user.json"} {
					if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
						t.Fatal(err)
					}
				}
				discoveryFixture(t, st.Root, ".legacy", " SAME@Example.Test ", StatusImported, false, false)
				entry := trashOne(t, m, "user.json")
				m.SetTrashPurgeHook(func(_ context.Context, group *TrashEntry) error {
					if len(group.Jobs) != 4 {
						t.Error("shared directories added to the cleanup hook")
					}
					return nil
				})
				if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 1 || err != nil {
					t.Fatalf("normal group did not complete: %d %v", n, err)
				}
				if _, err := os.Stat(st.Path(".legacy")); !errors.Is(err, os.ErrNotExist) {
					t.Error("legitimate historical directory not removed")
				}
			}
			if len(m.List()) != 0 || len(m.ListTrash()) != 0 {
				t.Error("shared directories claimed as accounts")
			}
		})
	}
}

func TestAccountDirectoryOwnershipRecovery(t *testing.T) {
	const row = `{"id":"credentials","email":"synthetic@example.test"}`
	for name, doc := range map[string]string{
		"legacy":   row,
		"v1":       `{"version":1,"jobs":[` + row + `]}`,
		"active":   `{"version":2,"jobs":[` + row + `],"trash":[]}`,
		"retained": `{"version":2,"jobs":[],"trash":[{"id":"group","email":"synthetic@example.test","deletedAt":"2026-11-01T00:00:00Z","state":"trashed","jobs":[` + row + `]}]}`,
		"purging":  `{"version":2,"jobs":[],"trash":[{"id":"group","email":"synthetic@example.test","deletedAt":"2026-11-01T00:00:00Z","state":"purging","purgeStartedAt":"2026-11-02T00:00:00Z","jobs":[` + row + `]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _ := trashManager(t)
			if err := st.WriteBytes(t.Context(), "job-meta.json", []byte(doc)); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err == nil || len(m.List()) != 0 || len(m.ListTrashForSweep()) != 0 {
				t.Error("reserved directory from metadata became live")
			}
			if err := m.Shutdown(t.Context()); !errors.Is(err, errRecoveryPending) {
				t.Error("failed recovery did not preserve the write barrier")
			}
			if raw, err := os.ReadFile(st.Path("job-meta.json")); err != nil || !bytes.Equal(raw, []byte(doc)) {
				t.Error("conflicting metadata rewritten")
			}
		})
	}
}

func TestAccountDirectoryOwnershipRecheckedBeforeRemoval(t *testing.T) {
	const email = "owned@example.test"
	for _, action := range []string{"purge", "restore", "legacy-delete", "after-hook"} {
		for _, replacement := range []string{"file", "directory-link", "other-email", "other-id", "new-directory"} {
			if replacement == "new-directory" && action != "after-hook" {
				continue
			}
			t.Run(action+"/"+replacement, func(t *testing.T) {
				m, st, vault := trashManager(t)
				defer m.cancel()
				for _, id := range []string{"first", "second"} {
					if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
						t.Fatal(err)
					}
				}
				if err := vault.Save(email, credentials.Credentials{}); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(st.Path("first"), 0700); err != nil {
					t.Fatal(err)
				}
				// Keep this a valid first history. Without an owner, its
				// unrelated sentinel would itself block admission.
				discoveryFixture(t, st.Root, "first", email, StatusImported, false, false)
				defer putDirectorySentinel(t, filepath.Join(st.Root, "first", "retained"))()
				var group string
				if action != "legacy-delete" {
					group = trashOne(t, m, "first").ID
				}
				path := st.Path("second")
				var verify func()
				replace := func() {
					// Soft deletion may create a log archive in this directory.
					if err := os.Rename(path, filepath.Join(t.TempDir(), "saved")); err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
					switch replacement {
					case "file":
						verify = putDirectorySentinel(t, path)
					case "directory-link":
						target := t.TempDir()
						if err := os.Symlink(target, path); err != nil {
							t.Skipf("symlinks unavailable: %v", err)
						}
						verify = func() {
							if got, err := os.Readlink(path); err != nil || got != target {
								t.Error("directory link removed")
							}
						}
					default:
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
						if replacement != "new-directory" {
							id, owner := "second", "other@example.test"
							if replacement == "other-id" {
								id, owner = "not-second", email
							}
							if err := os.WriteFile(filepath.Join(path, "job-meta.json"), fmt.Appendf(nil, `{"version":2,"trash":[],"jobs":[{"id":%q,"email":%q}]}`, id, owner), 0600); err != nil {
								t.Fatal(err)
							}
						}
						verify = putDirectorySentinel(t, filepath.Join(path, "marker"))
					}
				}
				if action != "after-hook" {
					replace()
				}
				m.SetTrashPurgeHook(func(_ context.Context, _ *TrashEntry) error {
					if action != "after-hook" {
						t.Error("cleanup hook ran after a known path conflict")
					} else {
						replace()
					}
					return nil
				})
				var n int
				var err error
				switch action {
				case "legacy-delete":
					n, err = m.DeleteAccounts(t.Context(), []string{"first"})
				case "restore":
					n, err = m.RestoreTrash(t.Context(), []string{group})
				default:
					n, err = m.PurgeTrash(t.Context(), []string{group})
				}
				if err == nil || n != 0 || strings.Contains(err.Error(), st.Root) || strings.Contains(err.Error(), "@") {
					t.Error("path conflict not safely rejected")
				}
				if verify == nil {
					t.Fatal("replacement was not exercised")
				}
				verify()
				if _, err := vault.Load(email); err != nil {
					t.Error("credential removed despite conflict")
				}
				if action == "legacy-delete" {
					if len(m.List()) != 2 {
						t.Error("legacy delete lost ownership")
					}
				} else if entry, exists := m.GetTrash(group); !exists || (action == "after-hook") != (entry.State == TrashStatePurging) {
					t.Error("wrong retained state after rejection")
				}
			})
		}
	}
}

func TestAccountDirectoryOwnershipPreservesGroupIDsAndRetriesMissingDirectories(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	// A group ID and an account directory ID occupy different namespaces.
	// Both records are valid imports without a private output directory.
	const data = `{"version":2,"jobs":[],"trash":[
		{"id":"credentials","email":"one@example.test","deletedAt":"2026-11-01T00:00:00Z","state":"trashed","jobs":[{"id":"Legacy.user","email":"one@example.test"}]},
		{"id":"account-insights","email":"two@example.test","deletedAt":"2026-11-01T00:00:00Z","state":"purging","purgeStartedAt":"2026-11-02T00:00:00Z","jobs":[{"id":"two","email":"two@example.test"}]}
	]}`
	if err := st.WriteBytes(t.Context(), "job-meta.json", []byte(data)); err != nil {
		t.Fatal(err)
	}
	// A file created while the console was stopped blocks only its own
	// group, even for an already committed, non-restorable purge.
	path := st.Path("two")
	verify := putDirectorySentinel(t, path)
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := m.PurgeTrash(t.Context(), []string{"account-insights"}); n != 0 || !errors.Is(err, ErrTrashConflict) {
		t.Fatalf("conflict = %d %v", n, err)
	}
	verify()
	if n, err := m.RestoreTrash(t.Context(), []string{"account-insights"}); n != 0 || !errors.Is(err, ErrTrashPurging) {
		t.Fatal("committed purge became restorable")
	}
	if n, err := m.PurgeTrash(t.Context(), []string{"credentials"}); n != 1 || err != nil {
		t.Fatalf("unrelated group blocked: %d %v", n, err)
	}
	verify()
	if err := os.Rename(path, filepath.Join(t.TempDir(), "kept")); err != nil {
		t.Fatal(err)
	}
	if n, err := m.PurgeTrash(t.Context(), []string{"account-insights"}); n != 1 || err != nil || len(m.ListTrash()) != 0 {
		t.Fatalf("retry after conflict = %d %v", n, err)
	}
	restarted := NewManager(t.Context(), 1, st, nil)
	defer restarted.cancel()
	if err := restarted.Restore(t.Context()); err != nil || len(restarted.List()) != 0 || len(restarted.ListTrash()) != 0 {
		t.Fatal("completed cleanup was not durable", err)
	}
}

func TestAccountDirectoryOwnershipConflictingHistory(t *testing.T) {
	const email = "archived@example.test"
	for name, fixture := range map[string]struct{ metadata, output, journal, grant string }{
		"repeated-owner":      {metadata: `{"email":"other@example.test","email":"archived@example.test"}`},
		"repeated-id":         {metadata: `{"id":"other","id":"record","email":"archived@example.test"}`},
		"case-alias":          {metadata: `{"EMAIL":"other@example.test","email":"archived@example.test"}`},
		"legacy-alias":        {metadata: `{"e_mail":"other@example.test","email":"archived@example.test"}`},
		"foreign-output":      {output: `{"extra":{"email":"other@example.test"}}`},
		"wrong-primary":       {output: `{"extra":{"email":"other@example.test"}},{"extra":{"email":"archived@example.test"}}`},
		"conflicting-fields":  {output: `{"credentials":{"email":"archived@example.test"},"extra":{"email":"other@example.test"}}`},
		"foreign-journal":     {journal: "other@example.test"},
		"foreign-grant-owner": {grant: `{"email":"other@example.test"}`},
		"disagreement":        {metadata: `{"email":"archived@example.test"}`, output: `{"extra":{"email":"other@example.test"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			if _, err := m.Submit(Spec{ID: "record", Email: email, ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			group := trashOne(t, m, "record")
			dir := st.Path("record")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			write := func(file, contents string) {
				t.Helper()
				if contents != "" {
					if err := os.WriteFile(filepath.Join(dir, file), []byte(contents), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			write("job-meta.json", fixture.metadata)
			write("oauth-grant.json", fixture.grant)
			if fixture.output != "" {
				write("sub2api-import-oauth.json", `{"type":"sub2api-data","accounts":[`+fixture.output+`]}`)
			}
			if fixture.journal != "" {
				write("totp-setup-result.json", fmt.Sprintf(`{"version":1,"reset_totp_requested":true,"email":%q}`, fixture.journal))
			}
			verify := putDirectorySentinel(t, filepath.Join(dir, "retained"))
			calls := 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { calls++; return nil })
			if n, err := m.PurgeTrash(t.Context(), []string{group.ID}); !errors.Is(err, ErrTrashConflict) || n != 0 || calls != 0 {
				t.Fatalf("contradictory ownership reached cleanup: %d hooks, %d completed, %v", calls, n, err)
			}
			verify()
			if n, err := m.RestoreTrash(t.Context(), []string{group.ID}); !errors.Is(err, ErrTrashConflict) || n != 0 {
				t.Fatalf("contradictory ownership restored: %d %v", n, err)
			}
			if err := os.Rename(dir, filepath.Join(t.TempDir(), "preserved")); err != nil {
				t.Fatal(err)
			}
			discoveryFixture(t, st.Root, "record", " Archived@Example.test ", StatusImported, true, false)
			if n, err := m.PurgeTrash(t.Context(), []string{group.ID}); n != 1 || err != nil || calls != 1 {
				t.Fatalf("repair failed: %d hooks, %d completed, %v", calls, n, err)
			}
		})
	}
}

func TestAccountDirectoryOwnershipFilesystemAliases(t *testing.T) {
	for _, retained := range []bool{false, true} {
		t.Run(fmt.Sprintf("retained-%v", retained), func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			if _, err := m.Submit(Spec{ID: "History", Email: "one@example.test", ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			if retained {
				trashOne(t, m, "History")
			}
			if err := os.MkdirAll(st.Path("History"), 0700); err != nil {
				t.Fatal(err)
			}
			verify := putDirectorySentinel(t, filepath.Join(st.Path("History"), "preserved"))
			_, aliasErr := os.Stat(st.Path("history"))
			if aliasErr != nil && !errors.Is(aliasErr, os.ErrNotExist) {
				t.Fatal(aliasErr)
			}
			_, err := m.Submit(Spec{ID: "history", Email: "other@example.test", ImportOnly: true})
			if aliasErr == nil && err == nil {
				t.Fatal("one directory assigned to two accounts")
			}
			if aliasErr != nil && err != nil {
				t.Fatal("independent directory rejected", err)
			}
			verify()
		})
	}
}

func TestAccountDirectoryOwnershipAliasesAtStartup(t *testing.T) {
	for _, retained := range []bool{false, true} {
		t.Run(fmt.Sprintf("retained-%v", retained), func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			one := `{"id":"History","email":"one@example.test"}`
			other := `{"id":"history","email":"other@example.test"}`
			raw := `{"version":2,"jobs":[` + one + `,` + other + `],"trash":[]}`
			if retained {
				raw = `{"version":2,"jobs":[` + one + `],"trash":[{"id":"group","state":"trashed","deletedAt":"2026-11-01T00:00:00Z","email":"other@example.test","jobs":[` + other + `]}]}`
			}
			if err := st.WriteBytes(t.Context(), "job-meta.json", []byte(raw)); err != nil {
				t.Fatal(err)
			}
			_, aliasErr := os.Stat(st.Path("JOB-META.JSON"))
			if aliasErr != nil && !errors.Is(aliasErr, os.ErrNotExist) {
				t.Fatal(aliasErr)
			}
			err := m.Restore(t.Context())
			if aliasErr == nil {
				if err == nil || len(m.List()) != 0 || len(m.ListTrash()) != 0 {
					t.Fatal("aliases restored into shared directory")
				}
				if data, readErr := os.ReadFile(st.Path("job-meta.json")); readErr != nil || string(data) != raw {
					t.Fatal("source changed after rejection")
				}
			} else if err != nil || len(m.List())+len(m.ListTrash()) != 2 {
				t.Fatal("independent names rejected", err)
			}
		})
	}
}

func TestAccountDirectoryOwnershipDiskSpellingPreservesRecordedIdentity(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	const email = "recorded@example.test"
	if _, err := m.Submit(Spec{ID: "History", Email: email, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(st.Path("history"), 0700); err != nil {
		t.Fatal(err)
	}
	_, aliasErr := os.Stat(st.Path("History"))
	if aliasErr != nil && !errors.Is(aliasErr, os.ErrNotExist) {
		t.Fatal(aliasErr)
	}
	want := 1
	owner := "History"
	if aliasErr != nil {
		want = 2
		owner = "history"
	}
	// Keep the metadata bound to the recorded ID even when the disk
	// preserves a different spelling for that same directory.
	discoveryFixture(t, st.Root, owner, email, StatusImported, false, false)
	if err := m.SyncOutputs(t.Context(), true); err != nil || len(m.List()) != want {
		t.Fatalf("scan produced %d records, want %d: %v", len(m.List()), want, err)
	}
	restarted := NewManager(t.Context(), 1, st, nil)
	defer restarted.cancel()
	if err := restarted.Restore(t.Context()); err != nil || len(restarted.List()) != want {
		t.Fatalf("restart produced %d records, want %d: %v", len(restarted.List()), want, err)
	}
	entry := trashOne(t, restarted, "History")
	result, err := restarted.PurgeTrashWithResult(t.Context(), []string{entry.ID})
	if err != nil || result.Count != 1 || len(result.AffectedIDs) != want {
		t.Fatalf("cleanup = %d, histories = %d, want %d: %v", result.Count, len(result.AffectedIDs), want, err)
	}
	if _, err := os.Stat(st.Path("history")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("owned history remains", err)
	}
}

func TestAccountDirectoryOwnershipLegacyDocumentHasSeparateCleanupScope(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	const id, email = "legacy", "archived@example.test"
	discoveryFixture(t, st.Root, id, email, StatusImported, false, false)
	path := filepath.Join(st.Path(id), "sub2api-import-oauth.json")
	const document = `{"type":"sub2api-data","accounts":[{"extra":{"email":"archived@example.test"}},{"extra":{"email":"other@example.test"}}]}`
	if err := os.WriteFile(path, []byte(document), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
		t.Fatalf("existing task identity rejected: %v", err)
	}
	entry := trashOne(t, m, id)
	if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) {
		t.Fatalf("shared document could be erased: %d %v", n, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != document {
		t.Fatal("multi-account document changed")
	}
	if n, err := m.RestoreTrash(t.Context(), []string{entry.ID}); n != 1 || err != nil || len(m.List()) != 1 || m.ActiveAccountOperation(id) || m.QueuePosition(id) != 0 {
		t.Fatalf("could not restore original task without replay: %d %v", n, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != document {
		t.Fatal("restore wrote to the document")
	}
}

func TestAccountDirectoryOwnershipImportDoesNotClaimDifferentPrimary(t *testing.T) {
	for _, unique := range []bool{false, true} {
		t.Run(fmt.Sprintf("unique-%v", unique), func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			const id = "legacy"
			if err := os.Mkdir(st.Path(id), 0700); err != nil {
				t.Fatal(err)
			}
			const doc = `{"type":"sub2api-data","accounts":[{"extra":{"email":"old@example.test"}}]}`
			path := filepath.Join(st.Path(id), "sub2api-import-oauth.json")
			if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
				t.Fatal(err)
			}
			spec := Spec{ID: id, Email: "different@example.test", ImportOnly: true}
			var err error
			if unique {
				_, _, err = m.SubmitUniqueEmail(spec)
			} else {
				_, err = m.Submit(spec)
			}
			if err == nil || len(m.List()) != 0 {
				t.Fatal("import claimed another account's history")
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != doc {
				t.Fatal("conflicting import touched the legacy file")
			}
			spec.Email = "old@example.test"
			if _, err := m.Submit(spec); err != nil {
				t.Fatal("matching import rejected", err)
			}
		})
	}
}

func TestAccountDirectoryOwnershipDocumentRows(t *testing.T) {
	const email = "archived@example.test"
	const file = "sub2api-import-oauth.json"
	for _, tc := range []struct {
		name, row string
		owned     bool
	}{
		{"same", `{"extra":{"email":" ARCHIVED@Example.test "}}`, true},
		{"foreign", `{"extra":{"email":"other@example.test"}}`, false},
		{"unknown", `{}`, false},
		{"no-owner", `{"extra":{"email":null}}`, false},
		{"conflicting", `{"credentials":{"email":"archived@example.test"},"extra":{"email":"other@example.test"}}`, false},
	} {
		t.Run(file+"/"+tc.name, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			if _, err := m.Submit(Spec{ID: "record", Email: email, ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			discoveryFixture(t, st.Root, "record", email, StatusImported, false, false)
			entry := trashOne(t, m, "record")
			path := filepath.Join(st.Path("record"), file)
			doc := `{"type":"sub2api-data","accounts":[{"extra":{"email":"archived@example.test"}},` + tc.row + `]}`
			if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
				t.Fatal(err)
			}
			n, err := m.PurgeTrash(t.Context(), []string{entry.ID})
			if tc.owned {
				if n != 1 || err != nil {
					t.Fatalf("same-owner document not cleared: %d %v", n, err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("owned document remains")
				}
			} else {
				if n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Fatalf("unconfirmed row did not block whole-directory cleanup: %d %v", n, err)
				}
				if b, err := os.ReadFile(path); err != nil || string(b) != doc {
					t.Fatal("foreign row changed")
				}
			}
		})
	}
}

func TestAccountDirectoryOwnershipReplacementSurvivesRetry(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart-%v", restart), func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			const id, email = "record", "archived@example.test"
			if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			discoveryFixture(t, st.Root, id, email, StatusImported, false, false)
			entry := trashOne(t, m, id)
			original := filepath.Join(t.TempDir(), "original")
			var check func()
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
				if err := os.Rename(st.Path(id), original); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(st.Path(id), 0700); err != nil {
					t.Fatal(err)
				}
				check = putDirectorySentinel(t, filepath.Join(st.Path(id), "unrelated"))
				return nil
			})
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) || check == nil {
				t.Fatalf("first replacement: %d %v", n, err)
			}
			check()
			if restart {
				m = NewManager(t.Context(), 1, st, nil)
				defer m.cancel()
				if err := m.Restore(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { calls++; return nil })
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) || calls != 0 {
				t.Fatalf("retry adopted replacement: %d hooks, %d completed, %v", calls, n, err)
			}
			check()
			if _, err := m.RestoreTrash(t.Context(), []string{entry.ID}); !errors.Is(err, ErrTrashPurging) {
				t.Fatal("purge became restorable")
			}
			if err := os.Rename(st.Path(id), filepath.Join(t.TempDir(), "retained")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(original, st.Path(id)); err != nil {
				t.Fatal(err)
			}
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 1 || err != nil || calls != 1 {
				t.Fatalf("original directory could not finish: %d %v", n, err)
			}
		})
	}
}

func TestAccountDirectoryOwnershipReplacementAtHookFailure(t *testing.T) {
	for _, failHook := range []bool{true, false} {
		t.Run(fmt.Sprintf("hook-error-%v", failHook), func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			const email = "archived@example.test"
			ids := []string{"first", "second"}
			for _, id := range ids {
				if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
					t.Fatal(err)
				}
				discoveryFixture(t, st.Root, id, email, StatusImported, false, false)
			}
			entry := trashOne(t, m, ids[0])
			original := t.TempDir()
			var checkSecond func()
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
				for _, id := range ids {
					if err := os.Rename(st.Path(id), filepath.Join(original, id)); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(st.Path(id), 0700); err != nil {
						t.Fatal(err)
					}
				}
				checkSecond = putDirectorySentinel(t, filepath.Join(st.Path("second"), "unrelated"))
				if failHook {
					return ErrTrashBusy
				}
				return nil
			})
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 0 || err == nil || checkSecond == nil {
				t.Fatalf("initial failure: %d %v", n, err)
			}
			if err := os.Remove(st.Path("first")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(original, "first"), st.Path("first")); err != nil {
				t.Fatal(err)
			}
			m.SetTrashPurgeHook(nil)
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) {
				t.Fatalf("follow-up lost second replacement: %d %v", n, err)
			}
			checkSecond()
			if err := os.Rename(st.Path("second"), filepath.Join(t.TempDir(), "preserved")); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(original, "second"), st.Path("second")); err != nil {
				t.Fatal(err)
			}
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 1 || err != nil {
				t.Fatalf("repair did not finish: %d %v", n, err)
			}
		})
	}
}

func TestTrashDirectoryReplacementWithUnreadableMetadata(t *testing.T) {
	for _, replacements := range []int{0, 1, 2} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("replaced-%d/restart-%t", replacements, restart), func(t *testing.T) {
				m, st, _ := trashManager(t)
				defer m.cancel()
				const email = "retained@example.test"
				ids := []string{"target", "peer"}
				for _, id := range ids {
					if _, err := m.Submit(Spec{ID: id, Email: email, ImportOnly: true}); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(st.Path(id), 0700); err != nil {
						t.Fatal(err)
					}
					if replacements != 0 {
						discoveryFixture(t, st.Root, id, email, StatusImported, false, false)
					}
				}
				entry := trashOne(t, m, ids[0])
				saved := t.TempDir()
				block := filepath.Join(st.Path("target"), "job-meta.json")
				var check func()
				m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
					for _, id := range ids[:replacements] {
						if err := os.Rename(st.Path(id), filepath.Join(saved, id)); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(st.Path(id), 0700); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Mkdir(block, 0700); err != nil {
						t.Fatal(err)
					}
					sentinelDir := st.Path("target")
					if replacements == 0 {
						// Preserve the log-only control: an unrelated new root
						// sibling would now independently require review.
						sentinelDir = filepath.Join(sentinelDir, "operation-logs")
					}
					check = putDirectorySentinel(t, filepath.Join(sentinelDir, "marker"))
					return ErrTrashBusy
				})
				purge := func() (int, error) { return m.PurgeTrash(t.Context(), []string{entry.ID}) }
				if n, err := purge(); n != 0 || !errors.Is(err, ErrTrashInspection) || check == nil {
					t.Fatalf("expected inspection failure, got %d %v", n, err)
				}
				if stored, ok := m.GetTrash(entry.ID); !ok || stored.LastError != ErrTrashInspection.Error() {
					t.Error("retained failure lost inspection priority")
				}
				check()
				// Removing the read failure does not establish ownership of the
				// replacement. Restoring a different path must not clear it either.
				if err := os.Remove(block); err != nil {
					t.Fatal(err)
				}
				restore := func(id string) {
					t.Helper()
					if err := os.Rename(st.Path(id), filepath.Join(t.TempDir(), "unrelated")); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(filepath.Join(saved, id), st.Path(id)); err != nil {
						t.Fatal(err)
					}
				}
				if replacements == 2 {
					restore("peer")
				}
				if restart {
					m = NewManager(t.Context(), 1, st, nil)
					defer m.cancel()
					if err := m.Restore(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				m.SetTrashPurgeHook(nil)
				if replacements > 0 {
					if n, err := purge(); n != 0 || !errors.Is(err, ErrTrashConflict) {
						t.Error("retry accepted a replacement after its metadata error cleared")
					}
					check()
					restore("target")
				}
				if n, err := purge(); n != 1 || err != nil {
					t.Fatalf("unchanged or repaired directory could not finish: %d %v", n, err)
				}
			})
		}
	}
}

func TestAccountDirectoryRejectsForeignDetachedIssuedGrant(t *testing.T) {
	for _, resultID := range []string{"job-0123456789abcdef0123", "job-1795640000000000000"} {
		t.Run(resultID, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			const id = "same-directory"
			dir, err := store.New(st.Path(id))
			if err != nil {
				t.Fatal(err)
			}
			path := dir.Path("oauth-grant-" + resultID + ".json")
			if err := protocol.WriteSavedOAuthGrant(path, issuedGrantFixture("old@example.test", "")); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Submit(Spec{ID: id, Email: "new@example.test", ImportOnly: true}); err == nil {
				t.Fatal("new email claimed a directory containing a detached issued grant")
			}
			if _, ok := m.Get(id); ok {
				t.Fatal("conflicting import became visible")
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("rejected import changed the old grant", err)
			}
			if err := dir.WriteBytes(t.Context(), filepath.Base(path)+".bak", []byte("{")); err != nil {
				t.Fatal(err)
			}
			if err := dir.WriteBytes(t.Context(), "."+filepath.Base(path)+".tmp", []byte("{")); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Submit(Spec{ID: id, Email: " OLD@Example.test ", ImportOnly: true}); err != nil {
				t.Fatal("matching import was blocked", err)
			}
			entry := trashOne(t, m, id)
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 1 || err != nil {
				t.Fatal("matching cleanup was blocked", n, err)
			}
		})
	}
}

func TestTrashPurgeRejectsForeignDetachedIssuedGrant(t *testing.T) {
	for _, resultID := range []string{"job-0123456789abcdef0123", "job-1795640000000000000"} {
		t.Run(resultID, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			if _, err := m.Submit(Spec{ID: "known", Email: "kept@example.test", ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			entry := trashOne(t, m, "known")
			path := filepath.Join(st.Path("known"), "oauth-grant-"+resultID+".json")
			if err := protocol.WriteSavedOAuthGrant(path, issuedGrantFixture("other@example.test", "")); err != nil {
				t.Fatal(err)
			}
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) {
				t.Fatal("purge ignored detached issued identity", n, err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("conflicting grant was deleted", err)
			}
			if retained, ok := m.GetTrash(entry.ID); !ok || retained.State != TrashStateTrashed {
				t.Fatal("conflict was detected after committing an irreversible purge")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error {
				return protocol.WriteSavedOAuthGrant(path, issuedGrantFixture("other@example.test", ""))
			})
			if n, err := m.PurgeTrash(t.Context(), []string{entry.ID}); n != 0 || !errors.Is(err, ErrTrashConflict) {
				t.Fatal("replacement escaped last directory check", n, err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("late grant was deleted", err)
			}
		})
	}
}

func TestAccountDirectoryOwnershipExistingIssuedPath(t *testing.T) {
	for _, source := range []string{"root record", "directory record", "unbound copy", "unbound copy with local owner"} {
		t.Run(source, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			const id, primary, foreign = "current", "primary@example.test", "foreign@example.test"
			const resultID = "prior-operation"
			if _, err := m.Submit(Spec{ID: id, Email: primary, ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			dir, err := store.New(st.Path(id))
			if err != nil {
				t.Fatal(err)
			}
			historical := &Job{ID: id, Email: primary, OAuthResultID: resultID}
			switch source {
			case "root record":
				m.mu.Lock()
				m.jobs[id].OAuthResultID = resultID
				err := m.persistLocked()
				m.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			case "directory record":
				if err := dir.WriteJSON(t.Context(), "job-meta.json", jobMetadataFixture(jobMetadata(historical))); err != nil {
					t.Fatal(err)
				}
			case "unbound copy with local owner":
				discoveryFixture(t, st.Root, id, primary, StatusImported, false, false)
			}
			path := OAuthGrantPath(st.Root, historical)
			if err := protocol.WriteSavedOAuthGrant(path, issuedGrantFixture(foreign, "")); err != nil {
				t.Fatal(err)
			}
			subject := AccountSubject{Email: foreign}
			want := AccountOutputMatch
			if strings.HasPrefix(source, "unbound copy") {
				want = AccountAbsent
			}
			if got, err := m.AccountAbsence(t.Context(), []AccountSubject{subject}); err != nil || got[subject] != want {
				t.Error("wrong result for non-generated name", got, err)
			}
			entry := trashOne(t, m, id)
			n, err := m.PurgeTrash(t.Context(), []string{entry.ID})
			if source == "unbound copy with local owner" {
				if err != nil || n != 1 {
					t.Fatal("unreferenced non-operation name blocked cleanup", n, err)
				}
				return
			}
			if n != 0 || !errors.Is(err, ErrTrashConflict) {
				t.Fatal("conflicting or unowned contents were ignored", n, err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal("conflicting or unowned contents were changed", err)
			}
		})
	}
}
