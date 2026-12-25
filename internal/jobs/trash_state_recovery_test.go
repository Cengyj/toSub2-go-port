package jobs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func trashStateDocument(version int, fields string) []byte {
	return fmt.Appendf(nil, `{"version":%d,"jobs":[],"trash":[{"id":"group","email":"retained@example.test","deletedAt":"2026-11-01T00:00:00Z",%s,"jobs":[{"id":"retained","email":"retained@example.test","status":"imported"}]}]}`, version, fields)
}

func TestTrashStateRecoveryRejectsConflictingPurgeEvidence(t *testing.T) {
	const started = `"2026-11-02T00:00:00Z"`
	for _, version := range []int{1, 2} {
		for name, fields := range map[string]string{
			"trashed-started":    `"state":"trashed","purgeStartedAt":` + started,
			"trashed-start-case": `"State":"trashed","PurgeStartedAt":` + started,
			"trashed-zero":       `"state":"trashed","purgeStartedAt":"0001-01-01T00:00:00Z"`,
			"purging-zero":       `"state":"purging","purgeStartedAt":"0001-01-01T00:00:00Z"`,
			"purging-null":       `"state":"purging","purgeStartedAt":null`,
			"purging-absent":     `"state":"purging"`,
			"duplicate-state":    `"state":"purging","state":"trashed"`,
			"alias-state":        `"state":"purging","State":"trashed"`,
			"duplicate-start":    `"state":"trashed","purgeStartedAt":` + started + `,"purgeStart\u0065dAt":null`,
			"alias-start":        `"state":"trashed","purgeStartedAt":` + started + `,"PurgeStartedAt":null`,
			"case-purging":       `"State":"purging","PurgeStartedAt":` + started,
		} {
			t.Run(fmt.Sprintf("v%d/%s", version, name), func(t *testing.T) {
				m, disk, _ := trashManager(t)
				raw := trashStateDocument(version, fields)
				if err := disk.WriteBytes(t.Context(), "job-meta.json", raw); err != nil {
					t.Fatal(err)
				}
				if version == 2 {
					ref := AutomationRef{CycleID: "cycle", ChildID: "child", Target: UploadTargetCPA, Purpose: AutomaticPurposeReplenishAccount, ConfigRevision: "one"}
					if inactive, err := m.AutomaticChildInactive(t.Context(), ref); inactive || !errors.Is(err, ErrAutomaticChildStorage) {
						t.Error("invalid retained group admitted as evidence of a completed child")
					}
				}
				err := m.Restore(t.Context())
				if err == nil || len(m.List()) != 0 || len(m.ListTrashForSweep()) != 0 || len(m.pending) != 0 {
					t.Fatal("invalid retained group became available for restoration or automatic cleanup")
				}
				if strings.Contains(err.Error(), "@") || strings.Contains(err.Error(), disk.Root) {
					t.Fatal("restore exposed private details")
				}
				if err := m.Shutdown(t.Context()); !errors.Is(err, errRecoveryPending) {
					t.Fatal("shutdown bypassed failed recovery", err)
				}
				if after, err := os.ReadFile(disk.Path("job-meta.json")); err != nil || !bytes.Equal(after, raw) {
					t.Fatal("rejected recovery replaced the original document")
				}
			})
		}
	}
}

func TestTrashStateRecoveryRoundTripsSupportedMarkers(t *testing.T) {
	const version = 2
	for _, tc := range []struct{ name, fields, state, marker string }{
		{"omitted", `"state":"trashed"`, "trashed", "null"},
		{"null", `"state":"trashed","purgeStartedAt":null`, "trashed", "null"},
		{"started", `"state":"purging","purgeStartedAt":"2026-11-02T00:00:00Z"`, "purging", `"2026-11-02T00:00:00Z"`},
	} {
		t.Run(fmt.Sprintf("v%d/%s", version, tc.name), func(t *testing.T) {
			m, disk, _ := trashManager(t)
			defer m.cancel()
			if err := disk.WriteBytes(t.Context(), "job-meta.json", trashStateDocument(version, tc.fields)); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err != nil {
				t.Fatal(err)
			}
			var saved struct {
				Version int
				Trash   []struct {
					State          string
					PurgeStartedAt json.RawMessage
				}
			}
			if err := disk.ReadJSON(t.Context(), "job-meta.json", &saved); err != nil || saved.Version != 2 || len(saved.Trash) != 1 ||
				saved.Trash[0].State != tc.state || string(saved.Trash[0].PurgeStartedAt) != tc.marker {
				t.Fatal("purge marker changed on disk")
			}
			n, err := m.RestoreTrash(t.Context(), []string{"group"})
			if tc.state == "purging" {
				if n != 0 || !errors.Is(err, ErrTrashPurging) || len(m.List()) != 0 {
					t.Fatal("started purge became restorable")
				}
			} else if n != 1 || err != nil || len(m.List()) != 1 || len(m.pending) != 0 {
				t.Fatal("valid group was not restored without replay")
			}
		})
	}
}

func TestTrashDirectoryReviewRequiresOwnedPurgingHistory(t *testing.T) {
	const purging = `"state":"purging","purgeStartedAt":"2026-11-02T00:00:00Z"`
	for name, fields := range map[string]string{
		"trashed":     `"state":"trashed","purgeDirectoryReview":["retained"]`,
		"unknown":     purging + `,"purgeDirectoryReview":["unrelated"]`,
		"repeat":      purging + `,"purgeDirectoryReview":["retained","retained"]`,
		"alias":       purging + `,"purgeDirectoryReview":["retained"],"PurgeDirectoryReview":[]`,
		"empty":       purging + `,"purgeDirectoryReview":[]`,
		"null":        purging + `,"purgeDirectoryReview":null`,
		"null-member": purging + `,"purgeDirectoryReview":[null]`,
		"wrong-type":  purging + `,"purgeDirectoryReview":true`,
	} {
		t.Run(name, func(t *testing.T) {
			m, disk, _ := trashManager(t)
			raw := trashStateDocument(2, fields)
			if err := disk.WriteBytes(t.Context(), "job-meta.json", raw); err != nil {
				t.Fatal(err)
			}
			if err := m.Restore(t.Context()); err == nil || len(m.ListTrash()) != 0 {
				t.Fatal("invalid review became eligible for cleanup")
			}
			if err := m.Shutdown(t.Context()); !errors.Is(err, errRecoveryPending) {
				t.Fatal("rejected marker lost write barrier", err)
			}
			if got, err := os.ReadFile(disk.Path("job-meta.json")); err != nil || !bytes.Equal(got, raw) {
				t.Fatal("invalid review was overwritten")
			}
		})
	}
	t.Run("missing-is-idempotent", func(t *testing.T) {
		m, disk, _ := trashManager(t)
		defer m.cancel()
		raw := trashStateDocument(2, purging+`,"purgeDirectoryReview":["retained"]`)
		if err := disk.WriteBytes(t.Context(), "job-meta.json", raw); err != nil {
			t.Fatal(err)
		}
		if err := m.Restore(t.Context()); err != nil {
			t.Fatal(err)
		}
		if b, err := json.Marshal(m.ListTrash()); err != nil || bytes.Contains(b, []byte("purgeDirectoryReview")) {
			t.Fatal("private repair bookkeeping published")
		}
		if n, err := m.PurgeTrash(t.Context(), []string{"group"}); n != 1 || err != nil {
			t.Fatalf("absent directory: %d %v", n, err)
		}
	})
}
