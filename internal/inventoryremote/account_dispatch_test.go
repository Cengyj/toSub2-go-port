package inventoryremote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/inventory"
)

const accountMarkerFixture = "tosub2-upload-v1-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestAccountPreparerSeparatesProjectAndInventorySources(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    Adapter
		note string
	}{
		{"sub2api", &subTarget{}, "notes"},
		{"cpa", &cpaTarget{}, "note"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preparer, ok := tc.a.(AccountPreparer)
			if !ok {
				t.Fatal("missing account preparer")
			}
			account := syntheticAccount(1)
			d, err := preparer.PrepareAccount(account, "account-child-1", accountMarkerFixture)
			if err != nil || d.Source != DispatchSourceAccount || d.Binding != accountMarkerFixture || !validateDispatch(d) {
				t.Fatalf("account dispatch source or proof invalid: %v", err)
			}
			body, err := object(d.body)
			if err != nil || body[tc.note] != accountMarkerFixture || bindingPattern.MatchString(d.Binding) {
				t.Fatal("account upload acquired an inventory binding")
			}
			legacy, err := tc.a.Prepare(account, "inventory-child-1")
			if err != nil || legacy.Source != "" || !bindingPattern.MatchString(legacy.Binding) || !validateDispatch(legacy) {
				t.Fatal("existing inventory dispatch changed")
			}
			for _, source := range []string{"", "credentials", "unexpected"} {
				invalid := d
				invalid.Source = source
				if validateDispatch(invalid) {
					t.Fatal("project marker accepted under another source")
				}
			}
			legacy.Source = DispatchSourceAccount
			if validateDispatch(legacy) {
				t.Fatal("inventory marker accepted as an account proof")
			}
			for _, marker := range []string{"", "tosub2-upload-v1-invalid", bindingPrefix + strings.Repeat("a", 64)} {
				if _, err := preparer.PrepareAccount(account, "account-child-1", marker); !errors.Is(err, ErrIncompatible) {
					t.Fatal("unconfirmed account provenance accepted")
				}
			}
			if _, err := preparer.PrepareAccount(account, "invalid/operation", accountMarkerFixture); !errors.Is(err, ErrIncompatible) {
				t.Fatal("invalid operation accepted")
			}
			delete(account["credentials"].(map[string]any), "chatgpt_user_id")
			if _, err := preparer.PrepareAccount(account, "account-child-1", accountMarkerFixture); !errors.Is(err, ErrIncompatible) {
				t.Fatal("account source bypassed grant identity validation")
			}
		})
	}
}

func TestAccountSub2CreateRetainsSingleAttemptAndFreshFences(t *testing.T) {
	for _, mode := range []string{"saved", "duplicate_marker", "condition_changed", "before_send", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			var writes, inspections, fences atomic.Int32
			a := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/admin/accounts":
					var rows []map[string]any
					if mode == "duplicate_marker" || writes.Load() > 0 {
						row := subRow(9)
						row["notes"] = accountMarkerFixture
						rows = append(rows, row)
					}
					subPage(t, w, r, rows)
				case "/api/v1/admin/accounts/import/codex-session":
					writes.Add(1)
					var body map[string]any
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil || body["notes"] != accountMarkerFixture || body["update_existing"] != false {
						t.Error("account mutation lost its create-only project proof")
					}
					if mode == "unknown" {
						return // storage succeeded, acknowledgement lost
					}
					sendJSON(w, map[string]any{"code": 0, "data": map[string]any{
						"total": 1, "created": 1, "failed": 0, "updated": 0, "skipped": 0,
						"items": []any{map[string]any{"index": 1, "action": "created", "account_id": 9}},
					}})
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
				}
			})
			d, err := a.(AccountPreparer).PrepareAccount(syntheticAccount(1), "account-child-1", accountMarkerFixture)
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithObservationCheck(t.Context(), func(o Observation) error {
				inspections.Add(1)
				if !o.Complete {
					t.Error("incomplete final observation")
				}
				if mode == "condition_changed" {
					return errors.New("current demand no longer exists")
				}
				return nil
			})
			ctx = WithBeforeSend(ctx, func() error {
				fences.Add(1)
				if mode == "before_send" {
					return errors.New("policy changed")
				}
				return nil
			})
			id, err := a.Create(ctx, d)
			want := map[string]error{"duplicate_marker": ErrConflict, "condition_changed": ErrUnsent, "before_send": ErrUnsent, "unknown": ErrOutcomeUnknown}[mode]
			wantWrites := int32(0)
			if mode == "saved" || mode == "unknown" {
				wantWrites = 1
			}
			if !errors.Is(err, want) || writes.Load() != wantWrites || mode == "saved" && id != "9" {
				t.Fatalf("writes=%d, id=%q, err=%v", writes.Load(), id, err)
			}
			if mode != "duplicate_marker" && inspections.Load() != 1 || mode == "condition_changed" && fences.Load() != 0 {
				t.Fatal("creation skipped the current-condition boundary")
			}
			if mode == "unknown" {
				o, err := a.Observe(t.Context())
				if err != nil || len(o.Records) != 1 || o.Records[0].ProjectMarker != d.Binding || o.Records[0].Binding != "" || !o.IdentitiesRedacted {
					t.Fatal("lost-response readback lost project proof or invented inventory ownership")
				}
				if _, err := a.Create(t.Context(), d); !errors.Is(err, ErrConflict) || writes.Load() != 1 {
					t.Fatal("observed account marker did not prevent a second creation")
				}
			}
		})
	}
}

