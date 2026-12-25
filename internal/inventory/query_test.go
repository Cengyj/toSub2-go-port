package inventory

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func acquireQuery(t *testing.T, r *Repository, item Item) *QueryLease {
	t.Helper()
	lease, err := r.AcquireQuery(t.Context(), item.ID, item.Revision, item.Generation)
	if err != nil {
		t.Fatal("query acquisition failed", err)
	}
	t.Cleanup(lease.Release)
	return lease
}

func TestQueryLeaseExcludesMutationsUntilRelease(t *testing.T) {
	for _, source := range []string{"sub2api", "cpa"} {
		t.Run(source, func(t *testing.T) {
			r, protector := setup(t)
			file := wrapped(account(1))
			if source == "cpa" {
				file = File{Name: "cpa.json", Data: raw(native(1))}
			}
			batch, err := r.Import(t.Context(), "query-import", []File{file})
			if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
				t.Fatal("fixture import failed", err)
			}
			item, err := r.Get(t.Context(), batch.Results[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			beforeItem, err := os.ReadFile(r.itemPath(item.ID))
			if err != nil {
				t.Fatal(err)
			}
			beforeMaterial, err := os.ReadFile(r.materialPath(item.ID, item.Generation))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			lease, err := r.AcquireQuery(ctx, item.ID, item.Revision, item.Generation)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(lease.Release)
			peer := New(filepath.Dir(filepath.Dir(r.root)), protector)
			if _, err := peer.AcquireQuery(t.Context(), item.ID, 0, 0); !errors.Is(err, ErrConflict) {
				t.Fatal("independent repository bypassed query ownership", err)
			}
			if changes, err := peer.Remove(t.Context(), []Selection{{ID: item.ID, Revision: item.Revision}}); err != nil || len(changes) != 1 || changes[0].Code != ErrConflict.Error() {
				t.Fatal("removal did not stop before its intent", changes, err)
			}
			if changes, err := peer.Activate(t.Context(), []Selection{{ID: item.ID, Revision: item.Revision}}, false); err != nil || len(changes) != 1 || changes[0].Code != ErrConflict.Error() {
				t.Fatal("activation bypassed the query lease", changes, err)
			}
			if _, err := peer.ClaimSelected(t.Context(), "cpa", instance, 1, 1, "query-claim", Selection{ID: item.ID, Revision: item.Revision}); !errors.Is(err, ErrConflict) {
				t.Fatal("upload claim bypassed query ownership", err)
			}
			reimport, err := peer.Import(t.Context(), "query-reimport", []File{file})
			if err != nil || len(reimport.Results) != 1 || reimport.Results[0].Status != "save_pending" || reimport.Results[0].Code != "CONCURRENT_OPERATION" {
				t.Fatal("reimport did not report the owned material", err, reimport.Results)
			}
			if err := lease.Validate(); err != nil {
				t.Fatal("rejected operations invalidated the original query", err)
			}
			cancel()
			if !errors.Is(lease.Validate(), context.Canceled) || lease.Material().ID != "" {
				t.Fatal("cancelled lease retained usable material")
			}
			if _, err := peer.AcquireQuery(t.Context(), item.ID, 0, 0); !errors.Is(err, ErrConflict) {
				t.Fatal("cancellation prematurely released ownership", err)
			}
			afterItem, _ := os.ReadFile(r.itemPath(item.ID))
			afterMaterial, _ := os.ReadFile(r.materialPath(item.ID, item.Generation))
			if !bytes.Equal(beforeItem, afterItem) || !bytes.Equal(beforeMaterial, afterMaterial) {
				t.Fatal("query or rejected mutation modified the committed item/material")
			}
			lease.Release()
			lease.Release()
			if change := removeItem(t, peer, item); change.Code != "LOCAL_REMOVED" {
				t.Fatal("ownership remained after release", change)
			}
		})
	}
}

func TestQueryLeaseExcludesProcessClaim(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 1)
	lease := acquireQuery(t, r, item)
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestClaimProcessHelper$", "-test.timeout=30s")
	command.Env = append(os.Environ(), "TOSUB2_INVENTORY_TEST_ROOT="+filepath.Dir(filepath.Dir(r.root)), "TOSUB2_INVENTORY_TEST_SELECTION="+item.ID)
	command.Stdin = bytes.NewReader([]byte("1"))
	output, err := command.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("CHILD_BUSY")) {
		t.Fatalf("independent process bypassed query lease: %s %v", output, err)
	}
	if err := lease.Validate(); err != nil {
		t.Fatal("rejected peer claim changed query identity", err)
	}
}

