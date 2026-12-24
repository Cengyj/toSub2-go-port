package modelprobe

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func TestProbeReturns402WhileBodyIsStalled(t *testing.T) {
	for _, kind := range []string{"native", "fingerprint"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			bodyDeadline, release := context.WithTimeout(t.Context(), 3*time.Second)
			closed := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Read the POST so the HTTP/1 server can observe the client disconnecting.
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					t.Errorf("reading local probe request: %v", err)
					return
				}
				if calls.Add(1) > 1 {
					w.WriteHeader(http.StatusConflict)
					return
				}
				w.WriteHeader(http.StatusPaymentRequired)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					close(closed)
				case <-bodyDeadline.Done():
				}
			}))
			defer server.Close()
			defer release()

			var wire interface {
				protocol.Doer
				Close()
			}
			var err error
			if kind == "native" {
				wire, err = transport.NewNativeClient("", nil)
			} else {
				wire, err = transport.NewFingerprintClientExact("chrome_133", "", nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			defer wire.Close()
			client := Client{Transport: fixtureDoer(func(ctx context.Context, req transport.Request) (*transport.Response, error) {
				// Send only to loopback and report the logical URL at both receipt points.
				endpoint, err := url.Parse(req.URL)
				if err != nil {
					return nil, err
				}
				req.URL = server.URL + endpoint.Path
				if onHeaders := req.OnResponseHeaders; onHeaders != nil {
					req.OnResponseHeaders = func(r *transport.Response) error {
						r.URL = endpoint
						return onHeaders(r)
					}
				}
				r, err := wire.Do(ctx, req)
				if r != nil {
					r.URL = endpoint
				}
				return r, err
			})}

			// The test releases the stalled body before the probe's own timeout.
			result, err := client.Probe(t.Context(), testCredentials(), Options{Model: "synthetic-model", TimeoutSeconds: 30})
			failure := requireProbeError(t, result, err, "http_error")
			if bodyDeadline.Err() != nil || failure.HTTPStatus != http.StatusPaymentRequired || calls.Load() != 1 {
				t.Fatalf("status=%d requests=%d body released=%t", failure.HTTPStatus, calls.Load(), bodyDeadline.Err() != nil)
			}
			select {
			case <-closed:
			case <-bodyDeadline.Done():
				t.Fatal("the 402 response is still open")
			}
		})
	}
}

func TestProbe402HeadersRespectCancellationAndResponseURL(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, want string
		status               int
		cancelBeforeHeaders  bool
	}{
		{"canceled before 402", codexResponsesURL, "canceled", http.StatusPaymentRequired, true},
		{"canceled after 402", codexResponsesURL, "http_error", http.StatusPaymentRequired, false},
		{"substituted 402", "https://other.invalid/responses", "redirect_blocked", http.StatusPaymentRequired, false},
		{"canceled during SSE", codexResponsesURL, "canceled", http.StatusOK, false},
		{"canceled during other error body", codexResponsesURL, "canceled", http.StatusServiceUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outer, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := Client{Transport: fixtureDoer(func(ctx context.Context, req transport.Request) (*transport.Response, error) {
				endpoint, err := url.Parse(tc.endpoint)
				if err != nil {
					return nil, err
				}
				r := &transport.Response{StatusCode: tc.status, URL: endpoint}
				if tc.cancelBeforeHeaders {
					cancel()
				}
				if req.OnResponseHeaders != nil {
					err = req.OnResponseHeaders(r)
				}
				if tc.status != http.StatusPaymentRequired && (ctx.Err() != nil || err != nil) {
					t.Errorf("probe stopped at HTTP %d headers before caller cancellation", tc.status)
				}
				cancel()
				return r, errors.Join(err, ctx.Err())
			})}
			result, err := client.Probe(outer, testCredentials(), Options{Model: "synthetic-model"})
			if failure := requireProbeError(t, result, err, tc.want); failure.HTTPStatus != tc.status {
				t.Fatalf("status=%d, want %d", failure.HTTPStatus, tc.status)
			}
		})
	}
}
