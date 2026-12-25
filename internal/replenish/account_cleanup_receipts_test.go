package replenish

import (
	"context"
	"errors"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/protocol"
)

func cleanupReceiptCandidate(d AccountDelivery) inventory.Sub2CleanupIdentity {
	return inventory.Sub2CleanupIdentity{RemoteID: d.RemoteID, Email: d.Email, ClientID: protocol.DefaultCodexClientID, UserID: d.UserID, Workspace: d.WorkspaceID, ProjectMarker: d.Marker}
}

func commitCleanupReceipt(t *testing.T, x *fixture, d AccountDelivery, edit func(*Run)) Run {
	t.Helper()
	if err := x.svc.saveAccountDelivery(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	parent := accountRecoveryRun(t, x, d)
	// The final parent encloses the actual acceptance, including any
	// independent confirmation after an ambiguous reply.
	parent.Code, parent.FinishedAt = "satisfied", time.Now().UTC()
	counts := parent.accountDeliveryTotals()
	parent.Dispatched, parent.Accepted, parent.Pending = counts.dispatched, counts.accepted, counts.pending
	if !d.ConfirmedAt.IsZero() {
		a := &parent.AccountAttempts[0]
		a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = d.ConfirmedAt, "remote_binding_confirmed", d.ConfirmedRemoteID
	}
	if edit != nil {
		edit(&parent)
	}
	if err := commit(t.Context(), x.svc.runPath(d.Target, parent.OperationID), parent); err != nil {
		t.Fatal(err)
	}
	return parent
}

func TestSub2CleanupAccountDeliveryEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"saved", true}, {"confirmed", true}, {"dispatching", false}, {"unknown", false},
		{"before-start", false}, {"after-finish", false}, {"late-confirmation", false},
		{"missing-readback", false}, {"contradictory-readback", false},
		{"transfer-after-save", false}, {"transfer-after-confirmation", false}, {"unsettled-child", false},
		{"other-child", false}, {"different-payload", false}, {"changed-email", false}, {"changed-member", false},
		{"changed-workspace", false}, {"moved-marker", false}, {"changed-marker", false}, {"stock-binding", false},
		{"other-instance", true}, {"other-target", true}, {"other-workspace", false}, {"other-member", false},
		{"changed-mailbox-only", false}, {"same-mailbox-settled", true}, {"pending-same-id", false},
		{"invalid-action", false}, {"live-refused-marker", false}, {"pending-same-marker", false},
		{"not-sent", true}, {"rejected", true}, {"missing-parent", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			d, _ := accountReceiptFixture("sub2api", x.c, "41", time.Now().UTC())
			c := cleanupReceiptCandidate(d)
			peer := inventory.Sub2CleanupIdentity{RemoteID: "42", Email: "peer@example.invalid", ClientID: c.ClientID, UserID: "peer", Workspace: c.Workspace}
			switch tc.name {
			case "confirmed", "transfer-after-confirmation", "late-confirmation", "missing-readback", "contradictory-readback":
				d.Outcome, d.Code, d.RemoteID, d.UploadedAt = "unknown", "account_upload_unknown", "", time.Time{}
				d.ConfirmedAt, d.ConfirmedRemoteID = time.Now().UTC(), c.RemoteID
			case "dispatching", "unknown", "other-instance", "other-target", "other-workspace", "other-member", "not-sent", "rejected", "changed-mailbox-only", "pending-same-id", "pending-same-marker", "live-refused-marker":
				d.Outcome, d.Code, d.RemoteID, d.UploadedAt = "unknown", "account_upload_unknown", "", time.Time{}
				c.ProjectMarker = ""
				switch tc.name {
				case "dispatching":
					d.Outcome, d.Code = "dispatching", "upload_intent"
				case "other-instance":
					d.Instance = "https://other.invalid"
				case "other-target":
					d.Target = "cpa"
				case "other-workspace":
					d.WorkspaceID = "other"
					c.Email = " 41@EXAMPLE.INVALID "
				case "other-member":
					d.UserID = "other"
				case "changed-mailbox-only":
					d.Email = "other@example.invalid"
				case "pending-same-id", "pending-same-marker":
					d.Email, d.UserID = "other@example.invalid", "other"
					if tc.name == "pending-same-id" {
						d.RemoteID = c.RemoteID
					} else {
						c.ProjectMarker = d.Marker
					}
				case "live-refused-marker":
					d.Outcome, d.Code, c.ProjectMarker = "rejected", "upload_rejected", d.Marker
				case "not-sent":
					d.Outcome, d.Code = "not_sent", "upload_unsent"
				case "rejected":
					d.Outcome, d.Code = "rejected", "upload_rejected"
				}
			case "changed-email":
				c.Email = "replacement@example.invalid"
			case "changed-member":
				c.UserID = "replacement"
			case "changed-workspace":
				c.Workspace = "replacement"
			case "moved-marker":
				c.RemoteID = "43"
			case "changed-marker":
				c.ProjectMarker = "tosub2-upload-v1-" + advanceKey("replacement")
			case "stock-binding":
				c.ProjectMarker, c.Binding = "", "inventory"
			case "same-mailbox-settled":
				c.Workspace, c.RemoteID, c.ProjectMarker = "other", "43", ""
			}
			commitCleanupReceipt(t, x, d, func(r *Run) {
				a := &r.AccountAttempts[0]
				switch tc.name {
				case "before-start":
					r.At = d.UploadedAt.Add(time.Nanosecond)
					r.FinishedAt = r.At.Add(time.Second)
				case "after-finish":
					r.FinishedAt = d.UploadedAt.Add(-time.Nanosecond)
				case "late-confirmation":
					r.FinishedAt = d.ConfirmedAt.Add(-time.Nanosecond)
				case "missing-readback":
					a.ReadbackAt, a.ReadbackCode, a.ReadbackRemoteID = time.Time{}, "", ""
				case "contradictory-readback":
					a.ReadbackRemoteID = "43"
				case "transfer-after-save", "transfer-after-confirmation":
					a.TransferPending = true
				case "unsettled-child":
					a.ExecutionDone = false
				case "other-child":
					a.ChildID = newID()
				case "different-payload":
					a.Delivery.Digest = advanceKey("other-payload")
				case "invalid-action":
					r.Action = "cleanup"
				}
			})
			if tc.name == "missing-parent" {
				if err := os.Remove(x.svc.runPath(d.Target, d.ParentOperationID)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, []inventory.Sub2CleanupIdentity{c, peer})
			if err != nil || got[c.RemoteID] != tc.want || !got[peer.RemoteID] || x.f.creates != 0 || x.f.deletes != 0 {
				t.Fatalf("want candidate=%t and peer=true without remote work, got %v, err=%v", tc.want, got, err)
			}
		})
	}
}

