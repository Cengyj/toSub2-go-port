package inventoryremote

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/sub2api"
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

func TestSubProjectMarkersFollowPerAccountWrites(t *testing.T) {
	ctx := t.Context()
	repo := inventory.New(t.TempDir(), nil)
	rows := []map[string]any{subRow(1, time.Now())}
	rows[0]["extra"].(map[string]any)[sub2api.ProjectMarkerField] = "foreign-marker"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts":
			subPage(t, w, r, rows)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/admin/accounts/1":
			sendJSON(w, map[string]any{"data": rows[0]})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/admin/accounts/1":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("invalid account update")
			}
			rows[0]["extra"], rows[0]["credentials"] = body["extra"], body["credentials"]
			sendJSON(w, map[string]any{"ok": true})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/accounts/batch":
			var body struct {
				Accounts []map[string]any `json:"accounts"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Accounts) != 1 {
				t.Error("invalid batch")
				return
			}
			newRow := body.Accounts[0]
			newRow["id"], newRow["schedulable"], newRow["status"], newRow["last_used_at"] = 2, true, "active", time.Now().UTC()
			rows = append(rows, newRow)
			sendJSON(w, map[string]any{"created": 1, "failed": 0})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	cfg := sub2api.Config{BaseURL: server.URL, APIKey: "fixture-admin"}
	application.TrackSub2GrantTransfers(repo, &cfg)
	accounts := []map[string]any{syntheticAccount(1), syntheticAccount(2)}
	for _, a := range accounts {
		a["credentials"].(map[string]any)["expires_at"] = time.Now().Add(time.Hour).Unix()
		a["extra"] = map[string]any{sub2api.ProjectMarkerField: "tosub2-upload-v1-" + strings.Repeat("0", 64)}
	}
	payload, err := sub2api.BuildUploadPayload(accounts, sub2api.UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = sub2api.New(cfg).Upload(ctx, payload); err != nil {
		t.Fatal(err)
	}
	adapter, _ := NewSub2API(cfg, sub2api.UploadOptions{})
	o, err := adapter.Observe(ctx, 0)
	if err != nil || len(o.Records) != 2 {
		t.Fatalf("readback: %v", err)
	}
	proofs, err := repo.ProjectUploads(ctx, "sub2api", server.URL)
	if err != nil || len(proofs) != 2 {
		t.Fatalf("marker count %d %v", len(proofs), err)
	}
	for _, ref := range proofs {
		matched := false
		for _, r := range o.Records {
			if r.ProjectMarker == ref.Marker {
				matched = r.Email == ref.Email && r.UserID == ref.UserID && r.AccountID == ref.AccountID && r.Binding == "" && r.State == Normal &&
					(r.RemoteID == "1" && ref.RemoteID == "1" || r.RemoteID == "2" && ref.RemoteID == "")
			}
		}
		if !matched {
			t.Fatal("local and remote account did not match their per-item marker")
		}
	}
}
