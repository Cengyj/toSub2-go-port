package replenish

import (
	"strings"
	"testing"
	"time"
)

func TestRunActivityDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  Run
		want RunActivity
	}{
		{"preview", Run{Action: "preview", Planned: 2, Pending: 4}, 0},
		{"preview cleanup", Run{Action: "cleanup-preview", CleanupResults: []CleanupResult{{Outcome: "planned"}}}, 0},
		{"observing previous replies", Run{Action: "observe", ReceiptChecks: []ReceiptCheck{{DeliveryOutcome: "saved"}}}, 0},
		{"quota only", Run{Action: "auto-maintain", Planned: 3, Pending: 1, ReplenishStage: &RunStage{Pending: 1, Planned: 3}}, 0},
		{"not sent", Run{Action: "execute", Results: []UploadResult{{State: "available", Code: "management_unauthorized", Outcome: "not_sent"}}}, 0},
		{"missing inventory receipt", Run{Action: "manual-upload", Results: []UploadResult{{State: "unconfirmed", Code: "local_commit_pending", Outcome: "unknown"}}}, 0},
		{"missing legacy receipt", Run{Action: "automatic", Results: []UploadResult{{State: "unconfirmed", Code: "interrupted_check_receipts", Outcome: "unknown"}}}, 0},
		{"prior cleanup", Run{Action: "cleanup", OperationID: "this-run", CleanupResults: []CleanupResult{{OperationID: "old-run", Outcome: "unknown"}}}, 0},
		{"single deletion no send", Run{Action: "delete-account", Code: "delete_unsent", Planned: 1}, 0},
		{"missing deletion receipt", Run{Action: "delete-account", Code: "delete_confirmed"}, 0},
		{"missing upload outcome", Run{Action: "automatic", Results: []UploadResult{{State: "verified", Code: "remote_verified"}}}, 0},
		{"deletion receipt", Run{Action: "delete-account", Code: "delete_confirmed", CleanupResults: []CleanupResult{{Outcome: "deleted"}}}, ActivityCleanup},
		{"upload receipt", Run{Action: "automatic", Results: []UploadResult{{State: "verified", Code: "remote_verified", Outcome: "saved"}}}, ActivityReplenish},
		{"uploading", Run{Action: "manual-upload", Code: "started", Results: []UploadResult{{OperationID: "sending", State: "dispatching", Code: "upload_intent"}}}, ActivityOther},
		{"advance reservation", Run{Action: "execute", AdvanceUploads: []AdvanceUpload{{UploadResult: UploadResult{State: "claimed", Outcome: "not_sent"}}}}, 0},
		{"advance reply", Run{Action: "execute", AdvanceUploads: []AdvanceUpload{{UploadResult: UploadResult{State: "upload_failed", Outcome: "rejected"}}}}, ActivityReplenish},
		{"transfer started", Run{Action: "execute", AccountAttempts: []AccountAttempt{{Delivery: AccountDelivery{Outcome: "dispatching"}}}}, ActivityReplenish},
		{"preparing", Run{Action: "auto-maintain", AccountAttempts: []AccountAttempt{{AccountPreparation: AccountPreparation{Status: "preparing"}}}}, 0},
		{"stage counters", Run{Action: "auto-maintain", CleanupStage: &RunStage{Dispatched: 1}, ReplenishStage: &RunStage{Accepted: 1}}, ActivityCleanup | ActivityReplenish},
		{"multiple account actions", Run{Action: "auto-maintain", CleanupDispatched: 1, AccountAttempts: []AccountAttempt{{AccountPreparation: AccountPreparation{Status: "succeeded"}, Delivery: AccountDelivery{Outcome: "unknown"}}}}, ActivityCleanup | ActivityReplenish | ActivityRelogin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.run.HistoryActivity(); got != tc.want {
				t.Fatalf("got %04b, want %04b", got, tc.want)
			}
		})
	}
}

