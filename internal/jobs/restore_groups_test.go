package jobs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/store"
)

func TestRestoreQuarantineByNormalizedAccount(t *testing.T) {
	disk, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registerCompletionFixture(t, disk.Root)
	// Paused records skip per-job recovery. The final whole-batch check is
	// still responsible for live peer evidence and committed exceptions.
	rows := []map[string]any{
		{"id": "blocked", "email": "\u00a0İSER@example.test\t", "totp_recovery_pending": true},
		{"id": "sibling", "email": "iser@example.test"},
		{"id": "only-fold", "email": "iſer@example.test"},
		{"id": "history", "email": "ISER@EXAMPLE.TEST", "totp_reset_committed": true, "totp_activation_verified": true, "totp_reset_phase": "credential_persisted", "totp_reset_operation_id": "historical-op"},
		{"id": "journal", "email": "proof@example.test"},
		{"id": "journal-sibling", "email": " PROOF@example.test "},
		{"id": "empty", "email": ""},
		{"id": "anonymous", "email": "  ", "totp_credential_invalidated": true},
	}
	for _, row := range rows {
		row["recovery_paused"], row["status"] = true, StatusImported
	}
	if err := disk.WriteJSON(t.Context(), "job-meta.json", map[string]any{"version": 2, "jobs": rows, "trash": []any{}}); err != nil {
		t.Fatal(err)
	}
	write := func(id, email, op string, persisted bool) string {
		path := filepath.Join(disk.Root, id, "totp-setup-result.json")
		out := completionFixtureResult(email, op, completionFixtureSeed, "business_receipt", persisted)
		if err := writeResetJournalFixture(t.Context(), path, email, out); err != nil {
			t.Fatal(err)
		}
		if _, err := protocol.ReadTOTPResetCompletion(path, email); err != nil {
			t.Fatal(err)
		}
		return path
	}
	history := write("history", "iser@example.test", "historical-op", true)
	journal := write("journal", "proof@example.test", "pending-op", false)
	before, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	for restart := range 2 {
		if restart == 1 {
			if err := os.Remove(history); err != nil {
				t.Fatal(err)
			}
		}
		m := NewManager(t.Context(), 1, disk, nil)
		t.Cleanup(m.cancel)
		if err := m.Restore(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(m.jobs) != len(rows) || len(m.pending) != 0 || len(m.active) != 0 {
			t.Fatal("lost history or replayed work")
		}
		for id, job := range m.jobs {
			want := id != "only-fold" && (id != "history" || restart == 1)
			if job.TOTPRecoveryPending != want || job.TOTPCredentialInvalidated != want || (want && (job.Status != StatusFailed || job.OperationStatus != "failed")) {
				t.Errorf("restart %d %s: unexpected quarantine state (%t, %t, %s, %s)", restart, id, job.TOTPRecoveryPending, job.TOTPCredentialInvalidated, job.Status, job.OperationStatus)
			}
		}
		if after, err := os.ReadFile(journal); err != nil || !bytes.Equal(before, after) {
			t.Fatal("recovery changed private journal", err)
		}
	}
}

func TestRestoreRollsBackGroupedJobsAndTrash(t *testing.T) {
	disk, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const file = "job-meta.json"
	raw := []byte(`{"version":2,"jobs":[
        {"id":"same","email":"a@example.test","status":"imported","totp_recovery_pending":true},
        {"id":"peer","email":" A@example.test ","status":"imported"}],
        "trash":[{"id":"removed","email":"b@example.test","state":"trashed","deletedAt":"2026-12-01T00:00:00Z",
        "jobs":[{"id":"archived","email":"b@example.test"}]}]}`)
	if err := disk.WriteBytes(t.Context(), file, raw); err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.Context(), 1, disk, nil)
	defer m.cancel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.metadataWriter = func(ctx context.Context, _ string, _ any) error {
		if len(m.jobs) != 2 || m.jobs["peer"] == nil || !m.jobs["peer"].TOTPRecoveryPending || len(m.trash) != 1 || m.trash["removed"] == nil {
			t.Fatal("commit did not see complete quarantine and trash state")
		}
		cancel()
		return ctx.Err()
	}
	if err := m.Restore(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancellation at commit", err)
	}
	if len(m.jobs) != 0 || len(m.pending) != 0 || len(m.trash) != 0 || !m.restorePending {
		t.Fatal("canceled restore exposed part of its batch")
	}
	if after, err := os.ReadFile(disk.Path(file)); err != nil || !bytes.Equal(after, raw) {
		t.Fatal("failed recovery changed source metadata", err)
	}
	m.metadataWriter = nil
	if err := m.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	peer, archived := m.jobs["peer"], m.trash["removed"]
	if peer == nil || !peer.TOTPRecoveryPending || archived == nil || len(archived.Jobs) != 1 || archived.Jobs[0].ID != "archived" || m.restorePending || len(m.pending) != 0 {
		t.Fatal("retry did not recover both collections")
	}
	if err := m.Restore(t.Context()); err == nil || m.jobs["peer"] != peer || m.trash["removed"] != archived || m.restorePending {
		t.Fatal("restore changed a nonempty manager", err)
	}
}
