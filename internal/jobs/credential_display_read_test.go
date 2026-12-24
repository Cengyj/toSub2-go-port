package jobs

import (
	"errors"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/credentials"
)

// Both callers read outside the lock. Pause an empty, in-memory store so
// the test observes only the read verdict, never any credential material.
func TestCredentialReadDisplayEditKeepsOriginalVerdict(t *testing.T) {
	for _, route := range []string{"detail", "export-check"} {
		for _, change := range []string{"expiry", "input", "security-state", "non-display-update"} {
			t.Run(route+"/"+change, func(t *testing.T) {
				m, _, job := duplicateExpiryFixture(t)
				// The initial capture can itself follow a display-only edit.
				date := time.Date(2033, 12, 24, 0, 0, 0, 0, time.UTC)
				if _, err := m.SetManualExpiryContext(t.Context(), job.ID, &date); err != nil {
					t.Fatal(err)
				}
				read := &exportCapturedVault{Store: credentials.NewMemoryStore(), entered: make(chan struct{}), release: make(chan struct{})}
				t.Cleanup(read.finish)
				m.SetCredentialStore(read)
				done := make(chan error, 1)
				go func() {
					if route == "export-check" {
						done <- m.CheckTOTPExportContext(t.Context(), job.ID)
						return
					}
					_, err := m.LoadCredentialsContext(t.Context(), job.ID)
					done <- err
				}()
				select {
				case <-read.entered:
				case <-time.After(3 * time.Second):
					t.Fatal("did not reach the delayed metadata read")
				}
				// Exercise independent evidence. In-place edits can leave operation
				// time untouched, and another date edit can follow a real change.
				m.mu.Lock()
				current := m.jobs[job.ID]
				switch change {
				case "input":
					current.Input["proxyUrl"] = "http://different.invalid:8080"
				case "security-state":
					current.TOTPResetOperationID = "another-operation"
				case "non-display-update":
					current.UpdatedAt = current.UpdatedAt.Add(time.Second)
				}
				m.mu.Unlock()
				if _, err := m.SetManualExpiryContext(t.Context(), job.ID, nil); err != nil {
					t.Fatal(err)
				}
				read.finish()
				err := <-done
				want := ErrCredentialReadSuperseded
				if change == "expiry" {
					want = nil
					if route == "detail" {
						want = os.ErrNotExist
					}
				}
				if !errors.Is(err, want) || read.calls.Load() != 1 {
					t.Fatalf("unexpected delayed verdict: err=%v, reads=%d", err, read.calls.Load())
				}
			})
		}
	}
}
