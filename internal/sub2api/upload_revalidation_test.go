package sub2api

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestUploadRejectsBareQueryBaseURLWithoutSendingRequests(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeUploadFixture(t, w, map[string]any{"data": map[string]any{"items": []any{}}})
	}))
	defer server.Close()
	_, err := New(Config{BaseURL: server.URL + "?", APIKey: testScopedKey}).Upload(t.Context(), uploadFixturePayload(uploadFixtureAccount("owner@example.test", "incoming-access")))
	if err == nil || requests.Load() != 0 || IsMutationOutcomeUnknown(err) {
		t.Fatalf("bare query reached a remote route: requests=%d err=%v", requests.Load(), err)
	}
}
