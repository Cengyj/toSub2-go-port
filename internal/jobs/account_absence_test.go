package jobs

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/accountlock"
	"tosub2-go-port/internal/credentials"
	"tosub2-go-port/internal/privatestate"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func TestAccountAbsenceStatesShareDecisionWithHold(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	ctx := t.Context()
	active := AccountSubject{Email: " CURRENT@example.test "}
	retained := AccountSubject{Email: "kept@example.test"}
	output := AccountSubject{Email: "previous@example.test"}
	busy := AccountSubject{Email: "busy@example.test"}
	free := AccountSubject{Email: "free@example.test"}
	invalid := AccountSubject{Email: " "}
	for id, subject := range map[string]AccountSubject{"active": active, "kept": retained} {
		if _, err := m.Submit(Spec{ID: id, Email: subject.Email, ImportOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	discoveryFixture(t, st.Root, "active", "current@example.test", StatusImported, true, false)
	discoveryFixture(t, st.Root, "legacy", output.Email, StatusImported, false, false)
	entry := trashOne(t, m, "kept")
	lease := emailObservationLease(t, m, ctx, busy.Email)
	defer lease.Release()
	input := []AccountSubject{active, retained, output, busy, free, free, invalid}
	want := map[AccountSubject]AccountAbsenceState{
		active: AccountRetained, retained: AccountRetained, output: AccountOutputMatch,
		busy: AccountOccupied, free: AccountAbsent, invalid: AccountUnconfirmed,
	}
	check := func() {
		t.Helper()
		got, err := m.AccountAbsence(ctx, input)
		if err != nil || !maps.Equal(got, want) {
			t.Errorf("states %v, want %v, err %v", got, want, err)
		}
		absent, err := m.AbsentAccounts(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		for subject, state := range want {
			end, err := m.HoldAbsentAccount(ctx, subject)
			if end != nil {
				end()
			}
			allowed := state == AccountAbsent
			if absent[subject] != allowed || (end != nil) != allowed || (err == nil) != allowed {
				t.Errorf("inconsistent hold for state %d", state)
			}
		}
	}
	check()
	lease.Release()
	if _, err := m.PurgeTrash(ctx, []string{entry.ID}); err != nil {
		t.Fatal(err)
	}
	want[busy], want[retained] = AccountAbsent, AccountAbsent
	check()
}

func TestAccountAbsenceErrorsAreScopedAndSafe(t *testing.T) {
	for _, area := range []string{"metadata", "output", "directory", "paused", "canceled"} {
		t.Run(area, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := m.Restore(ctx); err != nil {
				t.Fatal(err)
			}
			s := AccountSubject{Email: "free@example.test"}
			input := []AccountSubject{s}
			want := ErrAccountOutputUnreadable
			switch area {
			case "metadata":
				want = ErrAccountMetadataUnreadable
				if err := st.WriteBytes(ctx, "job-meta.json", []byte("private-broken-metadata")); err != nil {
					t.Fatal(err)
				}
			case "output", "directory":
				dir, err := store.New(st.Path("private-directory"))
				if err != nil {
					t.Fatal(err)
				}
				name := "sub2api-import-oauth.json"
				if area == "directory" {
					name = "job-meta.json"
				}
				if err := dir.WriteBytes(ctx, name, []byte("private-broken-output")); err != nil {
					t.Fatal(err)
				}
			case "paused":
				m.SetAdmissionPaused(true)
				want = errAccountAbsenceUnconfirmed
			case "canceled":
				cancel()
				want = context.Canceled
			}
			states, stateErr := m.AccountAbsence(ctx, input)
			absent, absentErr := m.AbsentAccounts(ctx, input)
			end, holdErr := m.HoldAbsentAccount(ctx, s)
			if end != nil {
				end()
			}
			if end != nil || states[s] != AccountUnconfirmed || absent[s] {
				t.Fatal("unconfirmed source authorized an operation")
			}
			for _, err := range []error{stateErr, absentErr, holdErr} {
				if !errors.Is(err, want) || (area != "canceled" && !errors.Is(err, errAccountAbsenceUnconfirmed)) ||
					errors.Is(err, ErrAccountMetadataUnreadable) != (area == "metadata") ||
					errors.Is(err, ErrAccountOutputUnreadable) != (area == "output" || area == "directory") {
					t.Error("wrong failure category", err)
				}
				if err == nil || strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), st.Root) || strings.Contains(err.Error(), s.Email) {
					t.Fatal("private evidence in diagnostic")
				}
			}
		})
	}
}

func TestAccountAbsenceProductionArtifacts(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	ctx := t.Context()
	if err := m.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if err := privatestate.Require(st.Root); err != nil {
		t.Fatal(err)
	}
	registerCompletionFixture(t, st.Root)
	dir, err := store.New(st.Path("cli-test"))
	if err != nil {
		t.Fatal(err)
	}
	old := AccountSubject{Email: "old@example.test"}
	issued := AccountSubject{Email: "issued@example.test"}
	journal := AccountSubject{Email: "journal@example.test"}
	renamed := AccountSubject{Email: "new@example.test", UserID: "member", Workspace: "space"}
	free := AccountSubject{Email: "free@example.test"}
	discoveryFixture(t, st.Root, "legacy", old.Email, StatusImported, false, false)
	if err := protocol.WriteSavedOAuthGrant(dir.Path("oauth-grant.json"), issuedGrantFixture(issued.Email, "")); err != nil {
		t.Fatal(err)
	}
	const operation = "synthetic-operation"
	journalPath := dir.Path("totp-setup-result.json")
	if err := privatestate.WriteJSON(ctx, journalPath, "totp-reset", journal.Email, operation, map[string]any{
		"email": journal.Email, "operation_id": operation, "reset_totp_requested": true,
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(journalPath)
	if err != nil || bytes.Contains(raw, []byte(journal.Email)) {
		t.Fatal("fixture journal was not protected")
	}
	token := expiryClaimsToken(t, map[string]any{"chatgpt_user_id": "member", "chatgpt_account_id": "space"})
	export, err := protocol.BuildSub2APIOAuthExport(protocol.TokenSet{IDToken: token, AccessToken: token, RefreshToken: "synthetic"}, protocol.DefaultCodexClientID, old.Email, "", 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteJSON(ctx, "sub2api-import-oauth.json", export); err != nil {
		t.Fatal(err)
	}
	input := []AccountSubject{old, issued, journal, renamed, free}
	got, err := m.AbsentAccounts(ctx, input)
	if err != nil || !maps.Equal(got, map[AccountSubject]bool{free: true}) {
		t.Fatal("production reader unexpectedly rejected or lost an owner", err)
	}
	want := map[AccountSubject]AccountAbsenceState{old: AccountOutputMatch, issued: AccountOutputMatch, journal: AccountOutputMatch, renamed: AccountOutputMatch, free: AccountAbsent}
	invalid := renamed
	invalid.Email = ""
	input = append(input, invalid)
	want[invalid] = AccountUnconfirmed
	if got, err := m.AccountAbsence(ctx, input); err != nil || !maps.Equal(got, want) {
		t.Fatal("production evidence misclassified", got, err)
	}
	if after, err := os.ReadFile(journalPath); err != nil || !bytes.Equal(raw, after) {
		t.Fatal("read-only check changed journal", err)
	}
}

func TestAccountAbsenceDetachedAndSupersededIssuedGrants(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	ctx := t.Context()
	if err := m.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	if err := privatestate.Require(st.Root); err != nil {
		t.Fatal(err)
	}
	registerCompletionFixture(t, st.Root)
	owner := AccountSubject{Email: "detached@example.test"}
	older := AccountSubject{Email: "older@example.test"}
	free := AccountSubject{Email: "free@example.test"}
	j := &Job{ID: "orphan", Email: owner.Email, Operation: "login"}
	beginOAuthResult(j)
	dir, err := store.New(st.Path(j.ID))
	if err != nil {
		t.Fatal(err)
	}
	active := OAuthGrantPath(st.Root, j)
	if err := protocol.WriteSavedOAuthGrant(active, issuedGrantFixture(owner.Email, "")); err != nil {
		t.Fatal(err)
	}
	fallback := dir.Path("oauth-grant-job-1795640000000000000.json")
	if err := protocol.WriteSavedOAuthGrant(fallback, issuedGrantFixture(older.Email, "chatgpt")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"oauth-grant-not-an-operation.json", "oauth-grant-job-bad.json", "oauth-grant-job-0123456789abcdef0123.json.bak",
		".oauth-grant-job-0123456789abcdef0123.json.tmp", "oauth-grant-job-0123456789abcdef012z.json",
	} {
		if err := dir.WriteBytes(ctx, name, []byte("unrelated incomplete document")); err != nil {
			t.Fatal(err)
		}
	}
	input := []AccountSubject{owner, older, free}
	want := map[AccountSubject]AccountAbsenceState{owner: AccountOutputMatch, older: AccountOutputMatch, free: AccountAbsent}
	check := func() {
		t.Helper()
		if got, err := m.AccountAbsence(ctx, input); err != nil || !maps.Equal(got, want) {
			t.Fatalf("issued result states %v, want %v, err %v", got, want, err)
		}
	}
	check()
	if end, err := m.HoldAbsentAccount(ctx, owner); end != nil || !errors.Is(err, ErrAccountQueryBusy) {
		t.Fatal("detached issued result authorized final action", err)
	}
	if err := dir.WriteJSON(ctx, "job-meta.json", jobMetadataFixture(jobMetadata(&Job{ID: j.ID, Email: "another@example.test", Status: StatusImported}))); err != nil {
		t.Fatal(err)
	}
	check()
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	want[owner] = AccountAbsent
	check()
	if err := os.WriteFile(fallback, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := m.AccountAbsence(ctx, input); !errors.Is(err, ErrAccountOutputUnreadable) || len(got) != 0 {
		t.Fatal("malformed issued result used stale ownership", err)
	}
	if err := os.Remove(fallback); err != nil {
		t.Fatal(err)
	}
	want[older] = AccountAbsent
	check()
}

type accountAbsenceBlockingProtector struct {
	credentials.StateProtector
	started chan struct{}
	stop    chan struct{}
}

func (p *accountAbsenceBlockingProtector) OpenContext(ctx context.Context, _ string, _, _ []byte) ([]byte, error) {
	close(p.started)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.stop:
		return nil, errors.New("stop synthetic read")
	}
}

func TestAccountAbsenceEncryptedReaderCancellation(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := m.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	protector, err := credentials.NewMemoryStateProtector()
	if err != nil {
		t.Fatal(err)
	}
	if err := privatestate.Register(st.Root, protector); err != nil {
		t.Fatal(err)
	}
	dir, err := store.New(st.Path("protected"))
	if err != nil {
		t.Fatal(err)
	}
	const email, op = "owner@example.test", "synthetic-op"
	if err := privatestate.WriteJSON(ctx, dir.Path("totp-setup-result.json"), "totp-reset", email, op, map[string]any{"email": email, "operation_id": op}); err != nil {
		t.Fatal(err)
	}
	blocked := &accountAbsenceBlockingProtector{protector, make(chan struct{}), make(chan struct{})}
	if err := privatestate.Register(st.Root, blocked); err != nil {
		t.Fatal(err)
	}
	defer privatestate.Register(st.Root, protector)
	defer close(blocked.stop)
	done := make(chan error, 1)
	go func() {
		_, err := m.AccountAbsence(ctx, []AccountSubject{{Email: "free@example.test"}})
		done <- err
	}()
	select {
	case <-blocked.started:
	case err := <-done:
		t.Fatal("protected evidence not checked", err)
	case <-time.After(2 * time.Second):
		t.Fatal("protected reader did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("wrong cancellation", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("protected reader did not receive parent cancellation")
	}
}

func absentEmails(m *Manager, ctx context.Context, emails []string) (map[string]bool, error) {
	candidates := make([]AccountSubject, len(emails))
	for i, email := range emails {
		candidates[i].Email = email
	}
	got, err := m.AbsentAccounts(ctx, candidates)
	emailsOnly := make(map[string]bool)
	for subject := range got {
		emailsOnly[strings.ToLower(strings.TrimSpace(subject.Email))] = true
	}
	return emailsOnly, err
}

func submitStandaloneJob(m *Manager, spec Spec) (*Job, error) {
	release, err := AcquireCLIAccount(m.rootCtx, filepath.Dir(m.store.Root), spec.Email)
	if err != nil {
		return nil, err
	}
	defer release()
	return m.Submit(spec)
}

func TestAbsentAccountsProtectsHistoryUntilPurge(t *testing.T) {
	m, _, _ := trashManager(t)
	const owner = "kept@example.test"
	const other = "absent@example.test"
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	check := func(want map[string]bool) {
		t.Helper()
		got, err := absentEmails(m, t.Context(), []string{owner, " KEPT@Example.test ", other, other})
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("absence mismatch got %v, want %v, err %v", got, want, err)
		}
	}
	check(map[string]bool{owner: true, other: true})
	for _, id := range []string{"older", "newer"} {
		if _, err := m.Submit(Spec{ID: id, Email: " KEPT@Example.test ", ImportOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	check(map[string]bool{other: true})
	entry := trashOne(t, m, "newer")
	check(map[string]bool{other: true})
	if _, err := m.RestoreTrash(t.Context(), []string{entry.ID}); err != nil {
		t.Fatal(err)
	}
	check(map[string]bool{other: true})
	entry = trashOne(t, m, "older")
	m.SetTrashPurgeHook(func(context.Context, *TrashEntry) error { return errors.New("cleanup pending") })
	if _, err := m.PurgeTrash(t.Context(), []string{entry.ID}); err == nil {
		t.Fatal("expected committed purge to remain pending")
	}
	check(map[string]bool{other: true})
	m.SetTrashPurgeHook(nil)
	if _, err := m.PurgeTrash(t.Context(), []string{entry.ID}); err != nil {
		t.Fatal(err)
	}
	check(map[string]bool{owner: true, other: true})
}

func TestAbsentAccountsReadsUnindexedCLIWithoutImport(t *testing.T) {
	m, st, _ := trashManager(t)
	ctx := t.Context()
	if err := m.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	discoveryFixture(t, st.Root, "legacy", "legacy@example.test", StatusImported, false, false)
	discoveryFixture(t, st.Root, "output", "output@example.test", StatusCompleted, true, false)
	if err := os.Remove(filepath.Join(st.Root, "output", "job-meta.json")); err != nil {
		t.Fatal(err)
	}
	cliStore, err := store.New(filepath.Join(st.Root, "cli-synthetic"))
	if err != nil {
		t.Fatal(err)
	}
	cli := NewManager(ctx, 1, cliStore, nil)
	if _, err = submitStandaloneJob(cli, Spec{ID: "cli-synthetic", Email: "CLI@example.test", Operation: "login"}); err != nil {
		t.Fatal(err)
	}
	discoveryFixture(t, st.Root, "account-quality", "other@example.test", StatusImported, false, false)
	got, err := absentEmails(m, ctx, []string{"cli@example.test", "legacy@example.test", "output@example.test", "other@example.test"})
	if err != nil || !maps.Equal(got, map[string]bool{"other@example.test": true}) || len(m.List()) != 0 {
		t.Fatal("unindexed owner omitted or recovery started", got, err)
	}
}

func TestAbsentAccountsRetainsEveryDirectoryOwnerAfterIndex(t *testing.T) {
	const first, second, other = "archived@example.test", "other@example.test", "free@example.test"
	for _, mode := range []string{"submit", "restore", "replaced CLI"} {
		t.Run(mode, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			ctx := t.Context()
			if err := m.Restore(ctx); err != nil {
				t.Fatal(err)
			}
			const id = "legacy"
			discoveryFixture(t, st.Root, id, first, StatusImported, false, false)
			dir, err := store.New(st.Path(id))
			if err != nil {
				t.Fatal(err)
			}
			check := func(phase string) {
				t.Helper()
				got, err := absentEmails(m, ctx, []string{first, second, other})
				if err != nil || !maps.Equal(got, map[string]bool{other: true}) {
					t.Errorf("%s: more than one owner in a directory, got %v, %v", phase, got, err)
				}
				end, err := m.HoldAbsentAccount(ctx, AccountSubject{Email: second})
				if end != nil {
					end()
				}
				if end != nil || err == nil {
					t.Errorf("%s: hidden owner allowed destructive reservation", phase)
				}
			}
			if mode != "replaced CLI" {
				const doc = `{"type":"sub2api-data","accounts":[{"extra":{"email":"archived@example.test"}},{"extra":{"email":"other@example.test"}}]}`
				if err := dir.WriteBytes(ctx, "sub2api-import-oauth.json", []byte(doc)); err != nil {
					t.Fatal(err)
				}
				check("before indexing")
			}
			if mode == "restore" {
				err = m.Restore(ctx)
			} else {
				_, err = m.Submit(Spec{ID: id, Email: first, ImportOnly: true})
			}
			if err != nil || len(m.List()) != 1 {
				t.Fatal("failed to index primary", err)
			}
			if mode == "replaced CLI" {
				if got, err := absentEmails(m, ctx, []string{second}); err != nil || !got[second] {
					t.Fatal("unexpected pre-existing owner", err)
				}
				const doc = `{"version":2,"jobs":[{"id":"legacy","email":"other@example.test"}],"trash":[]}`
				if err := dir.WriteBytes(ctx, "job-meta.json", []byte(doc)); err != nil {
					t.Fatal(err)
				}
			}
			check("after indexing")
		})
	}
}

func TestAbsentAccountsRechecksIndividualOwnerFiles(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	const id, first = "indexed", "first@example.test"
	if _, err := m.Submit(Spec{ID: id, Email: first, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	dir, err := store.New(st.Path(id))
	if err != nil {
		t.Fatal(err)
	}
	const name = "sub2api-import-oauth.json"
	const before, after = "old@example.test", "new@example.test"
	check := func(want ...string) {
		t.Helper()
		got, err := absentEmails(m, t.Context(), []string{first, before, after})
		if err != nil || len(got) != len(want) {
			t.Fatal("owner projection", got, err)
		}
		for _, k := range want {
			if !got[k] {
				t.Fatal("stale protection", k)
			}
		}
	}
	check(before, after)
	data := []byte(`{"type":"sub2api-data","accounts":[{"extra":{"email":"first@example.test"}},{"extra":{"email":"old@example.test"}}]}`)
	if err := dir.WriteBytes(t.Context(), name, data); err != nil {
		t.Fatal(err)
	}
	check(after)
	cacheKey := ownerFileName{id, name}
	prior := m.directoryOwners[cacheKey]
	check(after)
	if prior != nil && prior != m.directoryOwners[cacheKey] {
		t.Error("stable file projection was not reused")
	}
	path := dir.Path(name)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.ReplaceAll(data, []byte(before), []byte(after)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	check(before)
	if err := dir.WriteBytes(t.Context(), name, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if end, err := m.HoldAbsentAccount(t.Context(), AccountSubject{Email: before}); end != nil || !errors.Is(err, errAccountAbsenceUnconfirmed) {
		t.Fatal("malformed indexed output trusted stale owner list", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(before, after)
	if m.directoryOwners[cacheKey] != nil {
		t.Fatal("removed artifact retained")
	}
}

func TestAbsentAccountsBindsRenamedMemberToWorkspace(t *testing.T) {
	renamed := AccountSubject{Email: " RENAMED@Example.Test ", UserID: "member", Workspace: "workspace"}
	peer, other, old := renamed, renamed, renamed
	peer.UserID = "peer"
	other.Workspace = "elsewhere"
	old.Email, old.UserID = "old@example.test", "someone"
	const name = "sub2api-import-oauth.json"
	for _, row := range []string{
		`{"credentials":{"email":"old@example.test","chatgpt_user_id":"member","chatgpt_account_id":"workspace"}}`,
		`{"extra":{"email":"old@example.test","chatgpt_user_id":"member","account_id":"workspace"}}`,
		`{"credentials":{"chatgpt_user_id":"member"},"extra":{"email":"old@example.test","chatgpt_account_id":"workspace"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			const id = "indexed"
			if _, err := m.Submit(Spec{ID: id, Email: "primary@example.test", ImportOnly: true}); err != nil {
				t.Fatal(err)
			}
			dir, err := store.New(st.Path(id))
			if err != nil {
				t.Fatal(err)
			}
			write := func(body string) {
				t.Helper()
				raw := `{"type":"sub2api-data","accounts":[{"credentials":{"email":"primary@example.test"}},` + body + `]}`
				if err := dir.WriteBytes(t.Context(), name, []byte(raw)); err != nil {
					t.Fatal(err)
				}
			}
			write(row)
			input := []AccountSubject{renamed, peer, other, old, renamed}
			check := func(want map[AccountSubject]bool) {
				t.Helper()
				if got, err := m.AbsentAccounts(t.Context(), input); err != nil || !maps.Equal(got, want) {
					t.Errorf("wrong ownership filter, got %v, want %v, err %v", got, want, err)
				}
			}
			check(map[AccountSubject]bool{peer: true, other: true})
			for _, subject := range []AccountSubject{renamed, peer, other, old} {
				release, err := m.HoldAbsentAccount(t.Context(), subject)
				if release != nil {
					release()
				}
				blocked := subject == old || subject == renamed
				if errors.Is(err, ErrAccountQueryBusy) != blocked || (release == nil) != blocked {
					t.Error("wrong final ownership decision", subject, err)
				}
			}
			write(strings.Replace(row, `"member"`, `"peer"`, 1))
			check(map[AccountSubject]bool{renamed: true, other: true})
			m.SetAccountOperationLease(func(string) (func() error, error) {
				write(row)
				return func() error { return nil }, nil
			})
			if release, err := m.HoldAbsentAccount(t.Context(), renamed); release != nil || !errors.Is(err, ErrAccountQueryBusy) {
				if release != nil {
					release()
				}
				t.Fatal("missed a changed member after acquiring the lease", err)
			}
		})
	}
}

func TestAbsentAccountsRequiresConsistentExplicitMemberFields(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	dir, err := store.New(st.Path("export"))
	if err != nil {
		t.Fatal(err)
	}
	candidate := AccountSubject{Email: "new@example.test", UserID: "member", Workspace: "workspace"}
	for _, tc := range []struct {
		name, fields string
		broken       bool
	}{
		{"generic user is a different identifier", `"user_id":"member","chatgpt_account_id":"workspace"`, false},
		{"workspace only", `"chatgpt_user_id":null,"chatgpt_account_id":"workspace"`, false},
		{"member only", `"chatgpt_user_id":"member","chatgpt_account_id":""`, false},
		{"case sensitive", `"chatgpt_user_id":"MEMBER","chatgpt_account_id":"workspace"`, false},
		{"conflicting workspace", `"chatgpt_user_id":"member","chatgpt_account_id":"workspace","account_id":"different"`, true},
		{"conflicting member", `"chatgpt_user_id":"member","chatgpt_account_id":"workspace"},"extra":{"chatgpt_user_id":"someone"`, true},
		{"invalid type", `"chatgpt_user_id":42,"chatgpt_account_id":"workspace"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"type":"sub2api-data","accounts":[{"credentials":{"email":"old@example.test",` + tc.fields + `}}]}`
			if err := dir.WriteBytes(t.Context(), "sub2api-import-oauth.json", []byte(raw)); err != nil {
				t.Fatal(err)
			}
			got, err := m.AbsentAccounts(t.Context(), []AccountSubject{candidate})
			if (err != nil) != tc.broken || got[candidate] == tc.broken {
				t.Fatalf("matched an incomplete pair or trusted conflicting evidence: %v %v", got, err)
			}
		})
	}
}

func TestCLIAccountAdmissionValidatesTrashAndReleasesFailedAttempt(t *testing.T) {
	m, st, _ := trashManager(t)
	defer m.cancel()
	const email = "owner@example.test"
	for _, doc := range []string{
		`{"email":"owner@example.test"}`,
		`{"jobs":[],"trash":[]}`,
		`{"version":1,"jobs":[],"trash":[]}`,
		`{"version":2,"jobs":[],"trash":null}`,
		`{"version":2,"jobs":null,"trash":[]}`,
		`{"version":2,"jobs":[]}`,
		`{"version":2,"jobs":[],"trash":[],"Trash":[]}`,
		`{"version":2,"jobs":[],"trash":[{}]}`,
		`{"version":3,"jobs":[],"trash":[]}`,
	} {
		if err := st.WriteBytes(t.Context(), "job-meta.json", []byte(doc)); err != nil {
			t.Fatal(err)
		}
		if end, err := AcquireCLIAccount(t.Context(), st.Root, email); end != nil || !errors.Is(err, ErrAdmissionPersistence) {
			t.Fatal("malformed metadata permitted admission", err)
		}
	}
	if err := st.WriteBytes(t.Context(), "job-meta.json", []byte(`{"version":2,"jobs":[],"trash":[]}`)); err != nil {
		t.Fatal(err)
	}
	release, err := m.HoldAbsentAccount(t.Context(), AccountSubject{Email: email})
	if err != nil {
		t.Fatal("failed CLI admission leaked ownership", err)
	}
	release()
	active, err := AcquireCLIAccount(t.Context(), st.Root, email)
	if err != nil {
		t.Fatal(err)
	}
	defer active()
	if end, err := m.HoldAbsentAccount(t.Context(), AccountSubject{Email: email}); end != nil || !errors.Is(err, ErrAccountQueryBusy) {
		t.Fatal("same-root CLI was not isolated", err)
	}
}

func TestAccountDirectoryOwnershipStandaloneCLIAggregate(t *testing.T) {
	const id, owner = "cli-owned", "archived@example.test"
	for _, mode := range []string{"sync", "restore", "wrong owner", "wrong id", "second job", "nested trash", "top-level owner"} {
		t.Run(mode, func(t *testing.T) {
			m, st, _ := trashManager(t)
			defer m.cancel()
			ctx := t.Context()
			finish, err := AcquireCLIAccount(ctx, st.Root, owner)
			if err != nil {
				t.Fatal(err)
			}
			defer finish()
			dir, err := store.New(st.Path(id))
			if err != nil {
				t.Fatal(err)
			}
			cli := NewManager(ctx, 1, dir, nil)
			defer cli.cancel()
			cli.SetRunner(func(ctx context.Context, _ *Job, _ func(JobEvent)) error {
				const output = `{"type":"sub2api-data","accounts":[{"extra":{"email":"archived@example.test"}}]}`
				return dir.WriteBytes(ctx, "sub2api-import-oauth.json", []byte(output))
			})
			if _, err = cli.Submit(Spec{ID: id, Email: owner, Operation: "login"}); err != nil {
				t.Fatal(err)
			}
			cli.Start()
			waitForStatus(t, cli, id, StatusCompleted)
			if err := cli.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if err := finish(); err != nil {
				t.Fatal(err)
			}
			if mode == "restore" {
				err = m.Restore(ctx)
			} else {
				err = m.SyncOutputs(ctx, true)
			}
			if err != nil || len(m.List()) != 1 {
				t.Fatal("missing CLI result", err)
			}
			entry := trashOne(t, m, id)
			ids := []string{entry.ID}
			if mode != "sync" && mode != "restore" {
				job := `{"id":"cli-owned","email":"archived@example.test"}`
				top, trash := "", ""
				switch mode {
				case "wrong owner":
					job = `{"id":"cli-owned","email":"different@example.test"}`
				case "wrong id":
					job = `{"id":"other","email":"archived@example.test"}`
				case "second job":
					job += `,{"id":"other","email":"archived@example.test"}`
				case "nested trash":
					trash = `{"id":"retained","state":"trashed","deletedAt":"2026-11-01T00:00:00Z","email":"different@example.test","jobs":[{"id":"other","email":"different@example.test"}]}`
				case "top-level owner":
					top = `"email":"different@example.test",`
				}
				doc := `{` + top + `"version":2,"jobs":[` + job + `],"trash":[` + trash + `]}`
				if err := dir.WriteBytes(ctx, "job-meta.json", []byte(doc)); err != nil {
					t.Fatal(err)
				}
				if n, err := m.RestoreTrash(ctx, ids); n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Errorf("ambiguous restore = %d %v", n, err)
				}
				if n, err := m.PurgeTrash(ctx, ids); n != 0 || !errors.Is(err, ErrTrashConflict) {
					t.Errorf("ambiguous purge = %d %v", n, err)
				}
				if raw, err := os.ReadFile(dir.Path("job-meta.json")); err != nil || string(raw) != doc {
					t.Fatal("ambiguous record changed", err)
				}
				return
			}
			if n, err := m.RestoreTrash(ctx, ids); n != 1 || err != nil || m.QueuePosition(id) != 0 || m.ActiveAccountOperation(id) {
				t.Errorf("restore = %d, %v", n, err)
			} else {
				entry = trashOne(t, m, id)
			}
			if n, err := m.PurgeTrash(ctx, []string{entry.ID}); n != 1 || err != nil {
				t.Fatalf("purge = %d, %v", n, err)
			}
			if _, err := os.Stat(dir.Root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("purged CLI directory survived")
			}
		})
	}
}

func TestAbsentAccountsFailsClosedAndRecovers(t *testing.T) {
	const email = "absent@example.test"
	for _, scenario := range []string{"aggregate missing", "aggregate null", "aggregate empty", "aggregate unsupported", "aggregate incomplete", "aggregate duplicate", "malformed CLI", "contradictory CLI", "damaged output", "incomplete discovery", "unconfirmed discovery", "restore", "failed write", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			m, st, _ := trashManager(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := m.Restore(ctx); err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(st.Path("job-meta.json"))
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "aggregate missing":
				err = os.Remove(st.Path("job-meta.json"))
			case "aggregate null":
				err = st.WriteBytes(ctx, "job-meta.json", []byte(`{"version":2,"jobs":null,"trash":[]}`))
			case "aggregate empty":
				err = st.WriteBytes(ctx, "job-meta.json", nil)
			case "aggregate unsupported":
				err = st.WriteBytes(ctx, "job-meta.json", []byte(`{"version":3,"jobs":[],"trash":[]}`))
			case "aggregate incomplete":
				err = st.WriteBytes(ctx, "job-meta.json", []byte(`{"version":2,"jobs":[]}`))
			case "aggregate duplicate":
				err = st.WriteBytes(ctx, "job-meta.json", []byte(`{"version":2,"jobs":[],"Jobs":[],"trash":[]}`))
			case "malformed CLI", "contradictory CLI", "damaged output":
				dir, e := store.New(filepath.Join(st.Root, "cli-broken"))
				if e != nil {
					t.Fatal(e)
				}
				name := "job-meta.json"
				if scenario == "damaged output" {
					name = "sub2api-import-oauth.json"
				}
				data := []byte("{")
				if scenario == "contradictory CLI" {
					data = []byte(`{"version":2,"jobs":[],"trash":[],"email":"absent@example.test"}`)
				}
				err = dir.WriteBytes(ctx, name, data)
			case "incomplete discovery":
				m.outputSyncIncomplete = true
			case "unconfirmed discovery":
				m.discoveryUnconfirmed = true
			case "restore":
				m.restorePending = true
			case "failed write":
				m.lastPersistError = store.ErrDurabilityUncertain
			case "cancel":
				cancel()
			}
			if err != nil {
				t.Fatal(err)
			}
			if got, err := absentEmails(m, ctx, []string{email}); err == nil || len(got) != 0 {
				t.Error("incomplete authority reported absence", got, err)
			} else if errors.Is(err, ErrAccountMetadataUnreadable) != strings.HasPrefix(scenario, "aggregate ") {
				t.Error("wrong aggregate failure class", err)
			}
			m.outputSyncIncomplete, m.discoveryUnconfirmed, m.restorePending, m.lastPersistError = false, false, false, nil
			if err := os.RemoveAll(st.Path("cli-broken")); err != nil {
				t.Fatal(err)
			}
			if err := st.WriteBytes(t.Context(), "job-meta.json", original); err != nil {
				t.Fatal(err)
			}
			if got, err := absentEmails(m, t.Context(), []string{email}); err != nil || !got[email] {
				t.Error("absence did not recover", err)
			}
		})
	}
}

func TestHoldAbsentAccountFencesPublicationAndRechecks(t *testing.T) {
	const email = "owner@example.test"
	for _, mode := range []string{"submit", "unique", "cli"} {
		t.Run(mode, func(t *testing.T) {
			m, st, _ := trashManager(t)
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			writer := m
			if mode == "cli" {
				cli, err := store.New(filepath.Join(st.Root, "cli-publication"))
				if err != nil {
					t.Fatal(err)
				}
				writer = NewManager(t.Context(), 1, cli, nil)
			}
			submit := func() error {
				spec := Spec{ID: "cli-publication", Email: " OWNER@Example.Test ", ImportOnly: true}
				if mode == "unique" {
					_, _, err := writer.SubmitUniqueEmail(spec)
					return err
				}
				if mode == "cli" {
					spec.Operation, spec.ImportOnly = "login", false
					_, err := submitStandaloneJob(writer, spec)
					return err
				}
				_, err := writer.Submit(spec)
				return err
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			release, err := m.HoldAbsentAccount(ctx, AccountSubject{Email: email})
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			cancel()
			if err := submit(); err == nil {
				t.Fatal("same-email creation overlapped destructive operation")
			}
			if _, err := m.Submit(Spec{ID: "unrelated", Email: "unrelated@example.test", ImportOnly: true}); err != nil {
				t.Fatal("unrelated admission blocked", err)
			}
			if got, err := absentEmails(m, t.Context(), []string{email, "available@example.test"}); err != nil || !maps.Equal(got, map[string]bool{"available@example.test": true}) {
				t.Fatal("active reservation did not isolate owner", got, err)
			}
			if end, err := m.HoldAbsentAccount(t.Context(), AccountSubject{Email: email}); end != nil || !errors.Is(err, ErrAccountQueryBusy) {
				t.Fatal("same-email duplicate hold")
			}
			release()
			release()
			if err := submit(); err != nil {
				t.Fatal("release left owner blocked", err)
			}
			if end, err := m.HoldAbsentAccount(t.Context(), AccountSubject{Email: email}); end != nil || !errors.Is(err, ErrAccountQueryBusy) {
				t.Fatal("prior absence outlived new publication")
			}
		})
	}
}

func TestHoldAbsentAccountFailsClosedAcrossLockAcquisition(t *testing.T) {
	const email = "owner@example.test"
	for _, mode := range []string{"busy", "missing", "cancel", "published", "paused"} {
		t.Run(mode, func(t *testing.T) {
			m, st, _ := trashManager(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if err := m.Restore(ctx); err != nil {
				t.Fatal(err)
			}
			released := 0
			m.SetAccountOperationLease(func(key string) (func() error, error) {
				if key != email {
					t.Fatal("wrong reservation key")
				}
				switch mode {
				case "busy":
					return nil, accountlock.ErrBusy
				case "missing":
					return nil, nil
				case "cancel":
					cancel()
				case "paused":
					m.SetAdmissionPaused(true)
				case "published":
					discoveryFixture(t, st.Root, "published", email, StatusImported, false, false)
				}
				return func() error { released++; return nil }, nil
			})
			end, err := m.HoldAbsentAccount(ctx, AccountSubject{Email: " OWNER@Example.Test "})
			if err == nil || end != nil || !m.ActivitySnapshot().Drained || (mode != "busy" && mode != "missing") != (released == 1) {
				t.Fatal("incomplete hold was granted or leaked", err, released)
			}
			if errors.Is(err, ErrAccountQueryBusy) != (mode == "busy" || mode == "published") {
				t.Fatal("could not distinguish object ownership from a global failure", err)
			}
		})
	}
}

func TestAbsentAccountsChecksLiveAndDurableOwners(t *testing.T) {
	m, st, _ := trashManager(t)
	const owner, free = "recorded@example.test", "free@example.test"
	if _, err := m.Submit(Spec{ID: "recorded", Email: owner, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		got, err := absentEmails(m, t.Context(), []string{owner, free, " "})
		if err != nil || !maps.Equal(got, map[string]bool{free: true}) {
			t.Fatal("stale view claimed account was absent", got, err)
		}
	}
	check()
	m.mu.Lock()
	current := m.jobs
	m.jobs = map[string]*Job{}
	m.mu.Unlock()
	check()
	m.mu.Lock()
	m.jobs = current
	m.mu.Unlock()
	if err := st.WriteBytes(t.Context(), "job-meta.json", []byte(`{"version":2,"jobs":[],"trash":[]}`)); err != nil {
		t.Fatal(err)
	}
	check()
	if err := st.WriteBytes(t.Context(), "job-meta.json", []byte(`{"version":2,"jobs":[{"id":"other","email":"free@example.test"}],"trash":[]}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := absentEmails(m, t.Context(), []string{owner, free}); err != nil || len(got) != 0 {
		t.Fatal("new durable generation was not rechecked", got, err)
	}
}

func TestAbsentAccountsRejectsStaleProjectionAfterInPlaceRewrite(t *testing.T) {
	m, st, _ := trashManager(t)
	const old, next = "before@example.test", "second@example.test"
	if _, err := m.Submit(Spec{ID: "recorded", Email: old, ImportOnly: true}); err != nil {
		t.Fatal(err)
	}
	emails := []string{old, next}
	if got, err := absentEmails(m, t.Context(), emails); err != nil || !maps.Equal(got, map[string]bool{next: true}) {
		t.Fatal("unexpected initial ownership", got, err)
	}
	path := st.Path("job-meta.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.ReplaceAll(data, []byte(old), []byte(next))
	if bytes.Equal(data, changed) || len(data) != len(changed) {
		t.Fatal("expected an equal-length replacement")
	}
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	// The live job still owns old, and a durable record now owns next.
	if got, err := absentEmails(m, t.Context(), emails); err != nil || len(got) != 0 {
		t.Fatal("same-size edit hid a durable owner", got, err)
	}
}

func TestHoldAbsentAccountReservationOwnership(t *testing.T) {
	m, _, _ := trashManager(t)
	ctx := t.Context()
	if err := m.Restore(ctx); err != nil {
		t.Fatal(err)
	}
	const email, origin = "hold@example.test", "https://absent.synthetic.invalid"
	m.SetAccountOperationLease(func(key string) (func() error, error) {
		return accountlock.Acquire(origin, key)
	})
	stop := holdAccountQueryProcessLock(t, origin, email)
	if end, err := m.HoldAbsentAccount(ctx, AccountSubject{Email: email}); end != nil || err == nil || !m.ActivitySnapshot().Drained {
		t.Fatal("ignored peer operation or leaked hold", err)
	}
	stop()
	query := emailObservationLease(t, m, ctx, email)
	if end, err := m.HoldAbsentAccount(ctx, AccountSubject{Email: email}); end != nil || err == nil || !query.Valid() {
		t.Fatal("overlapped or canceled credential query")
	}
	query.Release()
	end, err := m.HoldAbsentAccount(ctx, AccountSubject{Email: email})
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	assertAccountQueryProcessLock(t, origin, email, "busy")
	if m.ActivitySnapshot().Drained || m.Restore(ctx) == nil {
		t.Fatal("active reservation was not respected by recovery")
	}
	if lease, err := m.ReserveEmailObservation(ctx, email); lease != nil || err == nil {
		t.Fatal("credential observation borrowed destructive ownership")
	}
	end()
	assertAccountQueryProcessLock(t, origin, email, "acquired")
	if !m.ActivitySnapshot().Drained || m.Restore(ctx) != nil {
		t.Fatal("released reservation blocked recovery")
	}
}
