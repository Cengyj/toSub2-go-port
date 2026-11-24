package inventoryremote

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
)

func TestCPAProjectMarkerSurvivesOrdinaryUploadAndReading(t *testing.T) {
	repo := inventory.New(t.TempDir(), nil)
	account := syntheticAccount(1)
	file, err := cpa.BuildAuthFile(account)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v0/management/auth-files":
			if r.Method != http.MethodPost || r.URL.Query().Get("name") != file.Filename || json.NewDecoder(r.Body).Decode(&saved) != nil {
				t.Error("invalid credential upload")
			}
			sendJSON(w, map[string]any{"status": "ok"})
		case credentialsPath:
			row := cpaFile(1)
			row["name"], row["note"] = file.Filename, saved["note"]
			cpaPage(w, r, []map[string]any{row})
		case credentialsPath + "/download":
			downloads.Add(1)
			if r.URL.Query().Get("name") != file.Filename {
				t.Error("wrong remote file")
			}
			sendJSON(w, saved)
		case cpaUsagePath:
			forward(w, 200, whamBody(1))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	ctx := t.Context()
	if err = application.BeginCPAUpload(ctx, repo, server.URL+"/v0/management", account, &file); err != nil {
		t.Fatal(err)
	}
	cfg := cpa.Config{BaseURL: server.URL, APIKey: "fixture-admin"}
	if err = cpa.New(cfg).Upload(ctx, file); err != nil {
		t.Fatal(err)
	}
	adapter, _ := NewCPA(cfg)
	if _, err = adapter.Observe(ctx, 0); err != nil || downloads.Load() != 0 {
		t.Fatal("unrestricted statistics downloaded an ordinary account file")
	}
	o, err := adapter.Observe(WithProjectSources(ctx), 0)
	if err != nil || len(o.Records) != 1 {
		t.Fatalf("readback: %v", err)
	}
	proofs, err := repo.ProjectUploads(ctx, "cpa", server.URL)
	row := o.Records[0]
	if err != nil || len(proofs) != 1 || row.ProjectMarker == "" || row.ProjectMarker != proofs[0].Marker || row.Binding != "" || row.RemoteID != proofs[0].RemoteID || row.Email != proofs[0].Email || row.UserID != proofs[0].UserID || row.AccountID != proofs[0].AccountID || row.State != Normal || row.CleanupProof != "" {
		t.Fatal("project readback failed or acquired cleanup authority")
	}
}

func TestScopedSubProjectMarkerDoesNotRevealCurrentIdentity(t *testing.T) {
	ctx := t.Context()
	repo := inventory.New(t.TempDir(), nil)
	rows := []map[string]any{subRow(1)}
	adapter := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/admin/ops/account-availability" {
			sendJSON(w, subOps(rows, 0))
			return
		}
		subPage(t, w, r, rows)
	})
	marker, err := repo.ProjectUploadMarker(ctx, "sub2api", adapter.(*subTarget).base, syntheticAccount(1), "1")
	if err != nil || marker == "" {
		t.Fatal("missing local upload proof", err)
	}
	rows[0]["notes"] = marker
	o, err := adapter.Observe(WithProjectSources(ctx), 0)
	if err != nil || !o.Complete || len(o.Records) != 1 {
		t.Fatal("scoped project read", err)
	}
	r := o.Records[0]
	if r.ProjectMarker != marker || r.Binding != "" || r.UserID != "" || r.AccountID != "" || r.State != Unknown || r.CleanupProof != "" {
		t.Fatal("remote notes authorized an unverified grant")
	}
}
