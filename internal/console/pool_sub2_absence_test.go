package console

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/application"
	"tosub2-go-port/internal/inventory"
	remote "tosub2-go-port/internal/inventoryremote"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/replenish"
)

func missingSub2Row() map[string]any {
	return map[string]any{"id": 61, "name": "unrelated display", "platform": "openai", "type": "oauth", "group_ids": []int{7},
		"status": "error", "error_message": "Token revoked (401): synthetic", "updated_at": "2026-12-01T00:00:00Z",
		"credentials": map[string]any{"email": "absent@example.test", "client_id": protocol.DefaultCodexClientID,
			"chatgpt_account_id": "manual-shared", "chatgpt_user_id": "absent", "plan_type": "plus"}}
}

func newMissingSub2Pool(t *testing.T) *Server {
	t.Helper()
	s := newManualInventoryTestServer(t)
	if err := s.jobs.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.poolMonitorGate.Store(&poolMonitorGate{})
	s.initializePoolMonitor()
	s.jobs.SetRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
		t.Error("unexpected login")
		return context.Canceled
	})
	return s
}

func setMissingSub2Policy(t *testing.T, s *Server, base string, project bool) {
	t.Helper()
	setMissingSub2Limit(t, s, base, project, 1)
}

func setMissingSub2Limit(t *testing.T, s *Server, base string, project bool, limit int) {
	t.Helper()
	connectSharedMonitors(t, s, base, base)
	body := pipelinePoolPolicyBody(t, s, "sub2api", true)
	a := body["automationPolicy"].(poolAutomationPolicy)
	a.AutoReloginEnabled, a.ReloginFirst, a.ExcludedPlanTypes = true, false, []string{"free"}
	p := body["inventoryPolicy"].(replenish.Policy)
	p.Enabled, p.CleanupEnabled, p.CleanupLimit = false, true, limit
	p.SourceScope = replenish.SourceAll
	if project {
		p.SourceScope = replenish.SourceProject
	}
	body["automationPolicy"], body["inventoryPolicy"] = a, p
	applyUnifiedPool(t, s, body)
}

