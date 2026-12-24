package sub2api

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"tosub2-go-port/internal/protocol"
)

func TestScopedUploadRejectsConflictingMemberBeforeAnyBatchWrite(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected remote request", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	first := uploadFixtureAccount("first@example.test", "first-opaque-access")
	conflict := uploadFixtureAccount("owner@example.test", "fixture."+base64.RawURLEncoding.EncodeToString([]byte(`{"email":"owner@example.test","auth":{"chatgpt_user_id":"other-member"}}`))+".signature")
	conflict["credentials"].(map[string]any)["chatgpt_user_id"] = "expected-member"
	_, err := New(Config{BaseURL: server.URL, APIKey: testScopedKey}).Upload(t.Context(), uploadFixturePayload(first, conflict))
	if !errors.Is(err, protocol.ErrOAuthExportIdentity) || IsMutationOutcomeUnknown(err) || requests.Load() != 0 {
		t.Fatalf("conflicting member reached batch dispatch: requests=%d error=%v", requests.Load(), err)
	}
}
