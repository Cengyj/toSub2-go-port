package console

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/replenish"
	"tosub2-go-port/internal/sub2api"
)

func TestInventorySelectedRemoteDeleteRechecksProjectMarker(t *testing.T) {
	first := "tosub2-upload-v1-" + strings.Repeat("a", 64)
	second := "tosub2-upload-v1-" + strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, shown, current string
	}{
		{"changed", first, second},
		{"cleared", first, ""},
		{"added", "", first},
		{"unchanged", first, first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			var note atomic.Value
			var deletes atomic.Int32
			note.Store(tc.shown)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					if deletes.Load() > 0 {
						writeScopedList(w)
						return
					}
					row := scopedErrorAccount(42, "same-account-name")
					row["notes"] = note.Load()
					writeScopedList(w, row)
				case "DELETE /api/v1/admin/accounts/42":
					deletes.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":42,"status":"active"}}`))
				default:
					t.Error("unexpected request", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(target.Close)
			if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
				t.Fatal(err)
			}
			const path = "/api/inventory/targets/sub2api/"
			payload := map[string]any{"operationId": "list-before-delete", "policyRevision": 0, "configRevision": s.inventoryConnection("sub2api").Revision}
			reply := frontendRequest(s, http.MethodPost, path+"observe", payload, "test")
			var selected replenish.Run
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &selected) != nil || selected.Observation == nil || selected.Observation.SourceScope != replenish.SourceAll {
				t.Fatal("failed to observe selection under all sources", reply.Code)
			}
			status := frontendRequest(s, http.MethodGet, strings.TrimSuffix(path, "/"), nil, "test")
			if status.Code != http.StatusOK || strings.Contains(status.Body.String(), "tosub2-upload-v1-") || strings.Contains(status.Body.String(), "projectMarkerDigests") {
				t.Fatal("unexpected public observation", status.Code)
			}
			note.Store(tc.current)
			payload["operationId"], payload["remoteId"], payload["observedAt"] = "delete-selected-account", "42", selected.Observation.At
			reply = frontendRequest(s, http.MethodPost, path+"delete-account", payload, "test")
			var run replenish.Run
			if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &run) != nil || len(run.CleanupResults) != 1 {
				t.Fatal("missing deletion receipt", reply.Code)
			}
			if tc.shown != tc.current {
				if deletes.Load() != 0 || run.Code != "delete_account_unavailable" || run.CleanupDispatched != 0 || run.CleanupResults[0].Outcome != "not_sent" {
					t.Fatalf("marker changed: deletes=%d code=%s outcome=%s", deletes.Load(), run.Code, run.CleanupResults[0].Outcome)
				}
			} else if deletes.Load() != 1 || run.Code != "delete_confirmed" || run.Cleaned != 1 {
				t.Fatalf("marker matched: deletes=%d code=%s", deletes.Load(), run.Code)
			}
		})
	}
}

