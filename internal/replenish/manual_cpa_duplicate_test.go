package replenish

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestManualCPAUploadStaysExcludedAfterFileDeletion(t *testing.T) {
	for _, alias := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-email", true: "same-member-new-email"}[alias], func(t *testing.T) {
			f := newMixedSourceFixture(t, "cpa", AccountsFirst, 1, 0, 1, 1, 3)
			candidate := f.accounts.candidates[0]
			// The optional login issues different tokens. Only the member and
			// workspace are necessarily identical to the manual transfer.
			manual := mixedSourceMaterial("manual-owner")
			old := manual["credentials"].(map[string]any)
			next := f.accounts.material[candidate.SourceID]["credentials"].(map[string]any)
			old["chatgpt_user_id"], old["chatgpt_account_id"] = next["chatgpt_user_id"], next["chatgpt_account_id"]
			if !alias {
				old["email"] = candidate.Email
			}
			file, err := cpa.BuildAuthFile(manual)
			if err != nil {
				t.Fatal(err)
			}
			upstream := f.upstream
			var manualWrites, originalReads atomic.Int32
			var proxy404 atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				name := r.URL.Query().Get("name")
				switch r.Method + " " + r.URL.Path {
				case "GET /v0/management/auth-files/download":
					if name != file.Filename {
						t.Error("manual upload checked a different filename")
					}
					r.URL.Path = "/v8/management/credentials/download"
				case "POST /v0/management/auth-files":
					manualWrites.Add(1)
					var body map[string]any
					if name != file.Filename || json.NewDecoder(r.Body).Decode(&body) != nil || body["email"] != old["email"] {
						t.Error("manual upload changed the selected account")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if marker, _ := body["note"].(string); !inventory.ValidProjectMarker(marker) {
						t.Error("manual upload omitted its project marker")
					}
					upstream.mu.Lock()
					upstream.files[name] = body
					upstream.hidden[body["email"].(string)] = true
					upstream.mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
					return
				case "GET /v8/management/credentials/download":
					if name == file.Filename {
						originalReads.Add(1)
						if proxy404.Load() {
							http.NotFound(w, r)
							return
						}
					}
				}
				upstream.serve(t, w, r)
			}))
			t.Cleanup(server.Close)
			cfg := cpa.Config{BaseURL: server.URL, APIKey: "fixture-cpa"}
			f.x.c.BaseURL = server.URL
			f.x.c.Adapter, err = remote.NewCPA(cfg)
			if err != nil {
				t.Fatal(err)
			}
			attempted, uploadErr, receiptErr := application.UploadCPAAccount(t.Context(), f.x.repo, cfg, manual, file, nil)
			if !attempted || uploadErr != nil || receiptErr != nil || manualWrites.Load() != 1 {
				t.Fatal("manual CPA transfer did not settle once", attempted, uploadErr, receiptErr)
			}
			f.reopenAccounts(t)
			for _, unavailable := range []bool{false, true} {
				proxy404.Store(unavailable)
				before, prepared := originalReads.Load(), f.accounts.preparationCount()
				run := f.accountAction(t, "auto-maintain")
				f.assertWrites(t, run, nil, 0)
				if originalReads.Load() != before || run.Pending != 0 || f.accounts.beforeSend[candidate.Email] != 0 {
					t.Fatal("local history unexpectedly depended on a remote file read")
				}
				if starts := f.accounts.preparationCount() - prepared; starts > 1 || !alias && starts != 0 {
					t.Errorf("unexpected login count with a reserved manual owner: starts=%d proxy404=%t", starts, unavailable)
				}
			}
			// Removing a bad account must not cause automatic replacement.
			upstream.mu.Lock()
			delete(upstream.files, file.Filename)
			upstream.mu.Unlock()
			proxy404.Store(false)
			before, prepared := originalReads.Load(), f.accounts.preparationCount()
			run := f.accountAction(t, "auto-maintain")
			f.assertWrites(t, run, nil, 0)
			if originalReads.Load() != before || manualWrites.Load() != 1 ||
				!alias && f.accounts.preparationCount() != prepared || f.accounts.beforeSend[candidate.Email] != 0 {
				t.Fatal("remote deletion released a locally confirmed upload")
			}
		})
	}
}

// A manual CPA transfer can complete after the last observation but before
// the account lease is acquired. Its receipt must win even if hidden forever.
func TestLocalUploadCPAChecksNewManualReceiptInsideLease(t *testing.T) {
	for _, target := range []string{"cpa", "sub2api"} {
		t.Run(target, func(t *testing.T) {
			testLateManualCPAReceipt(t, target)
		})
	}
}

func testLateManualCPAReceipt(t *testing.T, target string) {
	f := newMixedSourceFixture(t, target, AccountsFirst, 1, 0, 1, 1, 3)
	hooks := f.x.svc.deps.AccountSource
	acquire := hooks.Acquire
	var submitted int
	hooks.Acquire = func(ctx context.Context, q AccountSourceRequest, p AccountPreparation) (*AccountGrantLease, error) {
		lease, err := acquire(ctx, q, p)
		if err != nil {
			return nil, err
		}
		start := lease.BeforeSend
		lease.BeforeSend = func(ctx context.Context) error {
			a := mixedSourceMaterial("account-00")
			file, err := cpa.BuildAuthFile(a)
			if err != nil {
				return err
			}
			if _, err := f.x.repo.ProjectUploadMarker(ctx, "cpa", f.x.c.BaseURL, a, file.Filename); err != nil {
				return err
			}
			done, err := f.x.repo.StartProjectUpload(ctx, "cpa", f.x.c.BaseURL, a, file.Filename)
			if err != nil {
				return err
			}
			if err := done(inventory.LegacyUploadSaved); err != nil {
				return err
			}
			submitted++
			return start(ctx)
		}
		return lease, nil
	}
	run := f.accountAction(t, "auto-maintain")
	f.assertWrites(t, run, nil, 0)
	if submitted != 1 || len(f.accounts.completed) != 1 || f.accounts.completed[0].Outcome != "not_sent" || run.Pending != 0 || run.AccountAttempts[0].TransferPending {
		t.Fatal("new manual receipt did not settle the unsent automatic transfer")
	}
}
