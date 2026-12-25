package inventory

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestVisitProjectUploadIdentitiesAcrossDestinations(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	const other = "https://other.invalid"
	markers := make(map[string]string)
	for n, tc := range []struct {
		target, base, name string
		outcome            LegacyUploadOutcome
	}{
		{"sub2api", instance, "saved", LegacyUploadSaved},
		{"sub2api", other, "pending", LegacyUploadUnknown},
		{"cpa", instance, "other-service", LegacyUploadSaved},
		{"cpa", other, "refused", LegacyUploadRejected},
		{"sub2api", other, "marker-only", LegacyUploadUnknown},
	} {
		row := account(n)
		marker, err := r.ProjectUploadMarker(ctx, tc.target, tc.base, row, "")
		if err != nil || marker == "" {
			t.Fatal("issuing project marker", err)
		}
		markers[marker] = tc.name
		if tc.name == "marker-only" {
			continue
		}
		finish, err := r.StartProjectUpload(ctx, tc.target, tc.base, row, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := finish(tc.outcome); err != nil {
			t.Fatal(err)
		}
	}

	// Reopen with metadata only. Reading the vetoes needs no grant material.
	reader := NewMetadata(filepath.Dir(filepath.Dir(r.root)))
	got := make(map[[3]string]int)
	err := reader.VisitProjectUploadIdentities(ctx, func(email, user, workspace string) {
		got[[3]string{email, user, workspace}]++
	})
	want := map[[3]string]int{
		{"fixture-0000@example.invalid", "user-0", "shared-workspace"}: 1,
		{"fixture-0001@example.invalid", "user-1", "shared-workspace"}: 1,
		{"fixture-0002@example.invalid", "user-2", "shared-workspace"}: 1,
	}
	if err != nil || !maps.Equal(got, want) {
		t.Fatal("wrong set of confirmed and pending uploads", err, len(got))
	}
	// Scope and cleanup still distinguish installations and marker issuance.
	current, err := reader.ProjectUploads(ctx, "sub2api", instance)
	if err != nil || len(current) != 1 || markers[current[0].Marker] != "saved" {
		t.Fatal("scoped ownership changed", err)
	}
	foreign, err := reader.ForeignProjectMarkers(ctx, "sub2api", instance, markers)
	if err != nil || !maps.Equal(foreign, map[string]bool{"pending": true, "other-service": true, "refused": true, "marker-only": true}) {
		t.Fatal("foreign marker check inherited the replenishment filter", err)
	}
}

func TestVisitProjectUploadIdentitiesRejectsUnreadableEvidence(t *testing.T) {
	r, _ := setup(t)
	ctx := t.Context()
	unexpected := func(string, string, string) { t.Fatal("unexpected identity") }
	if err := r.VisitProjectUploadIdentities(ctx, unexpected); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.VisitProjectUploadIdentities(cancelled, unexpected); !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation on an empty ledger", err)
	}
	dir, _, err := r.projectUploadDir("cpa", instance)
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(filepath.Dir(dir), "not-a-target-key")
	if err := os.MkdirAll(bad, 0700); err != nil {
		t.Fatal(err)
	}
	if err := r.VisitProjectUploadIdentities(ctx, unexpected); !errors.Is(err, ErrUnavailable) {
		t.Fatal("invalid directory silently ignored", err)
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ProjectUploadMarker(ctx, "sub2api", instance, account(1), ""); err != nil {
		t.Fatal(err)
	}
	rows, err := r.ProjectUploads(ctx, "sub2api", instance)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	wrong := rows[0]
	wrong.Delivery = "saved"
	// A valid record copied under a different installation is not new proof.
	name := projectUploadKey(wrong.Email, wrong.UserID, wrong.AccountID, wrong.RemoteID)
	if err := r.writeRecord(ctx, filepath.Join(dir, name+".json"), wrong); err != nil {
		t.Fatal(err)
	}
	if err := r.VisitProjectUploadIdentities(ctx, unexpected); !errors.Is(err, ErrUnavailable) {
		t.Fatal("record from the wrong directory silently trusted", err)
	}
}

func TestVisitUploadIdentitiesUsesCompleteStock(t *testing.T) {
	// Activity can contain an in-place recovery. The private part of this
	// same scan also contains unrelated targets, tombstones and old imports.
	stock := TargetStock{
		Activity: []Item{
			{Email: "current@example.invalid", UserID: "current", Workspace: "shared", State: "verified"},
			{Email: "new@example.invalid", State: "available"},
		},
		local: []*record{
			{Item: Item{Email: "removed@example.invalid", UserID: "removed", Workspace: "shared", State: "removed", History: []Event{
				{Target: "cpa", Instance: instance, OperationID: "one", State: "accepted"},
				{Target: "cpa", Instance: instance, OperationID: "one", State: "deleted"},
				{Target: "cpa", Instance: instance, OperationID: "one", State: "deleted", Code: "LOCAL_REMOVED"},
			}}},
			{Item: Item{Email: "legacy@example.invalid", Workspace: "shared", State: "local_only", History: []Event{
				{State: "upload_unknown", Code: "LEGACY_UPLOAD_INTENT"},
				{State: "accepted", Code: "LEGACY_UPLOAD_SAVED"},
			}}},
			{Item: Item{Email: "partial@example.invalid", UserID: "incomplete", State: "accepted"}},
			{Item: Item{Workspace: "partial", State: "upload_unknown"}},
		},
	}
	got := make(map[[3]string]int)
	stock.VisitUploadIdentities(func(email, user, workspace string) {
		got[[3]string{email, user, workspace}]++
	})
	want := map[[3]string]int{
		{"current@example.invalid", "current", "shared"}: 1,
		{"removed@example.invalid", "removed", "shared"}: 1,
		{"legacy@example.invalid", "", ""}:               1,
		{"partial@example.invalid", "", ""}:              1,
	}
	if !maps.Equal(got, want) {
		t.Fatal("wrong vetoes or an incomplete identity escaped the stock", len(got))
	}
}

func TestVisitUploadIdentitiesFoldsOperations(t *testing.T) {
	event := func(state, code string) Event {
		return Event{Target: "sub2api", Instance: instance, OperationID: "first", State: state, Code: code}
	}
	dispatch := event("dispatching", "upload_intent")
	pending := event("upload_unknown", "upload_result_unknown")
	rejected := event("upload_failed", "upload_rejected")
	other := rejected
	other.Target = "cpa"
	moved := rejected
	moved.Instance = "https://new.invalid"
	another := rejected
	another.OperationID = "second"
	newer := rejected
	newer.Generation++
	newerSave := event("accepted", "remote_accepted")
	newerSave.Generation = newer.Generation
	otherBinding := rejected
	otherBinding.Binding = "another-binding"
	for _, tc := range []struct {
		name   string
		events []Event
		want   bool
	}{
		{"claim", []Event{event("claimed", "CLAIMED")}, false},
		{"probe", []Event{event("claimed", "quality_probe_blocked")}, false},
		{"existing", []Event{event("existing", "remote_exists")}, false},
		{"quarantine-before-send", []Event{event("claimed", "CLAIMED"), event("quarantined", "identity_conflict")}, false},
		{"quarantine-after-send", []Event{dispatch, event("quarantined", "identity_conflict")}, true},
		{"quarantine-unclear", []Event{dispatch, event("quarantined", "response_lost")}, true},
		{"quarantine-refusal", []Event{dispatch, event("quarantined", "upload_rejected")}, false},
		{"unsent", []Event{dispatch, event("available", "upload_unsent")}, false},
		{"rejected", []Event{dispatch, rejected}, false},
		{"resolved-refusal", []Event{dispatch, pending, rejected}, false},
		{"current-refusal", []Event{dispatch, event("available", "management_forbidden")}, false},
		{"obsolete-refusal", []Event{dispatch, event("quarantined", "management_denied"), event("available", "management_denied")}, true},
		{"dispatching", []Event{dispatch}, true},
		{"unknown", []Event{dispatch, pending}, true},
		{"other-operation", []Event{dispatch, another}, true},
		{"other-target", []Event{dispatch, other}, true},
		{"other-instance", []Event{dispatch, moved}, true},
		{"other-generation", []Event{dispatch, newer}, true},
		{"other-binding", []Event{dispatch, pending, otherBinding}, true},
		{"later-generation-saved", []Event{dispatch, rejected, newerSave, event("deleted", "cleanup_accepted")}, true},
		{"another-intent", []Event{dispatch, rejected, dispatch}, true},
		{"prior-instance-refused", []Event{moved, event("accepted", "remote_accepted")}, true},
		{"interleaved", []Event{dispatch, another, rejected}, false},
		{"saved-before-rejection", []Event{event("accepted", "remote_accepted"), another}, true},
		{"verified", []Event{event("verified", "remote_verified")}, true},
		{"quota-pending", []Event{event("quota_pending", "remote_quota_pending")}, true},
		{"legacy-intent", []Event{{State: "upload_unknown", Code: "LEGACY_UPLOAD_INTENT"}}, true},
		{"legacy-saved", []Event{{State: "accepted", Code: "LEGACY_UPLOAD_SAVED"}}, true},
		{"legacy-refresh-only", []Event{{State: "quarantined", Code: "LEGACY_REFRESH_INTENT"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stock := TargetStock{Activity: []Item{{Email: "fixture@example.invalid", State: "local_only", History: tc.events}}}
			calls := 0
			stock.VisitUploadIdentities(func(string, string, string) { calls++ })
			if calls > 1 || (calls == 1) != tc.want {
				t.Fatalf("visits=%d, want blocked=%v", calls, tc.want)
			}
		})
	}
}
