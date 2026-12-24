package accountquality

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/store"
)

func TestQualitySettingsExplicitRecoveryUsesValidatedGeneration(t *testing.T) {
	for _, tc := range []struct {
		name            string
		first, replaced bool
	}{
		{"new policy", true, false}, {"existing policy", false, false}, {"after rename", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			provider := fixtureProvider(&fixture{})
			s, err := New(root, provider)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.first {
				enable(t, s, nil)
			}
			path := filepath.Join(root, directoryName, settingsName)
			policy, err := s.Settings()
			if err != nil {
				t.Fatal(err)
			}
			prior := policy
			policy.CooldownSeconds, policy.TimeoutSeconds = 0, 93
			write := s.persist
			writes := 0
			expectedErr := ErrPersistence
			if tc.replaced {
				expectedErr = ErrPersistenceUncertain
			}
			s.persist = func(ctx context.Context, name string, value any) error {
				writes++
				if tc.replaced {
					if err := write(ctx, name, value); err != nil {
						return err
					}
					return store.ErrDurabilityUncertain
				}
				return errors.New("synthetic failure")
			}
			if _, err = s.Update(t.Context(), policy); !errors.Is(err, expectedErr) {
				t.Fatal(err)
			}
			want := prior
			if tc.replaced {
				want = policy
				want.Revision++
			}
			assertReadable := func() {
				t.Helper()
				view, err := s.Settings()
				if !errors.Is(err, expectedErr) || view.PersistenceWarning == "" || writes != 1 || s.Status().SettingsAvailable {
					t.Fatalf("repair state lost or unblocked work: %v, writes=%d", err, writes)
				}
				view.PersistenceWarning = ""
				if view != want {
					t.Fatal("wrong generation offered to editor")
				}
			}
			assertReadable()
			if !tc.first {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Settings(); !errors.Is(err, ErrSettingsUnavailable) {
					t.Fatal("corrupt file advertised as repairable", err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
				assertReadable()
			}
			s.persist = write
			policy.Revision = want.Revision
			confirmed, err := s.Update(t.Context(), policy)
			if err != nil || confirmed.Revision != want.Revision+1 || !s.Status().SettingsAvailable {
				t.Fatal("explicit repair failed", err)
			}
			restarted, err := New(root, provider)
			if err != nil {
				t.Fatal(err)
			}
			got, err := restarted.Settings()
			if err != nil || got != confirmed {
				t.Fatal("confirmed repair disagrees after restart", err)
			}
		})
	}
}

func TestQualitySettingsInvalidFileCannotBeOverwrittenByStaleEditor(t *testing.T) {
	s, _, root := newFixture(t)
	prior, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, directoryName, settingsName)
	invalid := []byte(`{"enabled":false}`)
	if err := os.WriteFile(path, invalid, 0600); err != nil {
		t.Fatal(err)
	}
	prior.BeforeUpload = false
	if _, err := s.Update(t.Context(), prior); !errors.Is(err, ErrSettingsUnavailable) {
		t.Fatalf("incomplete authority overwritten: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, invalid) || s.Status().SettingsAvailable {
		t.Fatal("unreadable file replaced or upload unblocked")
	}
}

func TestQualitySettingsMismatchedReadbackCannotReportSuccess(t *testing.T) {
	s, _, _ := newFixture(t)
	p, err := s.Settings()
	if err != nil {
		t.Fatal(err)
	}
	write := s.persist
	s.persist = func(ctx context.Context, name string, value any) error {
		got := value.(Settings)
		got.BlockFailed = !got.BlockFailed
		return write(ctx, name, got)
	}
	if _, err := s.Update(t.Context(), p); !errors.Is(err, ErrPersistenceUncertain) || s.Status().SettingsAvailable {
		t.Fatal("different on-disk policy was reported as committed", err)
	}
	if _, err := s.Settings(); !errors.Is(err, ErrSettingsUnavailable) {
		t.Fatal("contradictory readback offered for use", err)
	}
}