func TestInventorySelectedRemoteDelete(t *testing.T) {
	for _, test := range []struct {
		name, receipt, code      string
		status, cleaned, pending int
	}{
		{"confirmed", `{"code":0,"data":{"id":42,"status":"active"}}`, "delete_confirmed", 200, 1, 0},
		{"scope_or_permission", `{"code":404,"message":"账户不存在"}`, "delete_account_not_found_or_forbidden", 404, 0, 0},
		{"permission", "", "management_forbidden", 403, 0, 0},
		{"locked", "", "management_locked", 423, 0, 0},
		{"wrong_id", `{"code":0,"data":{"id":43,"status":"active"}}`, "delete_unknown", 200, 0, 1},
		{"missing_status", `{"code":0,"data":{"id":42}}`, "delete_unknown", 200, 0, 1},
		{"duplicate_id", `{"code":0,"data":{"id":43,"id":42,"status":"active"}}`, "delete_unknown", 200, 0, 1},
		{"invalid_success", `{"code":1,"data":{"id":42,"status":"active"}}`, "delete_unknown", 200, 0, 1},
		{"bad_request", "", "delete_rejected", 400, 0, 0},
		{"ambiguous", "", "delete_unknown", 503, 0, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			local := importManualSub2Credential(t, s, "selected-delete-"+test.name)
			var deletes, reads atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-api-key") != fixtureScopedKey {
					t.Error("missing delete key")
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					reads.Add(1)
					rows := []map[string]any{scopedErrorAccount(43, "other")}
					if deletes.Load() == 0 || test.cleaned == 0 {
						rows = append(rows, scopedErrorAccount(42, "selected@example.invalid"))
					}
					rows[0]["group_ids"] = []int{19}
					writeScopedList(w, rows...)
				case "DELETE /api/v1/admin/accounts/42":
					if r.ContentLength != 0 || r.URL.RawQuery != "" {
						t.Errorf("delete carried additional arguments")
					}
					deletes.Add(1)
					w.WriteHeader(test.status)
					_, _ = w.Write([]byte(test.receipt))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(target.Close)
			if err := s.configureMonitor(sub2api.Config{BaseURL: target.URL, APIKey: fixtureScopedKey, GroupIDs: []int{7}}, false, true); err != nil {
				t.Fatal(err)
			}
			const path = "/api/inventory/targets/sub2api/"
			data := map[string]any{"policyRevision": 0, "configRevision": s.inventoryConnection("sub2api").Revision}
			invoke := func(action, op string) replenish.Run {
				t.Helper()
				data["operationId"] = op
				res := frontendRequest(s, http.MethodPost, path+action, data, "test")
				var result replenish.Run
				if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &result) != nil {
					t.Fatalf("%s returned HTTP %d: %s", action, res.Code, res.Body)
				}
				return result
			}
			invoke("observe", "list-before-delete")
			invoke("preview", "preview-before-delete")
			beforeCleanup := reads.Load()
			cleanup := invoke("cleanup-preview", "preview-cleanup-before-delete")
			if cleanup.Code != "cleanup_evidence_unavailable" || cleanup.Observation == nil || deletes.Load() != 0 || reads.Load() <= beforeCleanup {
				t.Fatal("cleanup preview did not report missing per-account evidence", cleanup.Code)
			}
			data["remoteId"] = "43"
			data["observedAt"] = cleanup.Observation.At
			if r := invoke("delete-account", "delete-outside-group"); r.Code != "delete_account_unavailable" || deletes.Load() != 0 {
				t.Fatalf("out-of-group selection: %+v", r)
			}
			data["remoteId"] = "42"
			r := invoke("delete-account", "selected-delete-test")
			if r.Code != test.code || r.RemoteID != "42" || r.Pending != test.pending || r.Cleaned != test.cleaned || r.CleanupDispatched != 1 || deletes.Load() != 1 {
				t.Fatalf("receipt code=%s id=%s cleaned=%d pending=%d dispatched=%d deletes=%d", r.Code, r.RemoteID, r.Cleaned, r.Pending, r.CleanupDispatched, deletes.Load())
			}
			outcome := "rejected"
			if test.cleaned == 1 {
				outcome = "deleted"
			} else if test.pending == 1 {
				outcome = "unknown"
			}
			if len(r.CleanupResults) != 1 || r.CleanupResults[0].Email != "selected@example.invalid" ||
				r.CleanupResults[0].AccountName != "selected@example.invalid" || r.CleanupResults[0].RemoteID != "42" ||
				r.CleanupResults[0].Outcome != outcome || r.CleanupResults[0].Code != test.code || r.CleanupResults[0].UpstreamStatus != 0 {
				t.Fatalf("manual deletion lost identity/outcome or mistook management HTTP for account HTTP: %+v", r.CleanupResults)
			}
			if test.cleaned == 1 {
				status, err := s.replenish.Status("sub2api")
				if err != nil || status.Observation == nil || status.Observation.ObservedRecords == nil || *status.Observation.ObservedRecords != 0 {
					t.Fatal("confirmed deletion did not refresh the observed count", err)
				}
			}
			before := reads.Load()
			if replay := invoke("delete-account", "selected-delete-test"); replay.Code != test.code || reads.Load() != before || deletes.Load() != 1 ||
				len(replay.CleanupResults) != 1 || replay.CleanupResults[0] != r.CleanupResults[0] {
				t.Fatal("replay contacted the target")
			}
			data["remoteId"] = "43"
			if res := frontendRequest(s, http.MethodPost, path+"delete-account", data, "test"); res.Code != http.StatusConflict {
				t.Fatalf("changed replay HTTP %d", res.Code)
			}
			for i, invalid := range []string{"", "0", "-1", "042", "../42", "9223372036854775808"} {
				data["remoteId"], data["operationId"] = invalid, "invalid-delete-"+strconv.Itoa(i)
				if res := frontendRequest(s, http.MethodPost, path+"delete-account", data, "test"); res.Code != http.StatusBadRequest {
					t.Fatalf("invalid selection HTTP %d", res.Code)
				}
			}
			if res := frontendRequest(s, http.MethodGet, "/api/inventory/items/"+local.ID+"/download", nil, "test"); res.Code != http.StatusOK {
				t.Fatalf("original local material HTTP %d", res.Code)
			}
		})
	}
}
