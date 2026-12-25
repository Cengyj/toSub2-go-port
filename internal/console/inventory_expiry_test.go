package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
)

func TestInventoryExpirationAPIUsesExplicitRevisionGenerationAndTimezone(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "expiration-only")
	path := "/api/inventory/items/" + item.ID + "/expiration"
	body := map[string]any{"revision": item.Revision, "generation": item.Generation, "expiresAt": "2032-02-03 12:05:06", "timeZone": "Asia/Shanghai"}
	jobsBefore := s.jobs.List()
	w := frontendRequest(s, http.MethodPost, path, body, "test")
	var response struct {
		Item publicCredential `json:"item"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Item.ManualExpiresAt != "2032-02-03T04:05:06Z" || response.Item.Revision != item.Revision+1 || response.Item.Generation != item.Generation || !response.Item.CanEditExpiration || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("manual expiry receipt invalid: HTTP %d %s", w.Code, w.Body.String())
	}
	compare := response.Item.Item
	compare.ManualExpiresAt, compare.Revision = item.ManualExpiresAt, item.Revision
	if !reflect.DeepEqual(compare, item) || !reflect.DeepEqual(jobsBefore, s.jobs.List()) {
		t.Fatal("local expiry modified inventory lifecycle or account jobs")
	}
	if w := frontendRequest(s, http.MethodPost, path, body, "test"); w.Code != http.StatusConflict {
		t.Fatalf("replayed old revision was accepted: HTTP %d", w.Code)
	}
	body["revision"], body["expiresAt"] = response.Item.Revision, ""
	w = frontendRequest(s, http.MethodPost, path, body, "test")
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Item.ManualExpiresAt != "" || !response.Item.ExpiresAt.Equal(item.ExpiresAt) || response.Item.Revision != item.Revision+2 {
		t.Fatalf("clear changed token lifetime or failed: HTTP %d %s", w.Code, w.Body.String())
	}
}

func TestInventoryExpirationAPIRejectsInvalidInputsWithoutChangingMetadata(t *testing.T) {
	for _, scenario := range []string{"missing-revision", "missing-generation", "missing-expiry", "null-expiry", "zero-revision", "zero-generation", "stale-revision", "wrong-generation", "invalid-date", "missing-zone", "invalid-zone", "dst-gap", "dst-repeated", "wrong-token"} {
		t.Run(scenario, func(t *testing.T) {
			s := newManualInventoryTestServer(t)
			item := importManualSub2Credential(t, s, "invalid-expiration")
			body := map[string]any{"revision": item.Revision, "generation": item.Generation, "expiresAt": "2032-02-03T04:05:06Z", "timeZone": "UTC"}
			token := "test"
			want := http.StatusBadRequest
			switch scenario {
			case "missing-revision":
				delete(body, "revision")
			case "missing-generation":
				delete(body, "generation")
			case "missing-expiry":
				delete(body, "expiresAt")
			case "null-expiry":
				body["expiresAt"] = nil
			case "zero-revision":
				body["revision"] = 0
			case "zero-generation":
				body["generation"] = 0
			case "stale-revision":
				body["revision"], want = item.Revision+1, http.StatusConflict
			case "wrong-generation":
				body["generation"], want = item.Generation+1, http.StatusConflict
			case "invalid-date":
				body["expiresAt"] = "synthetic-secret-not-a-date"
			case "missing-zone":
				body["expiresAt"] = "2032-02-03 04:05"
				delete(body, "timeZone")
			case "invalid-zone":
				body["timeZone"] = "../../synthetic-secret-zone"
			case "dst-gap":
				body["expiresAt"], body["timeZone"] = "2030-03-10 02:30", "America/New_York"
			case "dst-repeated":
				body["expiresAt"], body["timeZone"] = "2030-11-03 01:30", "America/New_York"
			case "wrong-token":
				token, want = "wrong-token", http.StatusForbidden
			}
			w := frontendRequest(s, http.MethodPost, "/api/inventory/items/"+item.ID+"/expiration", body, token)
			if w.Code != want || strings.Contains(w.Body.String(), "synthetic-secret") {
				t.Fatalf("invalid metadata was accepted or echoed: HTTP %d; want %d", w.Code, want)
			}
			after, err := s.inventory.Get(t.Context(), item.ID)
			if err != nil || !reflect.DeepEqual(after, item) {
				t.Fatal("rejected input modified credential", err)
			}
		})
	}
}

func TestInventoryExpirationAPIClearsManualOverrideWithoutErasingSubscription(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "manual-subscription")
	lease, err := s.inventory.AcquireQuery(t.Context(), item.ID, item.Revision, item.Generation)
	if err != nil {
		t.Fatal(err)
	}
	date := "2033-01-01T00:00:00Z"
	item, err = lease.CommitSubscription(t.Context(), inventory.SubscriptionObservation{PlanType: "plus", Source: "chatgpt_accounts", ObservedAt: time.Now().UTC(), AccountID: item.Workspace, ExpiresAt: &date})
	lease.Release()
	if err != nil {
		t.Fatal(err)
	}
	manual := time.Date(2034, 1, 1, 0, 0, 0, 0, time.UTC)
	item, err = s.inventory.SetManualExpiry(t.Context(), item.ID, item.Revision, item.Generation, &manual)
	if err != nil {
		t.Fatal(err)
	}
	w := frontendRequest(s, http.MethodPost, "/api/inventory/items/"+item.ID+"/expiration", map[string]any{"revision": item.Revision, "generation": item.Generation, "expiresAt": ""}, "test")
	var response struct {
		Item publicCredential `json:"item"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Item.ManualExpiresAt != "" || response.Item.SubscriptionExpiresAt != date || response.Item.Plan != "plus" || response.Item.SubscriptionPlanSource != "chatgpt_accounts" {
		t.Fatalf("clear erased subscription metadata: HTTP %d %s", w.Code, w.Body.String())
	}
	if changes, err := s.inventory.Remove(t.Context(), []inventory.Selection{{ID: item.ID, Revision: response.Item.Revision}}); err != nil || len(changes) != 1 || changes[0].Code != "LOCAL_REMOVED" {
		t.Fatal("fixture removal failed", err)
	}
	tombstone, err := s.inventory.Get(t.Context(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	w = frontendRequest(s, http.MethodPost, "/api/inventory/items/"+item.ID+"/expiration", map[string]any{"revision": tombstone.Revision, "generation": tombstone.Generation, "expiresAt": manual.Format(time.RFC3339)}, "test")
	if w.Code != http.StatusConflict || credentialCapabilities(tombstone).CanEditExpiration {
		t.Fatal("removed material retained writable expiry capability")
	}
}

func TestInventoryMetadataErrorReportsUncertainReadbackWithoutPrivateDetails(t *testing.T) {
	s := newManualInventoryTestServer(t)
	item := importManualSub2Credential(t, s, "metadata-error")
	for _, scenario := range []struct {
		name    string
		err     error
		status  int
		outcome string
	}{
		{"uncertain", inventory.ErrUncertain, http.StatusServiceUnavailable, "unknown"},
		{"failed", errors.New("synthetic-secret-failure"), http.StatusServiceUnavailable, "failed"},
		{"canceled", context.Canceled, http.StatusRequestTimeout, "canceled"},
		{"timeout", context.DeadlineExceeded, http.StatusGatewayTimeout, "failed"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			s.inventoryMetadataError(w, item.ID, scenario.err)
			var response struct {
				Outcome   string            `json:"outcome"`
				Uncertain bool              `json:"uncertain"`
				Item      *publicCredential `json:"item"`
			}
			if w.Code != scenario.status || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Outcome != scenario.outcome || strings.Contains(w.Body.String(), "synthetic-secret") || strings.Contains(w.Body.String(), "synthetic-access") || strings.Contains(w.Body.String(), "synthetic-refresh") {
				t.Fatalf("metadata outcome or redaction invalid: HTTP %d", w.Code)
			}
			if scenario.name == "uncertain" && (!response.Uncertain || response.Item == nil || response.Item.ID != item.ID || response.Item.Revision != item.Revision) {
				t.Fatal("uncertain outcome omitted current readback")
			}
			if scenario.name != "uncertain" && (response.Uncertain || response.Item != nil) {
				t.Fatal("definite outcome invented uncertain evidence")
			}
		})
	}
}
