package console

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/store"
)

func TestCPAConnectionAuthoritySchedulerAndQueuedWorkerRejectPeerChange(t *testing.T) {
	for _, persistence := range []string{"plaintext", "memory_only"} {
		for _, trigger := range []string{"scheduled", "queued"} {
			for _, change := range []string{"key", "destination", "options"} {
				t.Run(persistence+"/"+trigger+"/"+change, func(t *testing.T) {
					s, manager := newMonitorTestServer(t)
					if persistence == "memory_only" {
						s.monitorVault = nil
					}
					job, entry := cpaRepairFixture(t, s, manager, "cpa-authority")
					var requests, attempts atomic.Int32
					serve := func(w http.ResponseWriter, _ *http.Request) {
						requests.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"files": []any{entry}})
					}
					oldRemote := httptest.NewServer(http.HandlerFunc(serve))
					defer oldRemote.Close()
					newRemote := httptest.NewServer(http.HandlerFunc(serve))
					defer newRemote.Close()
					configureCPAMonitorFixture(t, s, oldRemote.URL, true, nil)
					if s.poolMonitor.Version != 3 || !s.poolMonitor.Enabled || s.poolMonitor.Target != "cpa" || s.publicCPASettings()["credentialPersistence"] != persistence {
						t.Fatal("CPA automatic fixture was not active")
					}
					if release, err := s.guardAccountMonitor(t.Context(), "cpa"); err != nil {
						t.Fatal("unchanged CPA connection was rejected", err)
					} else {
						release()
					}
					if trigger == "queued" {
						if err := s.poolPipeline.Tick(t.Context()); err != nil {
							t.Fatal("CPA discovery failed", err)
						}
						queued, _ := manager.Get(job.ID)
						if queued.Status != jobs.StatusQueued || queued.Automation.ChildID == "" || requests.Load() != 2 {
							t.Fatal("CPA discovery did not queue its worker", queued.Status, requests.Load())
						}
					}
					poolBefore, err := os.ReadFile(s.poolMonitorFile())
					if err != nil {
						t.Fatal(err)
					}
					grantPath := filepath.Join(s.cfg.OutputRoot, job.ID, "sub2api-import-oauth.json")
					grantBefore, err := os.ReadFile(grantPath)
					if err != nil {
						t.Fatal(err)
					}
					// Use a distinct manager: sharing one would replace the stale
					// instance's worker guard and hide the peer-change regression.
					peerManager := jobs.NewManager(t.Context(), 1, &store.Store{Root: s.cfg.OutputRoot}, nil)
					peer := NewServer(s.cfg, peerManager, embed.FS{}, nil, s.monitorVault)
					// NewServer attempts a default credential store when none was
					// supplied. Preserve this fixture's unavailable-store case.
					peer.monitorVault = s.monitorVault
					t.Cleanup(peer.Close)
					update := cpaSettingsRequest{BaseURL: oldRemote.URL, Revision: peer.cpa.Revision}
					if persistence == "memory_only" {
						update.AdminAPIKey = "cpa-monitor-private-key"
					}
					switch change {
					case "key":
						update.AdminAPIKey = "peer-replacement-private-key"
					case "destination":
						update.BaseURL, update.AdminAPIKey = newRemote.URL, "peer-destination-private-key"
					case "options":
						weight := 2
						update.Weight = &weight
					}
					response := frontendRequest(peer, http.MethodPost, "/api/cpa/settings", update, peer.token)
					if trigger == "queued" {
						// A real peer writer must respect the queued child. Then
						// simulate an out-of-band file replacement and verify the
						// worker independently checks that same authority on start.
						if response.Code != http.StatusConflict || !bytes.Contains(response.Body.Bytes(), []byte(`"code":"SETTINGS_BUSY"`)) {
							t.Fatal("peer bypassed an active parent", response.Code)
						}
						if _, err := peer.commitCPASettings(t.Context(), update); err != nil {
							t.Fatal("could not replace CPA connection fixture", err)
						}
					} else if response.Code != http.StatusOK {
						t.Fatal("peer connection update failed", response.Code)
					}
					poolAfter, err := os.ReadFile(s.poolMonitorFile())
					if err != nil || !bytes.Equal(poolBefore, poolAfter) || !s.poolMonitorFileMatches() {
						t.Fatal("fixture changed shared policy instead of only the connection", err)
					}
					beforeRequests := requests.Load()
					if trigger == "scheduled" {
						if err := s.poolPipeline.Tick(t.Context()); !errors.Is(err, errPoolMonitorInactive) {
							t.Fatal("pool scheduler trusted stale connection", err)
						}
						current, _ := manager.Get(job.ID)
						if current.Status != job.Status || current.AutoRepairLastAttemptAt != nil {
							t.Fatal("rejected discovery mutated the login account")
						}
					} else {
						manager.SetRunner(func(context.Context, *jobs.Job, func(jobs.JobEvent)) error {
							attempts.Add(1)
							return errors.New("stale repair must never reach the runner")
						})
						manager.Start()
						t.Cleanup(func() {
							ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
							defer cancel()
							if err := manager.Shutdown(ctx); err != nil {
								t.Error(err)
							}
						})
						deadline := time.Now().Add(3 * time.Second)
						for {
							current, _ := manager.Get(job.ID)
							if current.FinishedAt != nil && !manager.ActiveAccountOperation(job.ID) {
								if current.Status != jobs.StatusCanceled || current.OperationStatus != "skipped" || current.AutoRepairSkippedReason == "" {
									t.Fatal("stale queued worker was not explicitly skipped", current.Status, current.OperationStatus)
								}
								break
							}
							if time.Now().After(deadline) {
								t.Fatal("stale queued worker did not drain")
							}
							time.Sleep(time.Millisecond)
						}
					}
					grantAfter, err := os.ReadFile(grantPath)
					if err != nil || !bytes.Equal(grantBefore, grantAfter) || attempts.Load() != 0 || requests.Load() != beforeRequests {
						t.Fatal("stale CPA connection performed a request or changed committed authorization", err, attempts.Load(), requests.Load())
					}
				})
			}
		}
	}
}
