package accountquality

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/store"
)

func TestExplicitProbeIndependentOfUploadSwitches(t *testing.T) {
	for _, tc := range []struct {
		name            string
		enabled, before bool
		checks          int
	}{
		{"off", false, false, 0}, {"before-only", false, true, 0},
		{"enabled-only", true, false, 0}, {"both", true, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, root := newFixture(t)
			enable(t, s, func(p *Settings) { p.Enabled, p.BeforeUpload, p.CooldownSeconds = tc.enabled, tc.before, 60 })
			f.mu.Lock()
			f.accounts = append(f.accounts, Account{ID: "upload", Key: "upload-account", Revision: "r1", CanCheck: true})
			f.mu.Unlock()
			saved, err := ReadSettings(root)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			probe := upload("other-grant", func(ctx context.Context, o modelprobe.Options) (modelprobe.Result, error) {
				calls++
				return good(ctx, o)
			})
			gate, err := s.CheckForUpload(t.Context(), "upload", probe)
			if err != nil || !gate.Allowed || gate.Checked != (tc.checks == 1) || calls != tc.checks {
				t.Fatal("wrong account upload gate", gate, calls, err)
			}
			events := 0
			guard, err := s.CheckInventoryUpload(t.Context(), probe, func(string) error { events++; return nil })
			if err != nil || guard == nil || guard() != nil || events != 2*tc.checks || calls != 2*tc.checks {
				t.Fatal("wrong credential upload gate", calls, events, err)
			}
			rows, _ := s.Snapshots([]string{"a"})
			if !rows["a"].CanCheck || rows["a"].State != "eligible" || rows["a"].UnavailableReason != "" || s.Status().Enabled != tc.enabled {
				t.Fatal("manual eligibility followed automatic switch", rows["a"])
			}
			receipt, err := s.Refresh(t.Context(), []string{"a"}, false)
			if err != nil || !slices.Equal(receipt.Accepted, []string{"a"}) {
				t.Fatal("explicit selection failed", receipt, err)
			}
			idle(t, s)
			rows, _ = s.Snapshots([]string{"a"})
			row := rows["a"]
			if row.LastAttempt.Source != "manual" || row.LastAttempt.Status != "success" || row.LastResult == nil || row.LastResult.Model != "synthetic-model" || row.LastResult.Score != 1 || !row.Persisted || row.Stale || row.CanCheck || row.State != "coolingDown" || row.NextAllowedAt == nil {
				t.Fatal("missing result or cooldown", row)
			}
			again, err := s.RefreshWithOptions(t.Context(), []string{"a"}, false, &RunOptions{"different", "max"})
			if err != nil || len(again.Skipped) != 1 || again.Skipped[0].Reason != "检测仍在冷却" || f.calls.Load() != 1 {
				t.Fatal("changed model bypassed cooldown", again, err)
			}
			if got, err := ReadSettings(root); err != nil || got != saved {
				t.Fatal("manual observation changed policy", err)
			}
			s.now = func() time.Time { return *row.NextAllowedAt }
			if after, err := s.Refresh(t.Context(), []string{"a"}, false); err != nil || !slices.Equal(after.Accepted, []string{"a"}) {
				t.Fatal("cooldown did not end at its exact deadline", after, err)
			}
			idle(t, s)
			if f.calls.Load() != 2 {
				t.Fatal("cooldown expiry did not resume exactly once")
			}
		})
	}
}