func TestRunActivityCombinations(t *testing.T) {
	for cleanup, deleted := range map[string]bool{"": false, "retained": false, "not_sent": false, "planned": false, "deleted": true, "rejected": true, "unknown": true} {
		for upload, sent := range map[string]bool{"": false, "not_sent": false, "saved": true, "rejected": true, "unknown": true} {
			for status, login := range map[string]bool{"": false, "completed": false, "running": true, "waiting_input": true, "finalizing": true, "succeeded": true, "failed": true, "queued": false, "not_admitted": false, "canceled": false, "skipped": false, "preparing": false} {
				run := Run{Action: "auto-maintain", Pending: 7, Planned: 9,
					CleanupResults:  []CleanupResult{{Outcome: cleanup}},
					Results:         []UploadResult{{Outcome: upload}},
					AccountAttempts: []AccountAttempt{{AccountPreparation: AccountPreparation{Status: status}}}}
				var want RunActivity
				if deleted {
					want |= ActivityCleanup
				}
				if sent {
					want |= ActivityReplenish
				}
				if login {
					want |= ActivityRelogin
				}
				if got := run.HistoryActivity(); got != want {
					t.Fatalf("%q %q %q: got %04b want %04b", cleanup, upload, status, got, want)
				}
			}
		}
	}
}

func TestRunActivityHeadsRefreshAndPortableFallback(t *testing.T) {
	s := historyService(t, t.TempDir())
	run := historyRun(1)
	run.Action = "execute"
	for _, phase := range []struct {
		dispatched int
		want       bool
	}{{0, false}, {1, true}, {0, false}} {
		// Keep the receipt settled even when a fresh Linux inode cannot
		// provide a reusable file version. An open receipt in a volatile
		// group can legitimately request an exact projection.
		run.Dispatched, run.Accepted, run.Claims, run.Results = phase.dispatched, phase.dispatched, nil, nil
		if phase.dispatched > 0 {
			claim := ClaimRef{ID: strings.Repeat("b", 64), OperationID: "replaced-claim", Generation: 1}
			run.Claims = []ClaimRef{claim}
			run.Results = []UploadResult{{ID: claim.ID, OperationID: claim.OperationID, State: "accepted", Outcome: "saved", Code: "remote_accepted", RemoteID: "12"}}
		}
		if !run.Settled() {
			t.Fatal("invalid receipt fixture")
		}
		writeHistoryRun(t, s, run)
		for range 2 {
			heads, err := s.RunHistoryActivityHeads(t.Context(), run.Target, ActivityReplenish)
			if err != nil || len(heads) != 1 {
				t.Fatal(err)
			}
			scan, err := s.scanRunHistoryHeads(t.Context(), run.Target)
			if err != nil || len(scan) != 1 {
				t.Fatal(err)
			}
			for _, head := range []RunHistoryHead{heads[0], scan[0]} {
				if match, certain := head.MatchesActivity(ActivityReplenish); !certain || match != phase.want {
					t.Fatalf("stale dispatch hint for %d: match=%t certain=%t", phase.dispatched, match, certain)
				}
			}
		}
	}
	run.Code, run.FinishedAt = "started", time.Time{}
	writeHistoryRun(t, s, run)
	heads, err := s.RunHistoryActivityHeads(t.Context(), run.Target, ActivityAny)
	if err != nil || len(heads) != 1 {
		t.Fatal(err)
	}
	if _, certain := heads[0].MatchesActivity(ActivityAny); certain {
		t.Fatal("started run requires live receipt")
	}
}

func TestRunActivityMaximumDenseFootprint(t *testing.T) {
	idx := &runIndex{ranks: make([]uint16, maxIndexedRuns), times: make([]byte, 14*maxIndexedRuns), owners: new(runOwnerHints)}
	for i := range idx.groups {
		idx.groups[i].positions = new(runPositionMasks)
		idx.owners[i] = make([]byte, ownerGroupBytes)
	}
	size := historyFootprint(t, idx)
	t.Logf("dense worst case %d B", size)
	if size > 352<<10 {
		t.Fatal("dense activity index exceeds per-target budget")
	}
}