func TestPoolSub2CleanupRequiresConfirmedLocalAbsence(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int32
	}{
		{"renamed account", 0}, {"other account workspace", 1}, {"other account member", 1},
		{"no local sources", 1}, {"unrelated credential", 1}, {"unrelated account", 1},
		{"local account", 0}, {"pure credential", 0}, {"same mailbox other workspace", 0}, {"missing index other workspace", 0}, {"same member renamed", 0},
		{"account read error", 0}, {"credential read error", 0}, {"excluded tier", 0}, {"new 401", 0}, {"missing identity", 0},
		{"outside group", 0}, {"project only without ownership", 0}, {"temporary error", 0},
		{"diagnostic changed", 0}, {"workspace changed", 0}, {"group changed", 0}, {"version changed", 0},
		{"identity changed at delete", 0}, {"version changed at delete", 0}, {"diagnostic changed at delete", 0},
		{"account added", 0}, {"credential added", 0}, {"account added at delete", 0}, {"credential added at delete", 0},
		{"credential removed after discovery", 0}, {"missing account store at delete", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newMissingSub2Pool(t)
			var deletes, reads atomic.Int32
			row := missingSub2Row()
			creds := row["credentials"].(map[string]any)
			var item inventory.Item
			switch tc.name {
			case "renamed account", "other account workspace", "other account member":
				_, row = poolSub2RepairFixture(t, s, s.jobs, "old", 61)
				creds = row["credentials"].(map[string]any)
				creds["email"] = "renamed@example.test"
				if tc.name == "other account workspace" {
					creds["chatgpt_account_id"] = "different"
				}
				if tc.name == "other account member" {
					creds["chatgpt_user_id"] = "different"
				}
			case "local account":
				importPoolSourceAccount(t, s, "absent", map[string]any{})
			case "unrelated account":
				importPoolSourceAccount(t, s, "other", map[string]any{})
			case "pure credential", "credential removed after discovery":
				item = importManualSub2Credential(t, s, "absent")
			case "unrelated credential":
				importManualSub2Credential(t, s, "other")
			case "same mailbox other workspace", "missing index other workspace":
				item = importManualSub2Credential(t, s, "absent")
				creds["chatgpt_account_id"] = "unrelated"
				if tc.name == "missing index other workspace" {
					if err := os.Remove(filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items", item.ID+".json")); err != nil {
						t.Fatal(err)
					}
				}
			case "same member renamed":
				importManualSub2Credential(t, s, "absent")
				creds["email"] = "renamed@example.test"
			case "account read error":
				if err := os.Remove(filepath.Join(s.cfg.OutputRoot, "job-meta.json")); err != nil {
					t.Fatal(err)
				}
			case "credential read error":
				dir := filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "items")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "invalid.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "excluded tier":
				creds["plan_type"] = "free"
			case "outside group":
				row["group_ids"] = []int{8}
			case "missing identity":
				delete(creds, "chatgpt_user_id")
			case "temporary error":
				row["error_message"] = "generic"
				row["temp_unschedulable_until"] = "2099-12-01T00:00:00Z"
				row["temp_unschedulable_reason"] = "OAuth 401: synthetic"
			}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					if r.URL.Query().Get("status") == "error" {
						if tc.name == "new 401" {
							writeScopedList(w)
							return
						}
						writeScopedList(w, row)
						return
					}
					n := reads.Add(1)
					if deletes.Load() > 0 {
						writeScopedList(w)
						return
					}
					changed := maps.Clone(row)
					if n == 1 && tc.name == "credential removed after discovery" {
						if changes, err := s.inventory.Remove(t.Context(), []inventory.Selection{{ID: item.ID, Revision: item.Revision}}); err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
							t.Error("failed to remove credential after discovery", err)
						}
					}
					if n == 1 && tc.name == "account added" || n == 2 && tc.name == "account added at delete" {
						if _, err := s.jobs.Submit(jobs.Spec{ID: "new-account", Email: "ABSENT@example.test", ImportOnly: true}); err != nil {
							t.Error(err)
						}
					}
					if n == 1 && tc.name == "credential added" || n == 2 && tc.name == "credential added at delete" {
						material, _ := json.Marshal(map[string]any{"platform": "openai", "type": "oauth", "credentials": map[string]any{"email": "absent@example.test", "access_token": "synthetic-t", "refresh_token": "synthetic-r", "chatgpt_user_id": "absent", "chatgpt_account_id": "manual-shared", "client_id": protocol.DefaultCodexClientID}})
						batch, err := s.inventory.Import(t.Context(), "late-fixture", []inventory.File{{Name: "fixture.json", Data: material}})
						if err != nil || len(batch.Results) != 1 || batch.Results[0].Status != "saved" {
							t.Error("failed to commit late credential", err)
						}
					}
					if n == 2 && tc.name == "missing account store at delete" {
						if err := os.Remove(filepath.Join(s.cfg.OutputRoot, "job-meta.json")); err != nil {
							t.Error(err)
						}
					}
					if tc.name == "version changed" || n == 2 && tc.name == "version changed at delete" {
						changed["updated_at"] = "2026-12-02T00:00:00Z"
					}
					if tc.name == "diagnostic changed" || n == 2 && tc.name == "diagnostic changed at delete" {
						setExhaustedSub2Window(changed)
					}
					if tc.name == "group changed" {
						changed["group_ids"] = []int{7, 8}
					}
					if tc.name == "workspace changed" || n == 2 && tc.name == "identity changed at delete" {
						c := maps.Clone(creds)
						c["chatgpt_account_id"] = "different"
						changed["credentials"] = c
					}
					writeScopedList(w, changed)
				case "DELETE /api/v1/admin/accounts/61":
					deletes.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":61,"status":"error"}}`))
				default:
					t.Error("unexpected request", r.Method, r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer remote.Close()
			setMissingSub2Policy(t, s, remote.URL, tc.name == "project only without ownership")
			if err := s.poolPipeline.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			d, err := s.poolPipeline.readDocument(t.Context())
			if err != nil || d.Last == nil || d.Current != nil || len(d.Last.Children) != 0 || !d.Last.RepairBeforeCleanup {
				t.Fatal("unexpected login or unsettled cycle", err)
			}
			if deletes.Load() != tc.want {
				t.Fatalf("delete calls=%d, want %d, full reads=%d", deletes.Load(), tc.want, reads.Load())
			}
			if tc.want == 1 && reads.Load() < 2 || strings.HasSuffix(tc.name, "at delete") && reads.Load() < 2 {
				t.Fatal("deletion preflight never reached", reads.Load())
			}
			run, err := s.replenish.RunReceipt(t.Context(), "sub2api", d.Last.Maintenance.OperationID)
			if err != nil || run.Cleaned != int(tc.want) || run.CleanupDispatched != int(tc.want) || !run.Settled() {
				t.Fatal("receipt did not reflect transport", run.Code, err)
			}
			// A malformed item fails the observation before an individual
			// account can be selected. It cannot produce a row-level receipt.
			if tc.name == "credential read error" && (run.Code != "inventory_unavailable" || run.CleanupStage == nil ||
				run.CleanupStage.Code != "inventory_unavailable" || len(run.CleanupResults) != 0) {
				t.Fatal("invalid inventory did not stop observation before selection")
			}
			reason := map[string]string{
				"renamed account":                    "cleanup_account_output_match",
				"pure credential":                    "cleanup_credential_present",
				"same mailbox other workspace":       "cleanup_credential_present",
				"same member renamed":                "cleanup_credential_present",
				"credential removed after discovery": "cleanup_credential_present",
				"credential added":                   "cleanup_credential_present",
				"missing index other workspace":      "cleanup_credential_unavailable",
				"account read error":                 "cleanup_account_index_unavailable",
			}[tc.name]
			if reason != "" {
				if len(run.CleanupResults) != 1 {
					t.Fatal("retention reason missing")
				}
				got := run.CleanupResults[0]
				if got.Code != reason || got.Outcome != "retained" || got.RepairDecision != "" || got.HTTPStatus != 0 {
					t.Errorf("retention reason %q want %q without a send or positive absence", got.Code, reason)
				}
			}
			if tc.name == "version changed" || tc.name == "workspace changed" || tc.name == "group changed" {
				if len(run.CleanupResults) != 1 || run.CleanupResults[0].Code != "cleanup_account_changed" || run.CleanupResults[0].Outcome != "retained" {
					t.Fatal("remote change was attributed to local data")
				}
			}
			if tc.want == 1 {
				if len(run.CleanupResults) != 1 || run.CleanupResults[0].Code != "delete_confirmed" || run.CleanupResults[0].Outcome != "deleted" {
					t.Fatal("wrong receipt")
				}
				wire, _ := json.Marshal(run.CleanupResults[0])
				if !bytes.Contains(wire, []byte(`"repairDecision":"local_absence"`)) {
					t.Fatal("receipt lacks verified skip reason")
				}
			}
			wire, _ := json.Marshal(d.Last)
			if bytes.Contains(wire, []byte("@example.test")) || bytes.Contains(wire, []byte("manual-shared")) || bytes.Contains(wire, []byte("Token revoked")) {
				t.Fatal("private identity in cycle")
			}
		})
	}
}

