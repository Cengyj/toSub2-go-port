package accountinsight

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func TestInsightSettingsStartupRequiresCompletePolicy(t *testing.T) {
	const base = `{"schemaVersion":1,"revision":4,"enabled":true,"intervalMinutes":9,`
	for _, tc := range []struct {
		name, end string
		valid     bool
	}{
		{"old-null-list", `"automatic":false,"includeResetCredits":false,"excludedAccountIds":null}`, false},
		{"old-absent-list", `"automatic":false,"includeResetCredits":false}`, false},
		{"current", `"automatic":false,"includeResetCredits":false,"excludedAccountIds":[]}`, true},
		{"missing-credits", `"automatic":false,"excludedAccountIds":[]}`, false},
		{"null-automatic", `"automatic":null,"includeResetCredits":false,"excludedAccountIds":[]}`, false},
		{"duplicate-switch", `"enabled":true,"automatic":false,"includeResetCredits":false,"excludedAccountIds":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			disk, err := store.New(filepath.Join(root, "account-insights"))
			if err != nil {
				t.Fatal(err)
			}
			before := []byte(base + tc.end)
			if err := disk.WriteBytes(t.Context(), "settings.json", before); err != nil {
				t.Fatal(err)
			}
			s, err := New(root, (&fixture{}).provider())
			if err != nil {
				t.Fatal(err)
			}
			if after, err := os.ReadFile(disk.Path("settings.json")); err != nil || !bytes.Equal(before, after) {
				t.Fatal("startup rewrote a persisted policy", err)
			}
			got := s.Settings()
			if got.Enabled != tc.valid || (got.PersistenceWarning == "") != tc.valid || got.ExcludedAccountIDs == nil || len(got.ExcludedAccountIDs) != 0 {
				t.Fatal("wrong activation, recovery warning or exclusion-list projection")
			}
			if tc.valid && (got.Revision != 4 || got.Automatic || got.IncludeResetCredits || got.IntervalMinutes != 9) {
				t.Fatal("the current policy lost an explicit setting")
			}
			got.Enabled = true
			if fixed, err := s.Update(t.Context(), got); err != nil || !fixed.Enabled || fixed.PersistenceWarning != "" {
				t.Fatal("explicit save could not restore a complete policy", err)
			}
		})
	}
}

func TestInsightSettingsUnverifiedSaveCancelsButWaitsForRunningQuery(t *testing.T) {
	s, f := newFixture(t)
	entered, cancelled, release := make(chan struct{}), make(chan error, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	base := f.query
	f.query = func(ctx context.Context) protocol.InsightResult {
		close(entered)
		<-ctx.Done()
		cancelled <- ctx.Err()
		<-release
		return base(ctx)
	}
	enable(t, s, false)
	write := s.persist
	s.persist = func(ctx context.Context, name string, value any) error {
		if name == "settings.json" {
			return nil
		}
		return write(ctx, name, value)
	}
	if r, err := s.Refresh([]string{"synthetic"}); err != nil || len(r.Accepted) != 1 {
		t.Fatal("manual query could not start", err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("query never entered")
	}
	next := s.Settings()
	next.Automatic = true
	got, err := s.Update(t.Context(), next)
	if !errors.Is(err, ErrPersistenceUncertain) || got.Enabled || got.Revision != 2 {
		t.Fatal("an old, readable policy was mistaken for a new save", err)
	}
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("transport was not cancelled by the settings change", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("running query was not interrupted")
	}
	if queued, active := s.Activity(); queued != 0 || active != 1 {
		t.Fatal("cancelled transport reported drained before cleanup")
	}
	if _, err := s.Refresh([]string{"synthetic"}); !errors.Is(err, ErrDisabled) {
		t.Fatal("an unconfirmed policy allowed manual admission", err)
	}
	unblock()
	late := waitResult(t, s, "cancelled")
	if late.Persisted || late.Usage != nil || f.calls.Load() != 1 {
		t.Fatal("a late observation was published or a second query was admitted")
	}
}

func TestInsightSettingsWriteMustMatchVisiblePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"not-written", "", nil},
		{"schema", "schemaVersion", 2},
		{"previous-version", "revision", 0},
		{"later-version", "revision", 7},
		{"opposite-switch", "enabled", false},
		{"automatic", "automatic", true},
		{"minutes", "intervalMinutes", 7},
		{"credits", "includeResetCredits", true},
		{"wrong-exclusions", "excludedAccountIds", []string{"other"}},
		{"null-exclusions", "excludedAccountIds", nil},
		{"missing-exclusions", "excludedAccountIds", "omit"},
		{"missing-false", "automatic", "omit"},
		{"null-false", "includeResetCredits", nil},
		{"case-alias", "Automatic", false},
		{"warning", "persistenceWarning", "synthetic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Account{ID: "one", Revision: "synthetic", CanQuery: true}
			s := newRefreshAllQueueFixture(t, []Account{a})
			if receipt, err := s.RefreshAll(); err != nil || len(receipt.Accepted) != 1 {
				t.Fatal("fixture did not queue the previously authorized query", err)
			}
			write, writes := s.persist, 0
			s.persist = func(ctx context.Context, name string, _ any) error {
				writes++
				if tc.key == "" {
					return nil
				}
				doc := map[string]any{"schemaVersion": 1, "revision": 1, "enabled": true, "automatic": false,
					"intervalMinutes": 15, "includeResetCredits": false, "excludedAccountIds": []string{}}
				if tc.value == "omit" {
					delete(doc, tc.key)
				} else {
					doc[tc.key] = tc.value
				}
				return write(ctx, name, doc)
			}
			requested := DefaultSettings()
			requested.Enabled, requested.Automatic = true, false
			got, err := s.Update(t.Context(), requested)
			wantRevision := uint64(1)
			if tc.name == "later-version" {
				wantRevision = 7
			}
			if !errors.Is(err, ErrPersistenceUncertain) || got.Enabled || got.PersistenceWarning == "" || got.Revision != wantRevision || writes != 1 {
				t.Fatalf("wrong readback confirmed or version lost: enabled=%v version=%d writes=%d err=%v", got.Enabled, got.Revision, writes, err)
			}
			if q, active := s.Activity(); q != 0 || active != 0 || len(s.flights) != 0 {
				t.Fatal("a queued query outlived the unconfirmed configuration")
			}
			if _, err := s.RefreshAll(); !errors.Is(err, ErrDisabled) {
				t.Fatal("manual query admitted after a contradictory save", err)
			}
			s.dispatch()
			if _, err := s.Update(t.Context(), requested); !errors.Is(err, ErrConflict) || writes != 1 {
				t.Fatal("a stale editor replayed the write", err)
			}
			s.persist = write
			requested.Revision = wantRevision
			repaired, err := s.Update(t.Context(), requested)
			if err != nil || !repaired.Enabled || repaired.Automatic || repaired.Revision != wantRevision+1 || repaired.PersistenceWarning != "" {
				t.Fatal("explicit repair did not restore the submitted policy", err)
			}
			restarted, err := New(filepath.Dir(s.disk.Root), s.provider)
			if err != nil {
				t.Fatal(err)
			}
			if v := restarted.Settings(); v.Revision != wantRevision+1 || !v.Enabled || v.Automatic || v.IncludeResetCredits || v.IntervalMinutes != 15 || len(v.ExcludedAccountIDs) != 0 || v.PersistenceWarning != "" {
				t.Fatal("confirmed repair disagreed after restart")
			}
		})
	}
}

func TestInsightSettingsReadbackDetachesExclusionsAndChecksEveryID(t *testing.T) {
	s := newRefreshAllQueueFixture(t, nil)
	write := s.persist
	s.persist = func(ctx context.Context, name string, value any) error {
		changed := value.(Settings)
		changed.ExcludedAccountIDs[0] = "different"
		return write(ctx, name, changed)
	}
	c := DefaultSettings()
	c.Enabled = true
	c.ExcludedAccountIDs = []string{"z", "a", "z"}
	got, err := s.Update(t.Context(), c)
	if !errors.Is(err, ErrPersistenceUncertain) || got.Enabled || !slices.Equal(c.ExcludedAccountIDs, []string{"z", "a", "z"}) {
		t.Fatal("mutating the persisted array changed the expected settings or caller input", err)
	}
	s.persist = write
	c.Revision = got.Revision
	saved, err := s.Update(t.Context(), c)
	if err != nil || !saved.Enabled || !slices.Equal(saved.ExcludedAccountIDs, []string{"a", "z"}) {
		t.Fatal("healthy canonical exclusion list was rejected", err)
	}
}

func TestInsightSettingsRepairDoesNotOverwriteNewerPolicy(t *testing.T) {
	s := newRefreshAllQueueFixture(t, nil)
	write := s.persist
	s.persist = func(context.Context, string, any) error { return store.ErrDurabilityUncertain }
	pending, err := s.Update(t.Context(), DefaultSettings())
	if !errors.Is(err, ErrPersistenceUncertain) || pending.Revision != 1 {
		t.Fatal("fixture did not enter recovery", err)
	}
	s.persist = write
	peer := DefaultSettings()
	peer.Enabled, peer.Revision, peer.IntervalMinutes = true, 4, 9
	peer.ExcludedAccountIDs = []string{"other"}
	if err := write(t.Context(), "settings.json", peer); err != nil {
		t.Fatal(err)
	}
	path := s.disk.Path("settings.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Update(t.Context(), pending)
	if !errors.Is(err, ErrConflict) || got.Enabled || got.Revision != 4 || got.PersistenceWarning == "" || got.IntervalMinutes != 9 || !slices.Equal(got.ExcludedAccountIDs, peer.ExcludedAccountIDs) {
		t.Fatal("recovery overwrote or silently activated a later policy", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatal("stale repair changed a newer policy")
	}
	got.Enabled = true
	saved, err := s.Update(t.Context(), got)
	if err != nil || saved.Revision != 5 || !saved.Enabled || saved.PersistenceWarning != "" || saved.IntervalMinutes != 9 {
		t.Fatal("current revision could not be explicitly repaired", err)
	}
}