func TestAccountCPACreateUnknownReadbackAndNoOverwrite(t *testing.T) {
	for _, mode := range []string{"saved", "unknown", "occupied", "condition_changed", "before_send"} {
		t.Run(mode, func(t *testing.T) {
			var writes, inspections atomic.Int32
			var sent atomic.Value // []byte
			a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == credentialsPath && r.Method == http.MethodGet:
					cpaPage(w, r, []map[string]any{})
				case r.URL.Path == credentialsPath+"/download":
					if r.URL.Query().Get("name") != "member1@example.test.json" {
						t.Error("readback changed the original destination")
					}
					if body, ok := sent.Load().([]byte); ok {
						_, _ = w.Write(body)
					} else {
						w.WriteHeader(http.StatusNotFound)
						sendJSON(w, map[string]string{"error": "file not found"})
					}
				case r.URL.Path == credentialsPath && r.Method == http.MethodPost:
					writes.Add(1)
					var body map[string]any
					if r.URL.Query().Get("name") != "member1@example.test.json" || json.NewDecoder(r.Body).Decode(&body) != nil || body["note"] != accountMarkerFixture {
						t.Error("account upload lost original destination or proof")
					}
					encoded, _ := json.Marshal(body)
					sent.Store(encoded)
					if mode != "unknown" {
						sendJSON(w, map[string]string{"status": "ok"})
					}
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}).(*cpaTarget)
			d, err := a.PrepareAccount(syntheticAccount(1), "account-child-1", accountMarkerFixture)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "occupied" {
				sent.Store(d.body)
				d.PreviousUploads = map[string]string{d.Binding: d.Digest}
				if _, err := a.CreateManual(t.Context(), d); !errors.Is(err, ErrCPAFilenameConflict) || writes.Load() != 0 {
					t.Fatal("account source acquired a manual overwrite path")
				}
			}
			ctx := WithObservationCheck(t.Context(), func(o Observation) error {
				inspections.Add(1)
				if !o.Complete {
					t.Error("incomplete observation accepted")
				}
				if mode == "condition_changed" {
					return errors.New("gap closed")
				}
				return nil
			})
			ctx = WithBeforeSend(ctx, func() error {
				if mode == "before_send" {
					return errors.New("policy changed")
				}
				return nil
			})
			id, err := a.Create(ctx, d)
			want := map[string]error{"unknown": ErrOutcomeUnknown, "occupied": ErrCPAFilenameConflict, "condition_changed": ErrUnsent, "before_send": ErrUnsent}[mode]
			wantWrites := int32(0)
			if mode == "saved" || mode == "unknown" {
				wantWrites = 1
			}
			if !errors.Is(err, want) || writes.Load() != wantWrites || inspections.Load() != 1 || mode == "saved" && id != d.RemoteID {
				t.Fatalf("writes=%d inspections=%d id=%q err=%v", writes.Load(), inspections.Load(), id, err)
			}
			if mode == "unknown" {
				if found, err := a.ConfirmUpload(t.Context(), d.RemoteID, d.Binding, d.Digest); err != nil || !found || writes.Load() != 1 {
					t.Fatal("exact account receipt could not be confirmed", err)
				}
				file, _ := object(d.body)
				file["refresh_token"] = "synthetic-replaced-grant"
				body, _ := json.Marshal(file)
				sent.Store(body)
				if found, err := a.ConfirmUpload(t.Context(), d.RemoteID, d.Binding, d.Digest); err != nil || found || writes.Load() != 1 {
					t.Fatal("matching marker without exact payload confirmed another grant", err)
				}
				for _, remoteID := range []string{d.Binding + ".json", "../member1@example.test.json", "foreign.json"} {
					if found, err := a.ConfirmUpload(t.Context(), remoteID, d.Binding, d.Digest); found || !errors.Is(err, ErrIncompatible) {
						t.Fatal("account receipt accepted an unsupported filename")
					}
				}
			}
		})
	}
}

func TestAccountCPACreateChecksProjectMarkerWithoutCleanupAuthority(t *testing.T) {
	var writes, downloads atomic.Int32
	other := &cpaTarget{}
	prior, err := other.PrepareAccount(syntheticAccount(2), "account-child-2", accountMarkerFixture)
	if err != nil {
		t.Fatal(err)
	}
	row := cpaFile(2)
	row["name"], row["note"] = prior.RemoteID, prior.Binding
	a := cpaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case credentialsPath:
			if r.Method != http.MethodGet {
				writes.Add(1)
				t.Error("project marker collision reached mutation")
			}
			cpaPage(w, r, []map[string]any{row})
		case credentialsPath + "/download":
			downloads.Add(1)
			if r.URL.Query().Get("name") != prior.RemoteID {
				t.Error("project provenance read changed destination")
			}
			_, _ = w.Write(prior.body)
		case cpaUsagePath:
			forward(w, http.StatusOK, whamBody(2))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}).(*cpaTarget)
	d, err := a.PrepareAccount(syntheticAccount(1), "account-child-1", accountMarkerFixture)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Create(t.Context(), d); !errors.Is(err, ErrConflict) || !errors.Is(err, ErrUnsent) || writes.Load() != 0 || downloads.Load() != 1 {
		t.Fatal("account creation ignored project marker under ordinary context", err)
	}
	o, err := a.Observe(WithProjectSources(context.Background()))
	if err != nil || len(o.Records) != 1 {
		t.Fatal("project observation failed", err)
	}
	record := o.Records[0]
	if !inventory.ValidProjectMarker(record.ProjectMarker) || record.Binding != "" || record.CleanupProof != "" {
		t.Fatal("account marker acquired inventory cleanup evidence")
	}
	if err := a.Delete(t.Context(), record); !errors.Is(err, ErrNotOwned) || writes.Load() != 0 {
		t.Fatal("account project proof authorized inventory deletion")
	}
}