func missingSub2Receipt(t *testing.T, s *Server) replenish.Run {
	t.Helper()
	d, err := s.poolPipeline.readDocument(t.Context())
	if err != nil || d.Last == nil || d.Current != nil || !d.Last.RepairBeforeCleanup {
		t.Fatal("automatic repair did not settle", err)
	}
	run, err := s.replenish.RunReceipt(t.Context(), "sub2api", d.Last.Maintenance.OperationID)
	if err != nil || !run.Settled() {
		t.Fatal("missing settled receipt", err, run.Code)
	}
	return run
}

func TestPoolSub2AbsenceChecksOwnershipInFullListing(t *testing.T) {
	stock := "tosub2-stock-" + strings.Repeat("a", 64)
	project := "tosub2-upload-v1-" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name string
		note any
		want int32
	}{
		{"visible issued marker", nil, 1}, {"private note", "external note", 1},
		{"external stock", stock, 1}, {"external project", project, 1},
		{"project only external stock", stock, 0}, {"project only external project", project, 0},
		{"external stock duplicate across groups", stock, 0}, {"external project duplicate across groups", project, 0},
		{"external stock duplicate at delete", stock, 0}, {"external project duplicate at delete", project, 0},
		{"external stock local credential", stock, 0}, {"external project local credential", project, 0},
		{"external stock local account", stock, 0}, {"external project local account", project, 0},
		{"external stock changed at delete", stock, 0}, {"external project changed at delete", project, 0},
		{"invalid stock marker", "tosub2-stock-not-canonical", 0},
		{"invalid project marker", "tosub2-upload-v1-invalid", 0},
		{"invalid note shape", []string{"unexpected"}, 0},
		{"duplicate across groups", nil, 0}, {"duplicate at delete", nil, 0},
		{"moved across groups", nil, 0}, {"moved at delete", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newMissingSub2Pool(t)
			var deletes, reads atomic.Int32
			row := missingSub2Row()
			other := missingSub2Row()
			other["id"], other["group_ids"], other["status"], other["error_message"] = 62, []int{9}, "active", ""
			other["credentials"].(map[string]any)["email"] = "unrelated@example.test"
			other["credentials"].(map[string]any)["chatgpt_user_id"] = "unrelated"
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					if r.URL.Query().Get("status") == "error" {
						writeScopedList(w, row)
					} else if deletes.Load() != 0 {
						writeScopedList(w)
					} else if n := reads.Add(1); n == 1 && strings.HasSuffix(tc.name, "at delete") {
						writeScopedList(w, row)
					} else if strings.HasSuffix(tc.name, "changed at delete") {
						changed := maps.Clone(row)
						changed["notes"] = strings.ReplaceAll(tc.note.(string), strings.Repeat("a", 64), strings.Repeat("b", 64))
						writeScopedList(w, changed)
					} else {
						writeScopedList(w, row, other)
					}
				case "DELETE /api/v1/admin/accounts/61":
					deletes.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":61,"status":"error"}}`))
				default:
					t.Error("unexpected operation", r.Method, r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer remote.Close()
			if tc.note != nil {
				row["notes"] = tc.note
				switch {
				case strings.Contains(tc.name, "duplicate"):
					other["notes"] = tc.note
				case strings.HasSuffix(tc.name, "local credential"):
					importManualSub2Credential(t, s, "absent")
				case strings.HasSuffix(tc.name, "local account"):
					if _, err := s.jobs.Submit(jobs.Spec{ID: "matching", Email: "absent@example.test", ImportOnly: true}); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				account := maps.Clone(row)
				creds := maps.Clone(row["credentials"].(map[string]any))
				creds["access_token"], creds["refresh_token"] = "synthetic-a", "synthetic-r"
				account["credentials"] = creds
				marker, err := s.inventory.ProjectUploadMarker(t.Context(), "sub2api", remote.URL, account, "61")
				if err != nil || marker == "" {
					t.Fatal("fixture missing project proof", err)
				}
				if !strings.HasPrefix(tc.name, "moved") {
					row["notes"] = marker
				}
				if tc.name != "visible issued marker" {
					other["notes"] = marker
				}
			}
			projectOnly := strings.HasPrefix(tc.name, "project only")
			setMissingSub2Policy(t, s, remote.URL, projectOnly)
			if err := s.poolPipeline.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			run := missingSub2Receipt(t, s)
			if deletes.Load() != tc.want || run.Cleaned != int(tc.want) || run.CleanupDispatched != int(tc.want) ||
				(tc.want == 1 || strings.HasSuffix(tc.name, "at delete")) && reads.Load() < 2 {
				t.Fatal("incorrect full-list ownership decision", deletes.Load(), reads.Load(), run.Code)
			}
			if projectOnly {
				if len(run.CleanupResults) != 0 || reads.Load() == 0 {
					t.Fatal("unowned external marker entered project scope")
				}
				return
			}
			if len(run.CleanupResults) != 1 {
				t.Fatal("missing cleanup decision")
			}
			result := run.CleanupResults[0]
			if tc.want == 1 && (result.Code != "delete_confirmed" || result.Outcome != "deleted" || result.RepairDecision != "local_absence") {
				t.Fatal("missing verified skip and deletion receipt")
			}
			reason := map[string]string{
				"external stock duplicate across groups":   "cleanup_identity_conflict",
				"external project duplicate across groups": "cleanup_identity_conflict",
				"external stock local credential":          "cleanup_credential_present",
				"external project local credential":        "cleanup_credential_present",
				"moved across groups":                      "cleanup_delivery_conflict",
				"duplicate across groups":                  "cleanup_identity_conflict",
			}[tc.name]
			if reason != "" && run.CleanupResults[0].Code != reason {
				t.Errorf("got %q want %q", run.CleanupResults[0].Code, reason)
			}
		})
	}
}