func TestQueryLeaseSnapshotsAreDetachedAndPrivate(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 1)
	lease := acquireQuery(t, r, item)
	material := lease.Material()
	want := lease.Material()
	material.Source[0], material.Current[0] = 'x', 'x'
	if len(material.Container) != 0 {
		material.Container[0] = 'x'
	}
	copy := lease.Item()
	copy.Compatible[0] = "changed"
	copy.History[0].Code = "changed"
	if !sameMaterial(want, lease.Material()) || !reflect.DeepEqual(item, lease.Item()) || lease.Validate() != nil {
		t.Fatal("caller mutation changed leased material or metadata")
	}
	if string(raw(lease)) != "{}" {
		t.Fatal("private query lease was serialized")
	}
	if lease.AuthorizationRevision() != QueryRevision(item) {
		t.Fatal("lease and public authorization revision differ")
	}
}

func TestQueryLeaseStateAdmission(t *testing.T) {
	cases := []struct{ state, code, reason string }{
		{"pending", "fixture", ""}, {"paused", "fixture", ""}, {"available", "fixture", ""},
		{"local_only", "fixture", ""}, {"needs_update", "refresh_rejected", ""},
		{"accepted", "fixture", ""}, {"verified", "fixture", ""}, {"quota_pending", "fixture", ""},
		{"existing", "fixture", ""}, {"deleted", "fixture", ""},
		{"upload_unknown", "fixture", ""}, {"delete_unknown", "fixture", ""},
		{"quarantined", "management_denied", ""}, {"quarantined", "LEGACY_UPLOAD_INTENT", ""},
		{"save_pending", "fixture", "authorization_unavailable"}, {"claimed", "fixture", "busy"},
		{"dispatching", "fixture", "busy"}, {"deleting", "fixture", "busy"},
		{"refreshing", "fixture", "recovery_pending"}, {"refresh_unknown", "fixture", "recovery_pending"},
		{"refresh_save_pending", "fixture", "recovery_pending"},
		{"quarantined", "IDENTITY_CONFLICT", "invalid_credentials"},
		{"quarantined", "LEGACY_REFRESH_INTENT", "recovery_pending"},
		{"unknown-future-state", "fixture", "authorization_unavailable"},
	}
	for _, test := range cases {
		t.Run(test.state+"/"+test.code, func(t *testing.T) {
			r, _ := setup(t)
			item := importItem(t, r, 1)
			rec, err := r.load(t.Context(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			item, err = r.save(t.Context(), rec, test.state, test.code)
			if err != nil {
				t.Fatal(err)
			}
			if reason := QueryUnavailableReason(item); reason != test.reason {
				t.Fatalf("public capability: got %q want %q", reason, test.reason)
			}
			lease, err := r.AcquireQuery(t.Context(), item.ID, 0, 0)
			if test.reason == "" {
				if err != nil {
					t.Fatal("confirmed local grant refused", err)
				}
				lease.Release()
			} else if !errors.Is(err, ErrConflict) {
				t.Fatal("unconfirmed/busy local grant admitted", err)
			}
		})
	}
}

func TestQueryLeaseCASExpiryAndRemoval(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 1)
	for _, selection := range [][2]int64{{item.Revision + 1, item.Generation}, {item.Revision, item.Generation + 1}, {-1, 0}, {0, -1}} {
		lease, err := r.AcquireQuery(t.Context(), item.ID, selection[0], selection[1])
		if lease != nil || err == nil {
			t.Fatal("stale/invalid selection admitted")
		}
	}
	lease := acquireQuery(t, r, item)
	lease.Release()
	if _, err := r.AcquireQuery(t.Context(), "../invalid", 0, 0); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid identity accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.AcquireQuery(ctx, item.ID, 0, 0); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled acquisition accepted", err)
	}
	if _, err := NewMetadata(filepath.Dir(filepath.Dir(r.root))).AcquireQuery(t.Context(), item.ID, 0, 0); !errors.Is(err, ErrUnavailable) {
		t.Fatal("metadata-only repository exposed grant", err)
	}
	rec, err := r.load(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Item.ExpiresAt = time.Now().Add(-time.Minute)
	if err := r.writeRecord(t.Context(), r.itemPath(item.ID), rec); err != nil {
		t.Fatal(err)
	}
	if QueryUnavailableReason(rec.Item) != "authorization_expired" {
		t.Fatal("expired authorization was advertised as available")
	}
	if _, err := r.AcquireQuery(t.Context(), item.ID, 0, 0); !errors.Is(err, ErrConflict) {
		t.Fatal("expired authorization acquired", err)
	}
	if change := removeItem(t, r, rec.Item); change.Code != "LOCAL_REMOVED" {
		t.Fatal(change)
	}
	if _, err := r.AcquireQuery(t.Context(), item.ID, 0, 0); !errors.Is(err, ErrNotFound) {
		t.Fatal("removed material acquired", err)
	}
}

func TestQueryLeaseValidatesLiveBindingAndMaterial(t *testing.T) {
	for _, change := range []string{"revision", "generation", "fingerprint", "owner", "state", "operation", "material", "material_missing", "legacy_refresh", "legacy_refresh_corrupt"} {
		t.Run(change, func(t *testing.T) {
			r, _ := setup(t)
			item := importItem(t, r, 1)
			lease := acquireQuery(t, r, item)
			rec, err := r.load(t.Context(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch change {
			case "material":
				material := lease.Material()
				material.Name = "replaced-generation.json"
				err = r.registry.WriteJSON(t.Context(), r.materialPath(item.ID, item.Generation), materialPurpose, item.ID, material.OperationID, material)
			case "material_missing":
				err = os.Remove(r.materialPath(item.ID, item.Generation))
			case "legacy_refresh", "legacy_refresh_corrupt":
				key := hashParts("refresh", "private-synthetic-refresh-0001")
				intent := legacyUploadIntent{Schema: 1, Reference: key, At: time.Now(), Operation: "legacy-query-test"}
				if change == "legacy_refresh_corrupt" {
					intent.Reference = "wrong"
				}
				err = r.writeRecord(t.Context(), r.legacyRefreshPath(key), intent)
			default:
				switch change {
				case "revision":
					rec.Item.Revision++
				case "generation":
					rec.Item.Generation++
				case "fingerprint":
					rec.Fingerprint = hashParts("replaced")
				case "owner":
					rec.Item.Email = "other@example.invalid"
				case "state":
					rec.Item.State = "paused"
				case "operation":
					rec.Item.OperationID = "different-operation"
				}
				err = r.writeRecord(t.Context(), r.itemPath(item.ID), rec)
			}
			if err != nil {
				t.Fatal(err)
			}
			if lease.Validate() == nil {
				t.Fatal("out-of-band authorization change accepted", change)
			}
		})
	}
}

func TestQueryLeaseChecksLegacyRefreshButAllowsUploadEvidence(t *testing.T) {
	for _, evidence := range []string{"refresh", "confirmed_refresh", "upload"} {
		t.Run(evidence, func(t *testing.T) {
			r, _ := setup(t)
			item := importItem(t, r, 1)
			key := hashParts("refresh", "private-synthetic-refresh-0001")
			path := r.legacyRefreshPath(key)
			intent := legacyUploadIntent{Schema: 1, Reference: key, At: time.Now(), Confirmed: evidence != "refresh"}
			if evidence == "upload" {
				path = r.legacyUploadPath(key)
			} else {
				intent.Operation = "query-refresh"
			}
			if err := r.writeRecord(t.Context(), path, intent); err != nil {
				t.Fatal(err)
			}
			lease, err := r.AcquireQuery(t.Context(), item.ID, 0, 0)
			if evidence == "upload" {
				if err != nil {
					t.Fatal("upload ownership incorrectly blocked a local read", err)
				}
				lease.Release()
			} else if !errors.Is(err, ErrConflict) {
				t.Fatal("legacy rotation evidence was ignored", err)
			}
		})
	}
}

func TestQueryLeaseMetadataCommitAdvancesOnlyConfirmedCheckpoint(t *testing.T) {
	for _, outcome := range []string{"saved", "uncertain", "identity_changed", "cancelled"} {
		t.Run(outcome, func(t *testing.T) {
			r, _ := setup(t)
			item := importItem(t, r, 1)
			lease := acquireQuery(t, r, item)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if outcome == "cancelled" {
				cancel()
			}
			called := false
			err := lease.withCurrent(ctx, func(rec record) error {
				called = true
				rec.Item.Plan = "pro"
				rec.Item.Revision++
				if outcome == "identity_changed" {
					rec.Item.Generation++
				}
				if err := r.writeRecord(ctx, r.itemPath(item.ID), rec); err != nil {
					return err
				}
				if outcome == "uncertain" {
					return ErrUncertain
				}
				return nil
			})
			switch outcome {
			case "saved":
				if err != nil || lease.Validate() != nil || lease.Item().Revision != item.Revision+1 || lease.Item().Plan != "pro" || lease.AuthorizationRevision() != QueryRevision(item) || !reflect.DeepEqual(lease.Item().History, item.History) {
					t.Fatal("confirmed metadata commit changed authorization or lost lease", err)
				}
			case "uncertain":
				if !errors.Is(err, ErrUncertain) || !errors.Is(lease.Validate(), ErrConflict) {
					t.Fatal("uncertain metadata was adopted", err)
				}
			case "identity_changed":
				if !errors.Is(err, ErrConflict) || !errors.Is(lease.Validate(), ErrConflict) {
					t.Fatal("metadata commit adopted a different authorization", err)
				}
			case "cancelled":
				if !errors.Is(err, context.Canceled) || called || lease.Validate() != nil {
					t.Fatal("cancelled commit ran or invalidated independent lease", err)
				}
			}
		})
	}
}

func TestQueryLeaseReleaseWaitsForCommitBoundary(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 1)
	lease := acquireQuery(t, r, item)
	entered, finish := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- lease.withCurrent(t.Context(), func(record) error {
			close(entered)
			<-finish
			return nil
		})
	}()
	<-entered
	released := make(chan struct{})
	go func() { lease.Release(); close(released) }()
	<-lease.Context().Done()
	if _, err := r.AcquireQuery(t.Context(), item.ID, 0, 0); !errors.Is(err, ErrConflict) {
		t.Fatal("release ended ownership while commit was still active", err)
	}
	close(finish)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled commit boundary succeeded", err)
	}
	<-released
	next := acquireQuery(t, r, item)
	next.Release()
}

