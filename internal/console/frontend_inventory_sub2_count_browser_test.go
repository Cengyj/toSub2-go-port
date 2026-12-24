package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

// This regression crosses React, the production inventory handler, persisted
// receipts and the scoped account protocol. Status=error is excluded from the
// quantity target without turning it into proof authorizing remote deletion.
func testInventorySub2EligibleCountBrowser(t *testing.T) {
	assets := inventoryBrowserAssets(t, "inventory-sub2-count.jsx")
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "count-replacement")
	spare := importManualSub2Credential(t, s, "count-spare")
	var mu sync.Mutex
	rows := []map[string]any{scopedErrorAccount(1, "healthy-existing"), scopedErrorAccount(2, "rejected-existing")}
	rows[0]["status"], rows[0]["schedulable"] = "active", true
	rows[1]["status"], rows[1]["schedulable"] = "error", true
	var creates, deletes, externalAdds int
	var postedEmail string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("x-api-key") != fixtureScopedKey {
			t.Error("incorrect management key")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/admin/accounts":
			if r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "oauth" {
				t.Error("count must use the scoped OAuth list")
			}
			writeScopedList(w, rows...)
		case "POST " + scopedImportEndpoint:
			creates++
			var body struct {
				Notes          string
				Content        string
				GroupIDs       []int `json:"group_ids"`
				UpdateExisting *bool `json:"update_existing"`
			}
			var material map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Notes == "" || body.UpdateExisting == nil || *body.UpdateExisting ||
				!slices.Equal(body.GroupIDs, []int{7}) || json.Unmarshal([]byte(body.Content), &material) != nil {
				t.Error("invalid replacement create")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			postedEmail, _ = material["email"].(string)
			if postedEmail != item.Email && postedEmail != spare.Email {
				t.Error("replacement did not use selected local inventory")
			}
			row := scopedErrorAccount(3, "replacement")
			row["status"], row["schedulable"], row["notes"] = "active", true, body.Notes
			rows = append(rows, row)
			writeScopedReceipt(w, "created", 3)
		default:
			if r.Method == http.MethodDelete {
				deletes++
			}
			t.Error("unexpected target operation", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()
	if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
		t.Fatal(err)
	}
	p := replenish.DefaultPolicy()
	p.TargetCount, p.QuotaEnabled, p.ThresholdPercent, p.CooldownMinutes = 2, true, 15, 0
	p.ConfigRevision = s.inventoryConnection("sub2api").Revision
	response := frontendRequest(s, http.MethodPut, "/api/inventory/targets/sub2api/policy", p, "test")
	if response.Code != http.StatusOK {
		t.Fatal("policy setup", response.Code)
	}

	s.initializePoolMonitor()
	handler := s.Handler()
	var runs []replenish.Run
	inventoryBrowserScenario(t, assets, 1280, "light", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/counts" {
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Query().Get("change") {
			case "cleared-but-off":
				if creates != 0 || externalAdds != 0 || rows[1]["status"] != "error" {
					t.Error("unexpected error clearance order")
				}
				// Simulated response after a remote status correction. No
				// change to the scheduling switch is sent by the console.
				rows[1]["status"], rows[1]["schedulable"] = "active", false
			case "manual-add":
				if creates != 0 || externalAdds != 0 {
					t.Error("unexpected manual addition order")
				}
				row := scopedErrorAccount(4, "manually-added")
				row["status"], row["schedulable"] = "active", true
				rows = append(rows, row)
				externalAdds++
			case "manual-unavailable":
				if creates != 0 || externalAdds != 1 {
					t.Error("unexpected manual status change")
				}
				rows[len(rows)-1]["status"] = "error"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"creates": creates, "deletes": deletes, "manualAdds": externalAdds, "visible": len(rows)})
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/inventory/targets/sub2api/") {
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			var run replenish.Run
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil {
				t.Error("inventory action failed", r.URL.Path, reply.Code)
			} else {
				mu.Lock()
				runs = append(runs, run)
				mu.Unlock()
			}
			for name, values := range reply.Header() {
				w.Header()[name] = values
			}
			w.WriteHeader(reply.Code)
			_, _ = w.Write(reply.Body.Bytes())
			return
		}
		handler.ServeHTTP(w, r)
	}))
	mu.Lock()
	defer mu.Unlock()
	if creates != 1 || deletes != 0 || externalAdds != 1 {
		t.Fatalf("creates=%d deletes=%d manual additions=%d", creates, deletes, externalAdds)
	}
	var countPreview, postManualSatisfied, saved, repeated int
	for _, run := range runs {
		if run.Observation == nil {
			t.Fatal("missing count receipt", run.Action)
		}
		if run.Observation.CountBasis != "eligible_oauth_records" || run.Observation.Normal != 0 {
			t.Fatal("account status misrepresented grant health", run.Action)
		}
		if run.Action == "preview" && run.Planned == 1 && run.Trigger == "count_low" {
			countPreview++
		}
		if run.Action == "execute" && run.Accepted == 1 {
			saved++
			if run.InitialObservation.EligibleRecords == nil || *run.InitialObservation.EligibleRecords != 1 || run.Observation.EligibleRecords == nil || *run.Observation.EligibleRecords != 2 {
				t.Fatal("replacement did not close the actual count gap")
			}
		}
		if run.Action == "execute" && run.Dispatched == 0 && run.Code == "count_satisfied_quota_unsupported" {
			if saved == 0 {
				postManualSatisfied++
			} else {
				repeated++
			}
		}
	}
	if countPreview != 2 || postManualSatisfied != 1 || saved != 1 || repeated != 1 {
		t.Fatalf("preview gaps=%d manual satisfied=%d saved=%d repeated=%d", countPreview, postManualSatisfied, saved, repeated)
	}
	for _, stock := range []struct{ id, email string }{{item.ID, item.Email}, {spare.ID, spare.Email}} {
		current, err := s.inventory.Get(t.Context(), stock.id)
		if err != nil {
			t.Fatal(err)
		}
		want := "available"
		if stock.email == postedEmail {
			want = "accepted"
		}
		if current.State != want {
			t.Fatal("incorrect persisted inventory state", current.State, want)
		}
	}
}