func TestPoolSub2LocalChangeReleasesSlotForIndependentRow(t *testing.T) {
	for _, tc := range []struct {
		limit  int
		source string
	}{{1, "account"}, {2, "account"}, {2, "storage"}, {1, "version"}, {1, "duplicate"}, {1, "lost issuer"}} {
		limit, storageFailure := tc.limit, tc.source == "storage"
		t.Run(tc.source+"-limit-"+strconv.Itoa(limit), func(t *testing.T) {
			s := newMissingSub2Pool(t)
			row, limited := missingSub2Row(), missingSub2Row()
			limited["id"] = 62
			setExhaustedSub2Window(limited)
			limited["credentials"].(map[string]any)["email"] = "separate@example.test"
			limited["credentials"].(map[string]any)["chatgpt_user_id"] = "separate"
			var reads, deletes atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					if r.URL.Query().Get("status") != "error" && reads.Add(1) == 2 {
						if tc.source == "duplicate" {
							duplicate := maps.Clone(row)
							duplicate["id"], duplicate["group_ids"] = 65, []int{9}
							writeScopedList(w, row, limited, duplicate)
							return
						}
						if tc.source == "version" {
							current := maps.Clone(row)
							current["updated_at"] = "2026-12-03T00:00:00Z"
							writeScopedList(w, current, limited)
							return
						}
						if tc.source == "lost issuer" {
							if err := os.Rename(filepath.Join(s.cfg.OutputRoot, "credential-inventory", "v1", "project-uploads"),
								filepath.Join(s.cfg.OutputRoot, "displaced-proofs")); err != nil {
								t.Error(err)
							}
						} else if storageFailure {
							if err := os.Remove(filepath.Join(s.cfg.OutputRoot, "job-meta.json")); err != nil {
								t.Error(err)
							}
						} else if _, err := s.jobs.Submit(jobs.Spec{ID: "late", Email: "absent@example.test", ImportOnly: true}); err != nil {
							t.Error(err)
						}
					}
					if deletes.Load() > 0 {
						writeScopedList(w, row)
					} else {
						writeScopedList(w, row, limited)
					}
				case "DELETE /api/v1/admin/accounts/62":
					deletes.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":62,"status":"error"}}`))
				default:
					t.Error("unexpected operation", r.Method, r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer remote.Close()
			if tc.source == "duplicate" || tc.source == "lost issuer" {
				creds := row["credentials"].(map[string]any)
				creds["access_token"], creds["refresh_token"] = "synthetic-a", "synthetic-r"
				marker, err := s.inventory.ProjectUploadMarker(t.Context(), "sub2api", remote.URL, row, "61")
				if err != nil || marker == "" {
					t.Fatal("fixture missing project proof", err)
				}
				row["notes"] = marker
			}
			setMissingSub2Limit(t, s, remote.URL, false, limit)
			if err := s.poolPipeline.Tick(t.Context()); err != nil {
				t.Fatal(err)
			}
			run := missingSub2Receipt(t, s)
			if storageFailure {
				if deletes.Load() != 0 || run.CleanupDispatched != 0 || len(run.CleanupResults) != 2 || run.CleanupStage == nil ||
					run.CleanupStage.Code != "cleanup_local_unavailable" || run.CleanupResults[0].Outcome != "retained" ||
					run.CleanupResults[1].Code != "not_attempted" {
					t.Fatal("global failure did not stop dispatch safely", deletes.Load(), run.CleanupStage)
				}
				return
			}
			reason, outcome := "cleanup_local_changed", "retained"
			if tc.source == "version" || tc.source == "duplicate" {
				reason, outcome = "cleanup_account_changed", "not_sent"
			}
			if deletes.Load() != 1 || run.Cleaned != 1 || run.CleanupDispatched != 1 || len(run.CleanupResults) != 2 || run.CleanupStage == nil ||
				run.CleanupStage.Planned != 1 || run.CleanupStage.Remaining != 0 || run.CleanupStage.Code != "cleanup_complete" ||
				run.CleanupResults[0].Code != reason || run.CleanupResults[0].Outcome != outcome ||
				run.CleanupResults[1].Code != "delete_confirmed" || run.CleanupResults[1].RemoteID != "62" {
				t.Fatal("local change suppressed independent cleanup or left a false count", deletes.Load(), run.CleanupStage)
			}
		})
	}
}

func restartMissingSub2Pipeline(t *testing.T, s *Server) {
	t.Helper()
	p := s.poolPipeline
	if err := p.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	restored, err := newPoolPipeline(s.cfg.OutputRoot, p.deps)
	if err != nil {
		t.Fatal(err)
	}
	s.poolPipeline = restored
}

func TestPoolSub2AbsenceWaitsForOtherChildAndDoesNotSurviveRestart(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run("restart-"+strconv.FormatBool(restart), func(t *testing.T) {
			s := newMissingSub2Pool(t)
			m := s.jobs
			job, other := poolSub2RepairFixture(t, s, m, "with-login", 62)
			row := missingSub2Row()
			var logins, deletes, reads, discoveries atomic.Int32
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					if r.URL.Query().Get("status") == "error" {
						if discoveries.Add(1) == 1 {
							writeScopedList(w, row, other)
						} else {
							writeScopedList(w, row)
						}
						return
					}
					reads.Add(1)
					if deletes.Load() == 0 {
						writeScopedList(w, row, other)
					} else {
						writeScopedList(w, other)
					}
				case "GET /api/v1/admin/accounts/62":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": other})
				case "DELETE /api/v1/admin/accounts/61":
					deletes.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":61,"status":"error"}}`))
				default:
					t.Error("unexpected account action", r.Method, r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer remote.Close()
			setMissingSub2Policy(t, s, remote.URL, false)
			m.SetRunner(application.ReloginUploadRunner(m, func(_ context.Context, j *jobs.Job, _ func(jobs.JobEvent)) error {
				logins.Add(1)
				if j.ID != job.ID {
					t.Error("wrong login subject")
				}
				return &protocol.HTTPError{StatusCode: 429}
			}, func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
				t.Error("unexpected upload")
				return context.Canceled
			}))
			ctx := t.Context()
			if err := s.poolPipeline.Tick(ctx); err != nil || s.poolPipeline.Status().Phase != "repair" {
				t.Fatal("did not enter repair wait", err)
			}
			if restart {
				restartMissingSub2Pipeline(t, s)
			}
			if err := s.poolPipeline.Tick(ctx); err != nil || reads.Load() != 0 || deletes.Load() != 0 || discoveries.Load() != 1 {
				t.Fatal("another repair was dispatched or maintenance ran early", err)
			}
			m.Start()
			waitConsoleState(t, m, job.ID, func(j *jobs.Job) bool {
				return logins.Load() == 1 && j.FinishedAt != nil && !m.ActiveAccountOperation(j.ID)
			})
			if err := s.poolPipeline.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			run := missingSub2Receipt(t, s)
			if reads.Load() < 1 || logins.Load() != 1 || discoveries.Load() != 1 || len(run.CleanupResults) != 2 ||
				run.CleanupResults[1].Outcome != "retained" || run.CleanupResults[1].RepairDecision != "" {
				t.Fatal("mixed cycle did not preserve the child outcome", run.Code)
			}
			if restart {
				if deletes.Load() != 0 || run.CleanupResults[0].RepairDecision != "" || run.CleanupResults[0].Outcome != "retained" {
					t.Fatal("veto list authorized a restarted cleanup")
				}
				doc, err := s.poolPipeline.readDocument(ctx)
				if err != nil || doc.Last == nil {
					t.Fatal(err)
				}
				cfg := doc.Last.Configuration
				err = s.poolPipeline.CheckNow(ctx, poolCheckSnapshot{Target: "sub2api", Revision: cfg.Revision, ConfigRevision: cfg.ConfigRevision, PipelineRevision: doc.Revision})
				if err != nil || discoveries.Load() != 2 {
					t.Fatal("new inspection did not rediscover the row", err)
				}
				run = missingSub2Receipt(t, s)
			}
			if deletes.Load() != 1 || logins.Load() != 1 || run.Cleaned != 1 || run.CleanupResults[0].RepairDecision != "local_absence" {
				t.Fatal("eligible row did not resume after a fresh observation", deletes.Load(), logins.Load(), run.Code)
			}
		})
	}
}