func TestExplicitProbeWithEmptyDefaultAndFrozenSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ids     []string
		all     bool
		want    []string
		skipped []Skip
	}{
		{"single", []string{"a"}, false, []string{"a"}, nil},
		{"batch", []string{"b", "a", "b", "unsupported"}, false, []string{"b", "a"}, []Skip{{"unsupported", "unsupported"}}},
		{"all", nil, true, []string{"a", "b"}, []Skip{{"unsupported", "unsupported"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := newFixture(t)
			enable(t, s, func(p *Settings) { p.Enabled, p.Model = false, "" })
			f.mu.Lock()
			f.accounts = append(f.accounts, Account{ID: "b", Key: "b", Revision: "r1", CanCheck: true}, Account{ID: "unsupported", Key: "other", Revision: "r1", Reason: "unsupported"})
			f.mu.Unlock()
			for _, options := range []*RunOptions{nil, {Model: "", ReasoningEffort: "high"}, {Model: "selected", ReasoningEffort: "bad"}} {
				r, err := s.RefreshWithOptions(t.Context(), tc.ids, tc.all, options)
				var invalid *modelprobe.Error
				if !errors.As(err, &invalid) || invalid.Code != "invalid_options" || r.CheckID != "" || len(r.Accepted) > 0 || f.calls.Load() != 0 {
					t.Fatal("invalid selection was not rejected before admission", r, err)
				}
			}
			if _, err := s.RefreshWithAuthorizations(t.Context(), []string{"a"}, false, &RunOptions{"selected", "low"}, map[string]string{"a": "old"}); !errors.Is(err, ErrSuperseded) {
				t.Fatal("stale authorization admitted", err)
			}
			rows, _ := s.Snapshots([]string{"a", "unsupported"})
			if !rows["a"].CanCheck || rows["unsupported"].CanCheck || rows["unsupported"].UnavailableReason != "unsupported" {
				t.Fatal("cannot select model or bypassed authorization", rows)
			}
			selected := &RunOptions{"selected", "low"}
			r, err := s.RefreshWithOptions(t.Context(), tc.ids, tc.all, selected)
			selected.Model = "changed"
			if err != nil || !slices.Equal(r.Accepted, tc.want) || !slices.Equal(r.Skipped, tc.skipped) {
				t.Fatal("wrong selected scope", r, err)
			}
			idle(t, s)
			rows, _ = s.Snapshots(tc.want)
			for _, id := range tc.want {
				row := rows[id]
				if row.LastResult == nil || row.LastResult.Model != "selected" || row.StaleReason != "options_changed" || len(row.ProbeHistory) != 1 || !row.Persisted {
					t.Fatal("one-off result hidden or inherited by default policy", id, row)
				}
			}
			if f.calls.Load() != int32(len(tc.want)) || s.Status().Enabled {
				t.Fatal("duplicated probe or enabled automatic checks")
			}
		})
	}
}

func TestExplicitProbeDisabledStillRequiresConfirmedSettings(t *testing.T) {
	s, f, root := newFixture(t)
	enable(t, s, func(p *Settings) { p.Enabled = false })
	write := s.persist
	s.persist = func(ctx context.Context, name string, v any) error {
		if err := write(ctx, name, v); err != nil {
			return err
		}
		return store.ErrDurabilityUncertain
	}
	p, _ := s.Settings()
	p.TimeoutSeconds++
	p, err := s.Update(t.Context(), p)
	if !errors.Is(err, ErrPersistenceUncertain) {
		t.Fatal(err)
	}
	s.persist = write
	check := func(want error, calls int32) {
		t.Helper()
		if got, err := s.RefreshWithOptions(t.Context(), nil, true, &RunOptions{"one-off", "high"}); !errors.Is(err, want) || len(got.Accepted) > 0 || f.calls.Load() != calls {
			t.Fatal(got, err)
		}
		rows, _ := s.Snapshots([]string{"a"})
		if rows["a"].CanCheck || s.Status().SettingsAvailable {
			t.Fatal("unconfirmed policy appeared usable")
		}
	}
	check(ErrPersistenceUncertain, 0)
	if _, err := s.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Refresh(t.Context(), nil, true); err != nil || !slices.Equal(got.Accepted, []string{"a"}) {
		t.Fatal("confirmed repair did not restore explicit probes", got, err)
	}
	idle(t, s)
	if f.calls.Load() != 1 {
		t.Fatal("confirmed repair replayed an earlier rejection")
	}
	if err := os.WriteFile(filepath.Join(root, directoryName, settingsName), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	check(ErrSettingsUnavailable, 1)
}
