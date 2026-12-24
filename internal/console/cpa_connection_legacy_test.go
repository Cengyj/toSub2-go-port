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

func TestCPAConnectionAuthorityLegacySchedulerAndQueuedWorkerRejectPeerChange(t *testing.T) {
	for _, persistence := range []string{"plaintext", "memory_only"} {
		for _, trigger := range []string{"scheduled", "queued"} {
			for _, change := range []string{"key", "destination", "options"} {
				t.Run(persistence+"/"+trigger+"/"+change, func(t *testing.T) {
					s, manager := newMonitorTestServer(t)
					if persistence == "memory_only" {
						s.monitorVault = nil
					}
					job, entry := cpaRepairFixture(t, s, manager, "legacy-cpa-authority")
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
					s.poolMonitorGate.Store(&poolMonitorGate{})
					s.initializePoolMonitor()
					if s.poolMonitor.Version != 1 || !s.poolMonitor.Enabled || s.poolMonitor.Target != "cpa" || s.publicCPASettings()["credentialPersistence"] != persistence {
						t.Fatal("legacy automatic fixture was not active")
					}
					if release, err := s.guardAccountMonitor(t.Context(), "cpa"); err != nil {
						t.Fatal("unchanged legacy connection was rejected", err)
					} else {
						release()
					}
					if trigger == "queued" {
						if err := s.legacyPoolPipelineTick(t.Context()); err != nil {
							t.Fatal("legacy discovery failed", err)
						}
						queued, _ := manager.Get(job.ID)
						if queued.Status != jobs.StatusQueued || queued.Automation.ChildID != "" || requests.Load() != 1 {
							t.Fatal("real legacy discovery did not queue its worker", queued.Status, requests.Load())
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
					// NewServer attempts a default secure store when none was
					// supplied. Preserve this fixture's unavailable-store case.
					peer.monitorVault = s.monitorVault
					t.Cleanup(peer.Close)
					update := map[string]any{"baseUrl": oldRemote.URL, "revision": peer.cpa.Revision}
					if persistence == "memory_only" {
						update["adminApiKey"] = "cpa-monitor-private-key"
					}
					switch change {
					case "key":
						update["adminApiKey"] = "peer-replacement-private-key"
					case "destination":
						update["baseUrl"], update["adminApiKey"] = newRemote.URL, "peer-destination-private-key"
					case "options":
						update["weight"] = 2
					}
					response := frontendRequest(peer, http.MethodPost, "/api/cpa/settings", update, peer.token)
					if response.Code != http.StatusOK {
						t.Fatal("peer connection update failed", response.Code, response.Body)
					}
					poolAfter, err := os.ReadFile(s.poolMonitorFile())
					if err != nil || !bytes.Equal(poolBefore, poolAfter) || !s.poolMonitorFileMatches() {
						t.Fatal("fixture changed shared policy instead of only the connection", err)
					}
					beforeRequests := requests.Load()
					if trigger == "scheduled" {
						if err := s.legacyPoolPipelineTick(t.Context()); !errors.Is(err, errMonitorInterlock) {
							t.Fatal("legacy scheduler trusted stale connection", err)
						}
						current, _ := manager.Get(job.ID)
						if current.Status != job.Status || current.AutoRepairLastAttemptAt != nil {
							t.Fatal("rejected discovery mutated the login account")
						}
					} else {
						manager.SetRunner(func(ctx context.Context, _ *jobs.Job, _ func(jobs.JobEvent)) error {
							attempts.Add(1)
							request, err := http.NewRequestWithContext(ctx, http.MethodGet, oldRemote.URL+"/synthetic-login", nil)
							if err != nil {
								return err
							}
							response, err := http.DefaultClient.Do(request)
							if response != nil {
								_ = response.Body.Close()
							}
							return err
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
						t.Fatal("stale legacy connection performed a request or changed committed authorization", err, attempts.Load(), requests.Load())
					}
				})
			}
		}
	}
}
