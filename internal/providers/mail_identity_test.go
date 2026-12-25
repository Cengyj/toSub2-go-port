package providers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCustomPoolDistinguishesLargeNumericMessageIDs(t *testing.T) {
	var fresh atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := "9007199254740992"
		if fresh.Load() {
			id = "9007199254740993"
		}
		_, _ = w.Write([]byte(`{"messages":[{"id":` + id + `,"code":"654321"}]}`))
	}))
	defer server.Close()
	pool := NewCustomPool([]string{"+12025550123----" + server.URL})
	lease, err := pool.GetNumber(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.GetCode(t.Context(), lease); !errors.Is(err, ErrWaiting) {
		t.Fatal("baseline message was accepted", err)
	}
	fresh.Store(true)
	if code, err := pool.GetCode(t.Context(), lease); err != nil || code != "654321" {
		t.Fatalf("a new message sharing the old code was suppressed: code=%q error=%v", code, err)
	}
	if _, err := pool.GetCode(t.Context(), lease); !errors.Is(err, ErrWaiting) {
		t.Fatal("same new message was accepted twice", err)
	}
}

func TestCustomPoolRefusesPersistedMessageBaseline(t *testing.T) {
	for _, raw := range []string{
		`{"entries":["+12025550123----https://pool.invalid/only"],"next":1,"leases":{"custom-fixture":{"url":"https://pool.invalid/only","seen":{"fixture":true},"requested":1}}}`,
		`{"version":1,"entries":["+12025550123----https://pool.invalid/only"],"next":1,"leases":{}}`,
	} {
		var s CustomPoolState
		if json.Unmarshal([]byte(raw), &s) == nil || s.Next != 0 || len(s.Entries) != 0 {
			t.Fatal("persisted message baseline accepted")
		}
	}
}
