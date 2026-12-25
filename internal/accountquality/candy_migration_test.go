package accountquality

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"tosub2-go-port/internal/modelprobe"
)

func writeCandyPolicy(t *testing.T, minimum int) (string, Settings, []byte) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, directoryName)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	policy := Settings{SchemaVersion: 1, Revision: 17, Enabled: true, BeforeUpload: true, BlockDegraded: true, BlockFailed: false,
		Model: "synthetic-policy-model", ReasoningEffort: "low", MinimumScore: minimum, TimeoutSeconds: 41, CooldownSeconds: 71, ResultTTLSeconds: 911}
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, settingsName), data, 0600); err != nil {
		t.Fatal(err)
	}
	return root, policy, data
}

func TestCandyPolicyRequiresCurrentThresholdOnDiskAndOnWrite(t *testing.T) {
	for _, minimum := range []int{-1, 0, 1, 2, 3, 4, 5, 6, 7} {
		t.Run(strconv.Itoa(minimum), func(t *testing.T) {
			root, policy, data := writeCandyPolicy(t, minimum)
			service, err := New(root, fixtureProvider(&fixture{}))
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close(context.Background())
			read, readErr := ReadSettings(root)
			live, liveErr := service.Settings()
			decoded, decodeErr := DecodeSettingsJSON(data)
			if minimum == modelprobe.DefaultMinimumScore {
				if readErr != nil || liveErr != nil || decodeErr != nil || read != policy || live != policy || decoded != policy {
					t.Fatal("current policy was rejected or rewritten", readErr, liveErr, decodeErr)
				}
			} else {
				if !errors.Is(readErr, ErrSettingsUnavailable) || !errors.Is(liveErr, ErrSettingsUnavailable) || live.PersistenceWarning == "" || decodeErr == nil {
					t.Fatal("unsupported threshold was accepted", readErr, liveErr, decodeErr)
				}
				if _, err := service.Update(t.Context(), policy); err == nil {
					t.Fatal("typed write accepted unsupported threshold")
				}
				var calls int
				decision, err := service.CheckForUpload(t.Context(), "a", upload("grant-a", func(ctx context.Context, opts modelprobe.Options) (modelprobe.Result, error) {
					calls++
					return good(ctx, opts)
				}))
				if err == nil || decision.Allowed || decision.ErrorCode != "settings_unavailable" || calls != 0 {
					t.Fatal("invalid policy permitted an upload or probe", err)
				}
			}
			path := filepath.Join(root, directoryName, settingsName)
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(after, data) {
				t.Fatal("reading a policy rewrote its document or revision", err)
			}
			if minimum == modelprobe.DefaultMinimumScore {
				saved, err := service.Update(t.Context(), live)
				policy.Revision++
				if err != nil || saved != policy {
					t.Fatal("explicit save changed current policy", err)
				}
				if read, err = ReadSettings(root); err != nil || read != policy {
					t.Fatal("explicit save did not persist the current threshold", err)
				}
			}
		})
	}
}

func TestCandyCacheRequiresExplicitResultRevisionAndCurrentRule(t *testing.T) {
	for _, mode := range []string{"current", "missing-result-revision", "six-questions", "pending-missing-revision", "pending-six-questions"} {
		t.Run(mode, func(t *testing.T) {
			s, f, root := newFixture(t)
			if _, err := s.CheckForUpload(t.Context(), "a", upload("grant-a", good)); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			var row storedRow
			if err := readPrivateJSON(s.disk.Root, snapshotFile("a"), &row); err != nil {
				t.Fatal(err)
			}
			if row.ResultRevision != "r1" || row.Snapshot.LastResult == nil || row.HTTPObservation == nil || len(row.Snapshot.ProbeHistory) != 1 {
				t.Fatal("incomplete current result fixture")
			}
			obsolete := strings.HasSuffix(mode, "six-questions")
			pending := strings.HasPrefix(mode, "pending-")
			if obsolete {
				// Keep all other cache keys current to isolate the scoring rule.
				r := row.Snapshot.LastResult
				r.RuleVersion, r.Total, r.Score = "reasoning-six-v1", 6, 6
			} else if mode != "current" {
				row.ResultRevision = ""
			}
			if pending {
				if err := s.checkpointSnapshot(t.Context(), "a", &row); err != nil {
					t.Fatal(err)
				}
			} else if err := s.disk.WriteJSON(t.Context(), snapshotFile("a"), row); err != nil {
				t.Fatal(err)
			}
			restored, err := New(root, fixtureProvider(f))
			if err != nil {
				t.Fatal(err)
			}
			restored.Start(t.Context())
			defer restored.Close(context.Background())
			snapshots, _ := restored.Snapshots([]string{"a"})
			got := snapshots["a"]
			if got.HTTPObservation == nil || len(got.ProbeHistory) != 1 {
				t.Fatal("independent persisted evidence was discarded")
			}
			if mode == "current" {
				if got.Stale || got.LastResult == nil || got.ResultAuthorizationRevision != "r1" {
					t.Fatal("current result did not survive restart")
				}
			} else if !got.Stale || got.ResultAuthorizationRevision != "" || (got.LastResult == nil) != obsolete {
				t.Fatalf("restored an obsolete score or inferred a result revision: %+v", got)
			}
			calls := 0
			d, err := restored.CheckForUpload(t.Context(), "a", upload("grant-a", func(context.Context, modelprobe.Options) (modelprobe.Result, error) {
				calls++
				return modelprobe.Result{}, &modelprobe.Error{Code: "network_error"}
			}))
			if mode == "current" {
				if err != nil || !d.Allowed || !d.Cached || calls != 0 {
					t.Fatalf("valid current result missed cache: %#v %v, calls=%d", d, err, calls)
				}
			} else if err == nil || d.Allowed || d.Cached || d.Result != nil || calls != 1 {
				t.Fatalf("incomplete result bypassed candy gate: %#v %v, calls=%d", d, err, calls)
			}
		})
	}
}