func TestSub2CleanupManualProjectProof(t *testing.T) {
	x := setup(t)
	d, _ := accountReceiptFixture("sub2api", x.c, "51", time.Now().UTC())
	c := cleanupReceiptCandidate(d)
	account := map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
		"client_id": c.ClientID, "email": c.Email, "chatgpt_user_id": c.UserID, "chatgpt_account_id": c.Workspace,
		"access_token": "synthetic-a", "refresh_token": "synthetic-r", "expires_at": "2099-01-01T00:00:00Z",
	}}
	var err error
	c.ProjectMarker, err = x.repo.ProjectUploadMarker(t.Context(), "sub2api", x.c.BaseURL, account, "")
	if err != nil || c.ProjectMarker == "" {
		t.Fatal("missing manual proof", err)
	}
	check := func(row inventory.Sub2CleanupIdentity, want bool) {
		t.Helper()
		got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, []inventory.Sub2CleanupIdentity{row})
		if err != nil || got[row.RemoteID] != want {
			t.Fatal("manual project proof did not retain its original owner", got, err)
		}
	}
	check(c, true)
	changed := c
	changed.UserID = "other"
	check(changed, false)
	copy := c
	copy.RemoteID = "52"
	if got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, []inventory.Sub2CleanupIdentity{c, copy}); err != nil || len(got) != 0 {
		t.Fatal("duplicate live marker remained trusted", got, err)
	}
	d.Marker = c.ProjectMarker
	commitCleanupReceipt(t, x, d, nil)
	check(c, false) // one marker cannot name both a manual upload and an automatic child
}

func TestSub2CleanupAccountReceiptReadFailsClosed(t *testing.T) {
	x := setup(t)
	d, _ := accountReceiptFixture("sub2api", x.c, "61", time.Now().UTC())
	candidates := []inventory.Sub2CleanupIdentity{cleanupReceiptCandidate(d)}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := x.svc.UnblockedSub2Cleanup(ctx, x.c.BaseURL, candidates); !errors.Is(err, context.Canceled) || got[d.RemoteID] {
		t.Fatal(got, err)
	}
	if err := commit(t.Context(), x.svc.accountDeliveryPath(d.Target, d.OperationID), storedAccountDelivery{1, AccountDelivery{}}); err != nil {
		t.Fatal(err)
	}
	if got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, candidates); err == nil || got[d.RemoteID] {
		t.Fatal("unreadable delivery approved a deletion", got, err)
	}
}