func TestPoolSub2AbsenceHoldsBothSourcesUntilResponse(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run("unknown-"+strconv.FormatBool(unknown), func(t *testing.T) {
			s := newMissingSub2Pool(t)
			ctx := t.Context()
			row := missingSub2Row()
			var deletes atomic.Int32
			account := jobs.Spec{ID: "during-delete", Email: "ABSENT@example.test", ImportOnly: true}
			credential := func(name, user string) string {
				creds := maps.Clone(row["credentials"].(map[string]any))
				creds["email"], creds["chatgpt_user_id"] = name+"@example.test", user
				creds["access_token"], creds["refresh_token"] = "synthetic-a-"+name, "synthetic-r-"+name
				data, _ := json.Marshal(map[string]any{"platform": "openai", "type": "oauth", "credentials": creds})
				out, err := s.inventory.Import(ctx, "import-"+name, []inventory.File{{Name: "fixture.json", Data: data}})
				if err != nil || len(out.Results) != 1 {
					t.Error("missing import receipt", err)
					return ""
				}
				return out.Results[0].Status
			}
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/admin/accounts":
					if deletes.Load() == 0 || unknown {
						writeScopedList(w, row)
					} else {
						writeScopedList(w)
					}
				case "DELETE /api/v1/admin/accounts/61":
					if deletes.Add(1) != 1 {
						t.Error("delete replayed")
					}
					if _, err := s.jobs.Submit(account); err == nil {
						t.Error("concurrent account published")
					}
					if credential("absent", "different") != "save_pending" || credential("renamed", "absent") != "save_pending" {
						t.Error("credential published during transport")
					}
					if _, err := s.jobs.Submit(jobs.Spec{ID: "unrelated", Email: "other@example.test", ImportOnly: true}); err != nil {
						t.Error("unrelated account blocked", err)
					}
					if credential("unrelated", "unrelated") != "saved" {
						t.Error("unrelated credential blocked")
					}
					if unknown {
						_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
						return
					}
					_, _ = w.Write([]byte(`{"code":0,"data":{"id":61,"status":"error"}}`))
				default:
					t.Error("unexpected account action", r.Method, r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer remote.Close()
			setMissingSub2Policy(t, s, remote.URL, false)
			if err := s.poolPipeline.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			if unknown {
				restartMissingSub2Pipeline(t, s)
				for range 2 {
					if err := s.poolPipeline.Tick(ctx); err != nil {
						t.Fatal(err)
					}
				}
				doc, err := s.poolPipeline.readDocument(ctx)
				if err != nil || doc.Current == nil || !doc.Current.NeedsReview {
					t.Fatal("missing pending operation", err)
				}
				run, err := s.replenish.InspectRunReceipt(ctx, "sub2api", doc.Current.Maintenance.OperationID)
				if err != nil || run.Settled() || run.Cleaned != 0 || run.Pending != 1 || len(run.CleanupResults) != 1 ||
					run.CleanupResults[0].Outcome != "unknown" || run.CleanupResults[0].RepairDecision != "local_absence" {
					t.Fatal("absence mistaken for confirmed deletion", run.Code, err)
				}
			} else if run := missingSub2Receipt(t, s); run.Cleaned != 1 {
				t.Fatal("receipt not committed")
			}
			if deletes.Load() != 1 {
				t.Fatal("unexpected dispatch count", deletes.Load())
			}
			if _, err := s.jobs.Submit(account); err != nil {
				t.Fatal("lease survived the request", err)
			}
			if credential("renamed", "absent") != "saved" {
				t.Fatal("credential did not resume after transport")
			}
		})
	}
}

