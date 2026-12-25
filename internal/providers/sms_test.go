package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestExtractCodeAndCustomPoolLimit(t *testing.T) {
	if ExtractCode(map[string]any{"message": "OpenAI code: 123456"}) != "123456" {
		t.Fatal("code not extracted")
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"messages":[]}`)) }))
	defer s.Close()
	p := NewCustomPool([]string{"+8613800000000----" + s.URL})
	if _, e := p.GetNumber(context.Background()); e != nil {
		t.Fatal(e)
	}
}
func TestSMSBowerPlainTextProtocol(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("action") {
		case "getNumber":
			w.Write([]byte("ACCESS_NUMBER:abc:+12025550123"))
		case "getStatus":
			w.Write([]byte("STATUS_OK:654321"))
		case "setStatus":
			w.Write([]byte("ACCESS_CANCEL"))
		}
	}))
	defer s.Close()
	p := NewSMSBowerProvider("fixture-key", s.URL, "dr", "1")
	l, e := p.GetNumber(context.Background())
	if e != nil || l.ID != "abc" {
		t.Fatal(l, e)
	}
	c, e := p.GetCode(context.Background(), l)
	if e != nil || c != "654321" {
		t.Fatal(c, e)
	}
	if e = p.Release(context.Background(), l); e != nil {
		t.Fatal(e)
	}
}

func TestCustomPoolAcceptsTextareaAndFiltersOldCode(t *testing.T) {
	var calls int
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"messages":[{"id":"old","body":"code 111111","received_at":"2020-01-01T00:00:00Z"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"messages":[{"id":"old","body":"code 111111","received_at":"2020-01-01T00:00:00Z"},{"id":"new","body":"code 222222"}]}`))
	}))
	defer s.Close()
	p := NewCustomPool([]string{"+12025550123----" + s.URL})
	l, err := p.GetNumber(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	code, err := p.GetCode(context.Background(), l)
	if err != nil || code != "222222" {
		t.Fatalf("code=%q err=%v", code, err)
	}
}

func TestCustomPoolDeduplicatesPhoneAndCaps(t *testing.T) {
	p := NewCustomPool([]string{"+12025550123----https://a.example", "+12025550123----https://b.example"})
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.entries) != 1 || !strings.Contains(p.entries[0], "b.example") {
		t.Fatalf("entries=%#v", p.entries)
	}
}

func TestCustomPoolPrivateStateNeverResumesLeases(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"messages":[{"id":"old","text":"code 123456"}]}`))
	}))
	defer server.Close()
	entries := []string{"+12025550123----" + server.URL}
	original := NewCustomPool(entries)
	lease, err := original.GetNumber(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(original.PrivateState())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 3 || fields["entries"] == nil || fields["version"] == nil || fields["next"] == nil || strings.Contains(string(raw), lease.ID) {
		t.Fatal("private snapshot persisted live lease data")
	}
	var state CustomPoolState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	restored := NewCustomPool(entries)
	if err := restored.RestorePrivateState(state); err != nil {
		t.Fatal(err)
	}
	if code, err := restored.GetCode(t.Context(), lease); !IsTerminal(err) || code != "" {
		t.Fatal("old order remained available")
	}
	if _, err := restored.GetNumber(t.Context()); !IsTerminal(err) || calls.Load() != 1 {
		t.Fatal("restoration contacted the provider or reused a number")
	}
}
