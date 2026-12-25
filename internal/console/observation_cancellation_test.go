package console

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"tosub2-go-port/internal/accountinsight"
	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/modelprobe"
	"tosub2-go-port/internal/protocol"
)

func TestObservationCancellationUsesSeenFlightDuringMaintenance(t *testing.T) {
	for _, kind := range []string{"insights", "quality"} {
		t.Run(kind, func(t *testing.T) {
			entered, stopping, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			hold := func(ctx context.Context) { close(entered); <-ctx.Done(); close(stopping); <-release }
			var s *Server
			var id, path string
			if kind == "insights" {
				f := newAccountInsightAPIFixture(t, func(ctx context.Context) protocol.InsightResult { hold(ctx); return protocol.InsightResult{} })
				s = f.server
				accountInsightAPISettings(t, s, true)
				id, path = "synthetic-first", "/api/account-insights/queries/synthetic-first/cancel"
			} else {
				s, _ = qualityAPIFixture(t, func(ctx context.Context, _ modelprobe.Options) (modelprobe.Result, error) {
					hold(ctx)
					return modelprobe.Result{}, ctx.Err()
				})
				enableQualityAPI(t, s)
				id, path = "normal-10", "/api/account-quality/cancel"
			}
			t.Cleanup(unblock)
			base := "/api/account-" + kind
			request := selectedObservationRequest(id)
			if w := frontendRequest(s, http.MethodPost, base+"/refresh", request, "test"); w.Code != http.StatusAccepted {
				t.Fatal("fixture did not start", w.Code)
			}
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("transport did not start")
			}
			if w := frontendRequest(s, http.MethodPost, "/api/maintenance", map[string]any{"enabled": true, "revision": 0}, "test"); w.Code != http.StatusOK {
				t.Fatal("could not pause admission", w.Code)
			}
			if w := frontendRequest(s, http.MethodPost, base+"/refresh", request, "test"); w.Code != http.StatusServiceUnavailable {
				t.Fatal("maintenance admitted new work", w.Code)
			}
			w := accountInsightAPIRequest(s, http.MethodGet, base+"?ids="+id, "")
			var revision, receipt string
			if kind == "insights" {
				var data struct {
					Snapshots map[string]accountinsight.Snapshot
				}
				if json.Unmarshal(w.Body.Bytes(), &data) != nil {
					t.Fatal("invalid insight snapshots")
				}
				snap := data.Snapshots[id]
				revision, receipt = snap.FlightAuthorizationRevision, snap.LastAttempt.QueryID
			} else {
				var data struct {
					Snapshots map[string]accountquality.Snapshot
				}
				if json.Unmarshal(w.Body.Bytes(), &data) != nil {
					t.Fatal("invalid quality snapshots")
				}
				snap := data.Snapshots[id]
				revision, receipt = snap.FlightAuthorizationRevision, snap.LastAttempt.CheckID
			}
			if revision == "" || receipt == "" {
				t.Fatal("no active cancellation identity")
			}
			unbound := []string{"", `{}`, `{"authorizationRevision":"` + revision + `"}`}
			if kind == "quality" {
				unbound = []string{
					`{"ids":["normal-10"]}`,
					`{"ids":["normal-10"],"checkIds":{}}`,
					`{"ids":["normal-10"],"checkIds":{"normal-10":"` + receipt + `"},"all":false}`,
					`{"ids":["normal-10","second-20"],"checkIds":{"normal-10":"` + receipt + `"}}`,
					`{"ids":["normal-10"],"checkIds":{"second-20":"` + receipt + `"}}`,
					`{"ids":["normal-10"],"checkIds":{"normal-10":"` + receipt + `"},"authorizationRevisions":{"second-20":"r1"}}`,
					`{"ids":["normal-10"],"checkIds":{"normal-10":"` + receipt + `"},"accountVersions":{"normal-10":"normal-10-row"}}`,
				}
			}
			for _, body := range unbound {
				if w := accountInsightAPIRequest(s, http.MethodPost, path, body); w.Code != http.StatusBadRequest {
					t.Fatalf("unbound cancellation returned HTTP %d", w.Code)
				}
				select {
				case <-stopping:
					t.Fatal("unbound cancellation stopped the active observation")
				default:
				}
			}
			cancel := func(rev, number string) int {
				body := map[string]any{"authorizationRevision": rev, "queryId": number}
				if kind == "quality" {
					body = map[string]any{"ids": []string{id}, "authorizationRevisions": map[string]string{id: rev}, "checkIds": map[string]string{id: number}}
				}
				return frontendRequest(s, http.MethodPost, path, body, "test").Code
			}
			for _, tc := range []struct {
				rev, number string
				want        int
			}{{revision, "previous-flight", 409}, {"stale", receipt, 409}, {revision, "", 400}, {"", receipt, 400}} {
				if code := cancel(tc.rev, tc.number); code != tc.want {
					t.Fatalf("unverified cancellation returned %d, expected %d", code, tc.want)
				}
				select {
				case <-stopping:
					t.Fatal("stale page cancelled the replacement")
				default:
				}
			}
			if code := cancel(revision, receipt); code != http.StatusOK {
				t.Fatal("maintenance prevented cancellation", code)
			}
			select {
			case <-stopping:
			case <-time.After(3 * time.Second):
				t.Fatal("cancellation was not delivered")
			}
			if status := s.maintenanceStatus(); status.Drained || status.Insights+status.Probes != 1 {
				t.Fatal("maintenance reported drained before cleanup")
			}
			unblock()
			waitAccountInsightAPI(t, func() bool { return s.maintenanceStatus().Drained })
		})
	}
}

func TestObservationCancellationRejectsAmbiguousAccountFields(t *testing.T) {
	f := newAccountInsightAPIFixture(t, nil)
	const path = "/api/account-insights/queries/synthetic-first/cancel"
	for _, body := range []string{"", `{}`, `{"authorizationRevision":"old"}`, `{"queryId":null}`, `{"queryId":""}`, `{"queryId":"bad id"}`, `{"QueryID":"case-alias"}`, `{"unknown":null}`, `{"queryId":"old","queryId":"new"}`, `{"authorizationRevision":null}`} {
		if w := accountInsightAPIRequest(f.server, http.MethodPost, path, body); w.Code != 400 {
			t.Fatalf("ambiguous fields allowed a cancellation: %d", w.Code)
		}
	}
	for _, body := range []string{`{"queryId":"observed"}`, `{"queryId":"observed","authorizationRevision":"r1"}`} {
		if w := accountInsightAPIRequest(f.server, http.MethodPost, path, body); w.Code != 200 {
			t.Fatal("numbered request rejected", w.Code)
		}
	}
}