func TestPoolSub2AbsenceRetainedReasonsAndRecovery(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"retained", "cleanup_account_retained"},
		{"occupied", "cleanup_account_occupied"},
		{"broken output", "cleanup_account_output_unavailable"},
		{"broken delivery", "cleanup_delivery_unavailable"},
		{"conflicting marker", "cleanup_identity_conflict"},
		{"invalid identity", "cleanup_identity_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newMissingSub2Pool(t)
			ctx := t.Context()
			const instance = "https://service.test"
			row := inventory.Sub2CleanupIdentity{RemoteID: "61", Email: "absent@example.test", UserID: "absent", Workspace: "manual-shared", ClientID: protocol.DefaultCodexClientID}
			check := func(want string) {
				t.Helper()
				got := s.verifySub2Absence(ctx, instance, []inventory.Sub2CleanupIdentity{row})["61"]
				if want == "" {
					if got != remote.Sub2LocalAbsent {
						t.Fatalf("did not recover, got %s", got.RetentionCode())
					}
					return
				}
				if got == remote.Sub2LocalAbsent || got.RetentionCode() != want {
					t.Fatalf("got %s want %s", got.RetentionCode(), want)
				}
			}
			check("")
			switch tc.name {
			case "retained":
				job, err := s.jobs.Submit(jobs.Spec{ID: "gone", Email: row.Email, ImportOnly: true})
				if err != nil {
					t.Fatal(err)
				}
				if n, err := s.jobs.TrashAccounts(ctx, []string{job.ID}); err != nil || n != 1 {
					t.Fatal("trash fixture", n, err)
				}
				check(tc.code)
				trash := s.jobs.ListTrash()
				if len(trash) != 1 {
					t.Fatal("missing trash fixture")
				}
				if _, err = s.jobs.PurgeTrash(ctx, []string{trash[0].ID}); err != nil {
					t.Fatal(err)
				}
			case "occupied":
				end, err := s.jobs.HoldAbsentAccount(ctx, cleanupAccountSubject(row))
				if err != nil {
					t.Fatal(err)
				}
				defer end()
				check(tc.code)
				end()
			case "broken output", "broken delivery":
				path := filepath.Join(s.cfg.OutputRoot, "cli-broken", "sub2api-data.json")
				if tc.name == "broken delivery" {
					path = filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "account-deliveries", "unavailable.json")
				}
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
				check(tc.code)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "conflicting marker":
				row.ProjectMarker = "tosub2-upload-v1-" + strings.Repeat("b", 64)
				row.Observed = &inventory.Sub2MarkerOwners{}
				row.Observed.Add(row.ProjectMarker, "77")
				check(tc.code)
				row.ProjectMarker = ""
			case "invalid identity":
				row.UserID = ""
				check(tc.code)
				row.UserID = "absent"
			}
			check("")
		})
	}
}
