package console

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Count the actual bytes returned over one local HTTP/1.1 connection. The
// payload check runs after the body is closed, outside the timing window.
type readMeter struct {
	net.Conn
	bytes *atomic.Int64
}

func (m readMeter) Read(p []byte) (int, error) {
	n, err := m.Conn.Read(p)
	m.bytes.Add(int64(n))
	return n, err
}

func BenchmarkLocalListTransport(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("rows-%d", count), func(b *testing.B) {
			s := localReadConsole(b, count, count)
			server := httptest.NewServer(s.Handler())
			defer server.Close()
			var received atomic.Int64
			transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if addr != server.Listener.Addr().String() {
					return nil, errors.New("fixture only accepts its local server")
				}
				conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return readMeter{conn, &received}, nil
			}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
			const list = "/api/jobs?page=1&pageSize=20"
			const query = "/api/jobs/query"
			const filter = `{"emails":["scale-0000@example.test","scale-0001@example.test"],"page":1,"pageSize":20}`
			for _, tc := range []struct{ name, method, path, request string }{
				{"history", "GET", historyReadPath, ""},
				{"full", "GET", list, ""},
				{"compact", "GET", list + "&selection=compact", ""},
				{"query-full", "POST", query, filter},
				{"query-compact", "POST", query + "?selection=compact", filter},
			} {
				b.Run(tc.name, func(b *testing.B) {
					read := func() ([]byte, int64, int64) {
						req, err := http.NewRequestWithContext(b.Context(), tc.method, server.URL+tc.path, strings.NewReader(tc.request))
						if err != nil {
							b.Fatal(err)
						}
						req.Header.Set("X-Console-Token", "synthetic-token")
						before := received.Load()
						start := time.Now()
						resp, err := client.Do(req)
						if err != nil {
							b.Fatal(err)
						}
						body, err := io.ReadAll(resp.Body)
						err = errors.Join(err, resp.Body.Close())
						elapsed := time.Since(start).Nanoseconds()
						if err != nil || resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || resp.Proto != "HTTP/1.1" || resp.Uncompressed {
							b.Fatal("unexpected loopback response", resp.StatusCode, err)
						}
						return body, received.Load() - before, elapsed
					}
					first, wire, _ := read()
					if tc.name == "history" {
						verifyHistoryRead(b, first, count)
					} else {
						verifyAccountIndex(b, first, count, tc.method == "POST")
					}
					size, digest := len(first), sha256.Sum256(first)
					var samples []int64
					b.ReportAllocs()
					for b.Loop() {
						body, transferred, ns := read()
						b.StopTimer()
						if transferred != wire || wire <= int64(size) || size != len(body) || digest != sha256.Sum256(body) {
							b.Fatal("payload or transfer size changed")
						}
						samples = append(samples, ns)
						b.StartTimer()
					}
					slices.Sort(samples)
					b.ReportMetric(float64(size), "response-B")
					b.ReportMetric(float64(wire), "wire-B")
					b.ReportMetric(float64(samples[len(samples)/2]), "p50-ns")
					b.ReportMetric(float64(samples[(len(samples)-1)*95/100]), "p95-ns")
				})
			}
		})
	}
}

func verifyAccountIndex(b *testing.B, data []byte, count int, filtered bool) {
	b.Helper()
	var page struct {
		Jobs, Selection []struct{ ID, Email string }
		Pagination      struct{ Total, TotalAll int }
	}
	total := count
	if filtered {
		total = 2
	}
	if err := json.Unmarshal(data, &page); err != nil || page.Pagination.Total != total || page.Pagination.TotalAll != count || len(page.Jobs) != min(20, total) || len(page.Selection) != total {
		b.Fatal("account scope changed", err)
	}
	for i, row := range page.Selection {
		id := fmt.Sprintf("scale-%04d", total-i-1)
		if row.ID != id || row.Email != id+"@example.test" || i < len(page.Jobs) && row != page.Jobs[i] {
			b.Fatal("row and selection mismatch", i)
		}
	}
}
