package inventory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestDirectorySnapshotSharesFiltersAndCountsWithList(t *testing.T) {
	r := publicListFixture(t, 100)
	for _, query := range []Query{
		{},
		{Source: "other"},
		{State: "paused"},
		{BatchID: "batch-1", Source: "public", State: "available", Search: " EXAMPLE.TEST "},
		{Search: "row-00001@example.test " + strings.Repeat("0", 63) + "2"},
	} {
		query.Page, query.PageSize = 1, 200
		page, err := r.List(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		query.Page, query.PageSize = 7, 1 // The combined directory owns pagination.
		directory, err := r.DirectorySnapshot(t.Context(), query)
		if err != nil || directory.Total != page.Total || directory.TotalAll != 90 ||
			!reflect.DeepEqual(directory.Counts, page.Counts) || directory.Items == nil {
			t.Fatal("directory filters or counts diverged from the inventory page", query, directory, err)
		}
		byID := func(a, b Item) int { return strings.Compare(a.ID, b.ID) }
		slices.SortFunc(page.Items, byID)
		slices.SortFunc(directory.Items, byID)
		if !reflect.DeepEqual(directory.Items, page.Items) {
			t.Fatal("directory changed public item capabilities or filtered membership", query)
		}
		for _, item := range directory.Items {
			if item.History != nil || !item.RemovedAt.IsZero() {
				t.Fatal("directory included history or a removed tombstone")
			}
		}
	}
}

func TestDirectoryCountRetainsValidationAndExcludesRemovedRows(t *testing.T) {
	r, protector := setup(t)
	first := importItem(t, r, 91)
	second := importItem(t, r, 92)
	if result := removeItem(t, r, second); result.Code != "LOCAL_REMOVED" {
		t.Fatal("fixture removal", result.Code)
	}
	opens := protector.openCalls.Load()
	protector.failOpen.Store(true)
	if total, err := r.DirectoryCount(t.Context()); err != nil || total != 1 || protector.openCalls.Load() != opens {
		t.Fatal("count merged live and removed rows or opened protected material", total, err)
	}
	if err := privatefile.Write(t.Context(), r.itemPath(first.ID), []byte("{")); err != nil {
		t.Fatal(err)
	}
	if total, err := r.DirectoryCount(t.Context()); err == nil || total != 0 {
		t.Fatal("unreadable inventory was reported as a successful count", total, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if total, err := r.DirectoryCount(ctx); !errors.Is(err, context.Canceled) || total != 0 {
		t.Fatal("count returned data after cancellation", total, err)
	}
	var absent *Repository
	if _, err := absent.DirectoryCount(t.Context()); !errors.Is(err, ErrUnavailable) {
		t.Fatal("unavailable repository was reported as an empty inventory", err)
	}
}

func TestDirectorySnapshotKeepsSameEmailIdentitiesWithoutOpeningMaterial(t *testing.T) {
	r, protector := setup(t)
	files := []File{}
	for _, workspace := range []string{"workspace-one", "workspace-two", "workspace-removed"} {
		account := opaqueImportAccount()
		account["account_id"] = workspace
		account["access_token"] = "private-directory-access-" + workspace
		account["refresh_token"] = "private-directory-refresh-" + workspace
		files = append(files, File{Data: raw(account)})
	}
	batch, err := r.Import(t.Context(), "directory-import", files)
	if err != nil || len(batch.Results) != 3 || batch.Status != "complete" {
		t.Fatal("fixture import", err)
	}
	for _, result := range batch.Results {
		if result.Status != "saved" {
			t.Fatal("same-email workspace was not independently imported", result)
		}
	}
	removed, err := r.Get(t.Context(), batch.Results[2].ID)
	if err != nil || removeItem(t, r, removed).Code != "LOCAL_REMOVED" {
		t.Fatal("fixture removal", err)
	}
	opens := protector.openCalls.Load()
	protector.failOpen.Store(true)
	directory, err := r.DirectorySnapshot(t.Context(), Query{Search: "original@example.invalid"})
	if err != nil || directory.Total != 2 || directory.TotalAll != 2 || len(directory.Items) != 2 ||
		protector.openCalls.Load() != opens {
		t.Fatal("directory opened material or merged independent same-email identities", directory.Total, err)
	}
	if directory.Items[0].ID == directory.Items[1].ID || directory.Items[0].Email != directory.Items[1].Email ||
		directory.Items[0].Workspace == directory.Items[1].Workspace {
		t.Fatal("directory did not retain the two workspace identities")
	}
	encoded, err := json.Marshal(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-directory-access-", "private-directory-refresh-", `"access_token"`, `"refresh_token"`, `"history"`} {
		if bytes.Contains(encoded, []byte(private)) {
			t.Fatal("directory exposed protected material or history", private)
		}
	}
	// A consumer may annotate a directory row, but cannot change repository
	// caches, later reads or the independent details history.
	row := directory.Items[0]
	directory.Items[0].Compatible[0] = "changed-by-caller"
	directory.Counts[row.State] = 0
	detail, err := r.Get(t.Context(), row.ID)
	if err != nil || len(detail.History) == 0 || detail.Compatible[0] == "changed-by-caller" {
		t.Fatal("directory projection shared mutable cached data", err)
	}
	again, err := r.DirectorySnapshot(t.Context(), Query{})
	if err != nil || again.Counts[row.State] < 1 || protector.openCalls.Load() != opens {
		t.Fatal("directory mutation affected a later read", err)
	}
}

func TestDirectorySnapshotRechecksIndependentReceiptAtSameRevision(t *testing.T) {
	r, _ := setup(t)
	item := importItem(t, r, 61)
	claim := take(t, r, "directory-receipt")
	intent := move(t, r, claim, Update{State: "dispatching", Code: "upload_intent", Binding: "local", Digest: hashParts("directory")})
	refused := move(t, r, intent, Update{State: "quarantined", Code: "management_forbidden"})
	before, err := os.ReadFile(r.itemPath(item.ID))
	if err != nil {
		t.Fatal(err)
	}
	first, err := r.DirectorySnapshot(t.Context(), Query{})
	if err != nil || len(first.Items) != 1 || first.Items[0].State != "quarantined" || !first.Items[0].Actions.RepeatUpload {
		t.Fatal("unconfirmed quarantine was released", err)
	}
	if _, err := r.publishReceipt(t.Context(), intent, Update{State: "accepted", Code: "remote_accepted", RemoteID: "42"}); err != nil {
		t.Fatal(err)
	}
	second, err := r.DirectorySnapshot(t.Context(), Query{})
	if err != nil || len(second.Items) != 1 || second.Items[0].State != "accepted" ||
		second.Items[0].Revision != refused.Revision || !second.Items[0].Actions.RepeatUpload ||
		second.Counts["accepted"] != 1 || second.Counts["available"] != 0 {
		t.Fatal("warm directory lost the independent upload receipt", err)
	}
	stale := Selection{ID: first.Items[0].ID, Revision: first.Items[0].Revision, ExpectedState: first.Items[0].State}
	if _, err := r.ClaimSelected(t.Context(), "cpa", instance, 1, 1, "directory-stale", stale); !errors.Is(err, SelectionError("state_conflict")) {
		t.Fatal("stale directory selection authorized an unreviewed repeat upload", err)
	}
	after, err := os.ReadFile(r.itemPath(item.ID))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("directory read changed the stored item", err)
	}
}

func TestDirectorySnapshotRejectsUnreadableOffFilterRecordsAndCancellation(t *testing.T) {
	r := publicListFixture(t, 20)
	query := Query{Search: "no-matches"}
	if directory, err := r.DirectorySnapshot(t.Context(), query); err != nil || directory.Total != 0 || directory.TotalAll != 18 || directory.Items == nil {
		t.Fatal("valid empty filter did not retain global counts", err)
	}
	path := r.itemPath(strings.Repeat("0", 63) + "2")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := privatefile.Write(t.Context(), path, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if directory, err := r.DirectorySnapshot(t.Context(), query); err == nil || directory.Items != nil || directory.Counts != nil {
		t.Fatal("corrupt off-filter entry was presented as an empty successful list", err)
	}
	if err := privatefile.Write(t.Context(), path, original); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if directory, err := r.DirectorySnapshot(ctx, Query{}); !errors.Is(err, context.Canceled) || directory.Items != nil || directory.Counts != nil {
		t.Fatal("canceled directory read returned partial data", err)
	}
	var absent *Repository
	if _, err := absent.DirectorySnapshot(t.Context(), Query{}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing repository was presented as an empty successful list", err)
	}
}