func TestSub2CleanupAccountReceiptsShareOneParentAfterRestart(t *testing.T) {
	x := setup(t)
	now := time.Now().UTC()
	a, _ := accountReceiptFixture("sub2api", x.c, "71", now)
	b, _ := accountReceiptFixture("sub2api", x.c, "72", now)
	first, second := cleanupReceiptCandidate(a), cleanupReceiptCandidate(b)
	b.ParentOperationID = a.ParentOperationID
	other := accountRecoveryRun(t, x, b).AccountAttempts[0]
	other.TransferPending = true
	if err := x.svc.saveAccountDelivery(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	parent := commitCleanupReceipt(t, x, a, func(r *Run) {
		r.AccountAttempts = append(r.AccountAttempts, other)
		r.Planned, r.Accepted, r.Dispatched = 2, 2, 2
		r.Code = "account_wait_ended_review"
	})
	restarted, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.Close(context.Background()) })
	check := func(rows []inventory.Sub2CleanupIdentity, want ...string) {
		t.Helper()
		expected := make(map[string]bool, len(want))
		for _, id := range want {
			expected[id] = true
		}
		got, err := restarted.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, rows)
		if err != nil || !maps.Equal(got, expected) || x.f.creates != 0 || x.f.deletes != 0 {
			t.Fatalf("want %v without remote work, got %v, err=%v", expected, got, err)
		}
	}
	rows := []inventory.Sub2CleanupIdentity{second, first}
	check(rows, "71")
	parent.AccountAttempts[1].TransferPending, parent.Code = false, "satisfied"
	if err := commit(t.Context(), restarted.runPath(b.Target, parent.OperationID), parent); err != nil {
		t.Fatal(err)
	}
	check(rows, "71", "72")
	check([]inventory.Sub2CleanupIdentity{second, first, second}, "71")
	second.ProjectMarker = first.ProjectMarker
	check([]inventory.Sub2CleanupIdentity{second, first})
	first.ProjectMarker = ""
	check([]inventory.Sub2CleanupIdentity{second, first}) // the marker moved from 71 to 72
	first.ProjectMarker = "tosub2-upload-v1-" + advanceKey("not-issued")
	check([]inventory.Sub2CleanupIdentity{first})
	check(nil)
}

// SourceAll may include an external marker. A local issuer which has lost
// either half of its delivery record is not an external marker.
func TestSub2CleanupAccountExternalMarker(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"all without reference", true}, {"project without reference", false},
		{"valid issuer", true}, {"other upload", true}, {"different instance", true},
		{"same marker other instance", false}, {"same marker other target", false},
		{"same marker other instance parent only", false},
		{"pending", false}, {"rejected", false}, {"unsettled", false}, {"moved", false},
		{"orphan parent", false}, {"orphan transfer", false}, {"orphan same mailbox", false},
		{"orphan same member", false}, {"orphan same remote", false}, {"orphan unrelated", true},
		{"orphan not sent", false}, {"different issuer", false}, {"unreadable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := setup(t)
			d, _ := accountReceiptFixture("sub2api", x.c, "51", time.Now().UTC())
			c := cleanupReceiptCandidate(d)
			c.MarkerProof = inventory.NewSub2MarkerProof(tc.name != "project without reference")
			peer, _ := accountReceiptFixture("sub2api", x.c, "52", time.Now().UTC())
			other := cleanupReceiptCandidate(peer)
			other.ProjectMarker = ""
			switch tc.name {
			case "same marker other instance", "same marker other instance parent only":
				d.Instance = "https://unrelated.invalid"
			case "same marker other target":
				d.Target = "cpa"
			case "different instance":
				d.Instance = "https://unrelated.invalid"
				d.Marker = "tosub2-upload-v1-" + advanceKey("elsewhere")
			case "other upload", "orphan unrelated":
				d, _ = accountReceiptFixture("sub2api", x.c, "63", time.Now().UTC())
			case "orphan same mailbox", "orphan same member", "orphan same remote":
				d, _ = accountReceiptFixture("sub2api", x.c, "63", time.Now().UTC())
				switch tc.name {
				case "orphan same mailbox":
					d.Email = c.Email
				case "orphan same member":
					d.WorkspaceID, d.UserID = c.Workspace, c.UserID
				case "orphan same remote":
					d.RemoteID = c.RemoteID
				}
			case "moved":
				d.RemoteID = "61"
			case "different issuer":
				d.Marker = "tosub2-upload-v1-" + advanceKey("different")
			case "rejected":
				d.Outcome, d.Code, d.RemoteID, d.UploadedAt = "rejected", "upload_rejected", "", time.Time{}
			case "orphan not sent":
				d.Outcome, d.Code, d.RemoteID, d.UploadedAt = "not_sent", "upload_unsent", "", time.Time{}
			case "pending":
				d.Outcome, d.Code, d.RemoteID, d.UploadedAt = "unknown", "account_upload_unknown", "", time.Time{}
			}
			if !strings.HasSuffix(tc.name, "without reference") {
				commitCleanupReceipt(t, x, d, func(r *Run) {
					r.AccountAttempts[0].TransferPending = tc.name == "orphan transfer" || tc.name == "unsettled"
				})
				if strings.HasPrefix(tc.name, "orphan") || strings.HasSuffix(tc.name, "parent only") {
					if err := os.Remove(x.svc.accountDeliveryPath(d.Target, d.OperationID)); err != nil {
						t.Fatal(err)
					}
				}
				if tc.name == "unreadable" {
					if err := os.WriteFile(x.svc.runPath(d.Target, d.ParentOperationID), []byte("{"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			rows := []inventory.Sub2CleanupIdentity{c, other}
			got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, rows)
			if err != nil && tc.name == "unreadable" && len(got) == 0 {
				return
			}
			if err != nil || got[c.RemoteID] != tc.want || !got[other.RemoteID] {
				t.Fatalf("candidate=%t want=%t peer=%t err=%v", got[c.RemoteID], tc.want, got[other.RemoteID], err)
			}
			if tc.want {
				observed := &inventory.Sub2MarkerOwners{}
				for i := range rows {
					observed.Add(rows[i].ProjectMarker, rows[i].RemoteID)
					rows[i].Observed = observed
				}
				if got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, rows); err != nil || len(got) != 2 {
					t.Fatal("failed unchanged full-list verification", got, err)
				}
			}
		})
	}
}

