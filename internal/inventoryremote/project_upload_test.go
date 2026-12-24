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
		case "/v0/management/auth-files/download":
			w.WriteHeader(http.StatusNotFound)
			sendJSON(w, map[string]string{"error": "file not found"})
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
	cfg := cpa.Config{BaseURL: server.URL + "/v0/management", APIKey: "fixture-admin"}
	if sent, err, savedErr := application.UploadCPAAccount(ctx, repo, cfg, account, file, nil); !sent || err != nil || savedErr != nil {
		t.Fatal("project upload", sent, err, savedErr)
	}
	cfg.BaseURL = server.URL
	adapter, _ := NewCPA(cfg)
	if _, err = adapter.Observe(ctx); err != nil || downloads.Load() != 0 {
		t.Fatal("unrestricted statistics downloaded an ordinary account file")
	}
	o, err := adapter.Observe(WithProjectSources(ctx))
	if err != nil || len(o.Records) != 1 {
		t.Fatalf("readback: %v", err)
	}
	proofs, err := repo.ProjectUploads(ctx, "cpa", server.URL)
	row := o.Records[0]
	if err != nil || len(proofs) != 1 || row.ProjectMarker == "" || row.ProjectMarker != proofs[0].Marker || row.Binding != "" || row.RemoteID != proofs[0].RemoteID || row.Email != proofs[0].Email || row.UserID != proofs[0].UserID || row.AccountID != proofs[0].AccountID || row.State != Normal || row.CleanupProof != "" {
		t.Fatal("project readback failed or acquired cleanup authority")
	}
	listed := cpa.RemoteAuthFile{Filename: file.Filename, Note: row.ProjectMarker, Email: row.Email, AccountID: row.AccountID}
	if ok, err := application.MatchCPARepair(ctx, repo, server.URL, account, listed, row.Email, row.AccountID); err != nil || !ok {
		t.Fatal("monitor lost the project-owned email file", err)
	}
	foreign := inventory.New(t.TempDir(), nil)
	if ok, err := application.MatchCPARepair(ctx, foreign, server.URL, account, listed, row.Email, row.AccountID); err != nil || ok {
		t.Fatal("monitor accepted another project's upload", err)
	}
}

func TestScopedSubProjectMarkerDoesNotRevealCurrentIdentity(t *testing.T) {
	ctx := t.Context()
	repo := inventory.New(t.TempDir(), nil)
	rows := []map[string]any{subRow(1)}
	adapter := subFixture(t, func(w http.ResponseWriter, r *http.Request) {
		subPage(t, w, r, rows)
	})
	marker, err := repo.ProjectUploadMarker(ctx, "sub2api", adapter.(*subTarget).base, syntheticAccount(1), "1")
	if err != nil || marker == "" {
		t.Fatal("missing local upload proof", err)
	}
	rows[0]["notes"] = marker
	o, err := adapter.Observe(WithProjectSources(ctx))
	if err != nil || !o.Complete || len(o.Records) != 1 {
		t.Fatal("scoped project read", err)
	}
	r := o.Records[0]
	if r.ProjectMarker != marker || r.Binding != "" || r.UserID != "" || r.AccountID != "" || r.State != Unknown || r.CleanupProof != "" {
		t.Fatal("remote notes authorized an unverified grant")
	}
}
