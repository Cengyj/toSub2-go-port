package replenish

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/application"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/sub2api"
)

// The manual importer receives a real per-row receipt but the following
// management listing never includes that row. Automatic POSTs go through
// the regular create-only server, which counts writes independently.
func TestManualSub2UploadGuardsReplenishment(t *testing.T) {
	for _, mode := range []string{"created", "updated-recovery-failed", "lost", "refused", "marker-only", "other-instance", "pending-then-other-instance", "saved-then-rejected", "partly-saved", "confirmed-delete", "rejected-delete", "alias", "opaque-id"} {
		t.Run(mode, func(t *testing.T) {
			f := newMixedSourceFixture(t, "sub2api", AccountsFirst, 2, 0, 3, 1, 5)
			a, b := f.accounts.candidates[0], f.accounts.candidates[1]
			var posts atomic.Int32
			var automatic atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if automatic.Load() {
					f.upstream.serve(t, w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/accounts/import/codex-session" {
					t.Error("unexpected request")
					w.WriteHeader(400)
					return
				}
				n := posts.Add(1)
				var body map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil || body["update_existing"] != true {
					t.Error("expected manual sync")
				}
				if mode == "refused" || n == 2 && (mode == "partly-saved" || mode == "saved-then-rejected") {
					w.WriteHeader(400)
					return
				}
				if mode == "lost" || mode == "pending-then-other-instance" && n == 1 {
					fmt.Fprint(w, `{"code":0}`)
					return
				}
				action, created, updated := "created", 1, 0
				if mode == "updated-recovery-failed" {
					action, created, updated = "updated", 0, 1
				}
				fmt.Fprintf(w, `{"code":0,"data":{"total":1,"created":%d,"updated":%d,"skipped":0,"failed":0,"items":[{"index":1,"action":"%s","account_id":42}]}}`, created, updated, action)
			}))
			defer srv.Close()
			f.x.c.BaseURL = srv.URL
			cfg := sub2api.Config{BaseURL: srv.URL, APIKey: syntheticAdminKey}
			adapter, err := remote.NewSub2API(cfg, sub2api.UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			f.x.c.Adapter = adapter
			material := mixedSourceMaterial("account-00")
			if mode == "alias" {
				material["credentials"].(map[string]any)["email"] = "original@example.invalid"
			}
			upload := func(other bool, rows ...map[string]any) error {
				destination := cfg
				if other {
					second := httptest.NewServer(srv.Config.Handler)
					defer second.Close()
					destination.BaseURL = second.URL
				}
				application.TrackSub2GrantTransfers(f.x.repo, &destination)
				_, err := sub2api.New(destination).Upload(t.Context(), map[string]any{"accounts": rows})
				return err
			}
			if mode == "marker-only" {
				marker, err := f.x.repo.ProjectUploadMarker(t.Context(), "sub2api", srv.URL, material, "")
				if err != nil || marker == "" {
					t.Fatal("marker fixture", err)
				}
			} else {
				rows := []map[string]any{material}
				if mode == "partly-saved" {
					rows = append(rows, mixedSourceMaterial("account-01"))
				}
				err := upload(mode == "other-instance", rows...)
				fail := mode == "refused" || mode == "lost" || mode == "updated-recovery-failed" || mode == "pending-then-other-instance" || mode == "partly-saved"
				if (err != nil) != fail || posts.Load() == 0 {
					t.Fatal("unexpected manual outcome", posts.Load(), err != nil)
				}
				if mode == "saved-then-rejected" && upload(false, material) == nil {
					t.Fatal("second manual upload was not rejected")
				}
				if mode == "pending-then-other-instance" && upload(true, material) != nil {
					t.Fatal("other instance not available")
				}
			}
			expectedPosts := int32(1)
			switch mode {
			case "marker-only":
				expectedPosts = 0
			case "saved-then-rejected", "partly-saved", "pending-then-other-instance":
				expectedPosts = 2
			}
			if posts.Load() != expectedPosts {
				t.Fatal("incorrect manual request count", posts.Load())
			}
			if mode == "confirmed-delete" || mode == "rejected-delete" || mode == "opaque-id" {
				op := newID()
				at := time.Now().UTC().Add(time.Second)
				history := Run{Schema: 1, Target: "sub2api", Action: "delete-account", OperationID: op, RemoteID: "42", SelectedAt: at, At: at, FinishedAt: at.Add(time.Second), Code: "delete_confirmed", Cleaned: 1, CleanupDispatched: 1, ConfigRevision: f.x.c.Revision, CleanupResults: []CleanupResult{{RemoteID: "42", OperationID: op, ObservedAt: at, Outcome: "deleted", Code: "delete_confirmed", HTTPStatus: 200}}}
				if mode == "rejected-delete" {
					history.Code, history.Cleaned = "delete_rejected", 0
					row := &history.CleanupResults[0]
					row.Outcome, row.Code, row.HTTPStatus = "rejected", history.Code, 409
				}
				if err := commit(t.Context(), f.x.svc.selectedDeletionPath(srv.URL, "42"), op); err != nil {
					t.Fatal(err)
				}
				if err := commit(t.Context(), f.x.svc.runPath("sub2api", op), history); err != nil {
					t.Fatal(err)
				}
			}
			automatic.Store(true)
			f.reopenAccounts(t)
			if mode == "opaque-id" {
				owners, err := f.x.svc.accountOwners(t.Context(), &Run{Target: "sub2api"}, f.x.c, &roundObservation{summary: Summary{Records: []remote.Record{{RemoteID: "42"}}}})
				if err != nil || !owners.HasEmail(a.Email) {
					t.Fatal("visible original id must veto a create", err)
				}
				return
			}
			want := b
			if mode == "marker-only" || mode == "refused" || mode == "other-instance" || mode == "alias" {
				want = a
			}
			preview := f.accountAction(t, "preview")
			if len(preview.AccountPlan) != 1 || preview.AccountPlan[0] != want || f.accounts.preparationCount() != 0 {
				t.Error("incorrect or side-effecting preview")
			}
			run := f.accountAction(t, "auto-maintain")
			if mode == "alias" {
				f.assertWrites(t, run, nil, 0)
				if run.Dispatched != 0 || f.accounts.preparationCount() != 1 {
					t.Fatal("same member reached send")
				}
				return
			}
			f.assertWrites(t, run, []string{want.Email}, 1)
			if f.accounts.preparationCount() != 1 || run.Dispatched != 1 {
				t.Fatal("unexpected automatic work")
			}
		})
	}
}