func TestQueryRevisionAndHistoryMetadataReads(t *testing.T) {
	r, protector := setup(t)
	item := importItem(t, r, 1)
	want := QueryRevision(item)
	copy := item
	copy.Revision++
	copy.State, copy.Plan, copy.OperationID, copy.Target, copy.Binding = "paused", "pro", "metadata-change", "cpa", "metadata-binding"
	copy.ExpiresAt = time.Now()
	if QueryRevision(copy) != want {
		t.Fatal("metadata or queue change invalidated authorization revision")
	}
	copy.Generation++
	if QueryRevision(copy) == want {
		t.Fatal("new generation reused authorization revision")
	}
	copy = item
	copy.Workspace += "-other"
	if QueryRevision(copy) == want || QueryRevision(Item{}) != "" {
		t.Fatal("revision omitted identity or accepted an empty item")
	}
	reads := protector.openCalls.Load()
	subject, err := r.QuerySubject(t.Context(), item.ID)
	if err != nil || subject.AuthorizationRevision != want || subject.Item.History != nil || protector.openCalls.Load() != reads {
		t.Fatal("metadata lookup decrypted material or lost revision", err)
	}
	if change := removeItem(t, r, item); change.Code != "LOCAL_REMOVED" {
		t.Fatal(change)
	}
	retained, err := r.QueryRetainedIDs(t.Context())
	if err != nil || !slices.Contains(retained, item.ID) || protector.openCalls.Load() != reads {
		t.Fatal("removed identity lost history or material was decrypted", err)
	}
	if err := os.WriteFile(r.itemPath(strings.Repeat("f", 64)), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if ids, err := r.QueryRetainedIDs(t.Context()); err == nil || ids != nil {
		t.Fatal("damaged inventory was reported as a shorter retained set")
	}
}

func TestQueryLeaseOnlyReadsAndReleasesAfterStorageFailure(t *testing.T) {
	r, protector := setup(t)
	item := importItem(t, r, 1)
	var writes atomic.Int64
	r.writeFile = func(context.Context, string, []byte) error {
		writes.Add(1)
		return errors.New("query writes forbidden")
	}
	protector.failOpen.Store(true)
	if lease, err := r.AcquireQuery(t.Context(), item.ID, 0, 0); err == nil || lease != nil {
		t.Fatal("unreadable protected material acquired")
	}
	protector.failOpen.Store(false)
	lease := acquireQuery(t, r, item)
	if err := lease.Validate(); err != nil || writes.Load() != 0 {
		t.Fatal("query mutated data or failed to release a rejected acquisition", err)
	}
}