func TestSub2CleanupAccountIssuerPinnedAcrossObservations(t *testing.T) {
	for _, tc := range []string{"stable", "lost issuer", "new issuer", "replaced issuer", "missing marker", "duplicate", "moved"} {
		t.Run(tc, func(t *testing.T) {
			x := setup(t)
			d, _ := accountReceiptFixture("sub2api", x.c, "51", time.Now().UTC())
			c := cleanupReceiptCandidate(d)
			c.MarkerProof = inventory.NewSub2MarkerProof(true)
			if tc != "new issuer" {
				commitCleanupReceipt(t, x, d, nil)
			}
			check := func(want bool) {
				t.Helper()
				got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, []inventory.Sub2CleanupIdentity{c})
				if err != nil || got[c.RemoteID] != want {
					t.Fatal("issuer not pinned", got, err)
				}
			}
			check(true)
			c.Observed = &inventory.Sub2MarkerOwners{}
			if tc != "missing marker" && tc != "moved" {
				c.Observed.Add(c.ProjectMarker, c.RemoteID)
			}
			if tc == "moved" || tc == "duplicate" {
				c.Observed.Add(c.ProjectMarker, "70")
			}
			if tc == "lost issuer" || tc == "replaced issuer" {
				for _, path := range []string{x.svc.accountDeliveryPath(d.Target, d.OperationID), x.svc.runPath(d.Target, d.ParentOperationID)} {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc == "new issuer" || tc == "replaced issuer" {
				d.OperationID, d.ParentOperationID = newID(), newID()
				commitCleanupReceipt(t, x, d, nil)
			}
			check(tc == "stable")
		})
	}
}

func TestSub2CleanupManualForeignMarkerIsNotExternal(t *testing.T) {
	for _, target := range []string{"sub2api", "cpa"} {
		t.Run(target, func(t *testing.T) {
			x := setup(t)
			d, _ := accountReceiptFixture("sub2api", x.c, "51", time.Now().UTC())
			c := cleanupReceiptCandidate(d)
			c.MarkerProof = inventory.NewSub2MarkerProof(true)
			account := map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{
				"client_id": c.ClientID, "email": c.Email, "chatgpt_user_id": c.UserID, "chatgpt_account_id": c.Workspace,
				"access_token": "synthetic-a", "refresh_token": "synthetic-r", "expires_at": "2099-01-01T00:00:00Z",
			}}
			marker, err := x.repo.ProjectUploadMarker(t.Context(), target, "https://other.invalid", account, "51")
			if err != nil || marker == "" {
				t.Fatal("missing project proof", err)
			}
			for _, same := range []bool{false, true} {
				c.MarkerProof = inventory.NewSub2MarkerProof(true)
				if same {
					c.ProjectMarker = marker
				}
				got, err := x.svc.UnblockedSub2Cleanup(t.Context(), x.c.BaseURL, []inventory.Sub2CleanupIdentity{c})
				if err != nil || got[c.RemoteID] == same {
					t.Fatal("foreign proof affected the wrong candidate", same, got, err)
				}
			}
		})
	}
}
