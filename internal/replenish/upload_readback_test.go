package replenish

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
	remote "tosub2-go-port/internal/inventoryremote"
)

func TestCPALostCreateReadsOnlyTheOriginalFileAndEndsRound(t *testing.T) {
	for _, name := range []string{"bound grant", "changed grant", "interrupted readback"} {
		confirmed, pending, result := 0, 1, "upload_result_unknown"
		if name != "changed grant" {
			confirmed, pending, result = 1, 0, "remote_binding_confirmed"
		}
		t.Run(name, func(t *testing.T) {
			x := setup(t)
			x.add(t, 2, true)
			const path = "/v8/management/credentials"
			var file map[string]any
			var filename string
			var observations, creates, readbacks, deletes int
			op := newID()
			var checkpoint Run
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + path:
					observations++
					_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{}, "page": 1, "page_size": 100, "total": 0, "has_more": false, "observed_at": time.Now().UTC()})
				case "GET " + path + "/download":
					if file == nil {
						w.WriteHeader(http.StatusNotFound)
						_ = json.NewEncoder(w).Encode(map[string]string{"error": "file not found"})
						return
					}
					readbacks++
					if name == "interrupted readback" {
						if err := read(x.svc.runPath("cpa", op), &checkpoint); err != nil {
							t.Error(err)
						}
					}
					if r.URL.Query().Get("name") != filename {
						t.Error("readback used a different filename")
					}
					_ = json.NewEncoder(w).Encode(file)
				case "POST " + path:
					creates++
					if err := json.NewDecoder(r.Body).Decode(&file); err != nil {
						t.Error(err)
					}
					filename = r.URL.Query().Get("name")
					if name == "changed grant" {
						// Same filename, marker and identity, different material.
						file["access_token"] = "different-synthetic-grant"
					}
					w.WriteHeader(http.StatusBadGateway)
				default:
					if r.Method == http.MethodDelete {
						deletes++
					}
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			adapter, err := remote.NewCPA(cpa.Config{BaseURL: server.URL, APIKey: "fixture-cpa"})
			if err != nil {
				t.Fatal(err)
			}
			x.c.BaseURL, x.c.Adapter = server.URL, adapter
			for range 2 {
				run, err := x.svc.Act(t.Context(), "cpa", "execute", op, x.p.Revision, x.c.Revision)
				if err != nil {
					t.Fatal(err)
				}
				if creates != 1 || deletes != 0 || readbacks != 1 || observations != 2 || run.Code != result || run.Accepted != confirmed ||
					run.Dispatched != 1 || run.Pending != pending || len(run.Claims) != 1 || len(run.Results) != 1 ||
					run.Results[0].OperationID != run.Claims[0].OperationID || run.Results[0].Outcome != "unknown" || run.Results[0].HTTPStatus != http.StatusBadGateway ||
					run.UploadReadback == nil || run.UploadReadback.ClaimRef != run.Claims[0] || run.UploadReadback.Code != result || run.UploadReadback.CheckedAt.IsZero() ||
					(confirmed > 0 && run.UploadReadback.RemoteID != filename) {
					t.Fatalf("reads=%d/%d creates=%d deletes=%d code=%s accepted=%d pending=%d raw=%+v", observations, readbacks, creates, deletes, run.Code, run.Accepted, run.Pending, run.Results)
				}
				if confirmed > 0 {
					var cooldown time.Time
					if err := read(x.svc.path("cpa", "dispatch-time"), &cooldown); err != nil || !cooldown.Equal(run.UploadReadback.CheckedAt) {
						t.Fatal("confirmed readback failed to start cooldown", cooldown, err)
					}
					started := run
					started.Code, started.FinishedAt = "started", time.Time{}
					restored := x.svc.interrupted(started)
					if restored.Accepted != 1 || restored.Pending != 0 || restored.Results[0] != run.Results[0] || readbacks != 1 || creates != 1 {
						t.Fatal("durable readback and original response diverged", restored)
					}
				}
			}
			if name == "interrupted readback" {
				if len(checkpoint.Claims) != 1 || checkpoint.UploadReadback == nil || !checkpoint.UploadReadback.CheckedAt.IsZero() || len(checkpoint.Results) != 1 {
					t.Fatal("missing the original request checkpoint", checkpoint)
				}
				if err := commit(t.Context(), x.svc.runPath("cpa", op), checkpoint); err != nil {
					t.Fatal(err)
				}
				frozen, err := x.svc.Act(t.Context(), "cpa", "execute", op, x.p.Revision, x.c.Revision)
				if err != nil || len(frozen.Results) != 1 || frozen.Results[0] != checkpoint.Results[0] || frozen.Accepted != 1 || frozen.Pending != 0 || frozen.FinishedAt.IsZero() ||
					frozen.UploadReadback.ClaimRef != checkpoint.Claims[0] || creates != 1 || readbacks != 2 {
					t.Fatal("replay lost the original unanswered request", frozen, err)
				}
				if _, err := x.svc.Act(t.Context(), "cpa", "execute", op, x.p.Revision, x.c.Revision); err != nil || creates != 1 || readbacks != 2 {
					t.Fatal("completed readback replay reopened the target", err, creates, readbacks)
				}
			}
		})
	}
}
