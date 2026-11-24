package inventoryremote

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"tosub2-go-port/internal/cpa"
	"tosub2-go-port/internal/sub2api"
)

// The fixture runs *inside* a newly created isolated target container. There
// is intentionally no configurable hostname, target path or account input.
func TestIsolatedReleaseFixture(t *testing.T) {
	kind := os.Getenv("TOSUB2_ISOLATED_INVENTORY_TARGET")
	var a Adapter
	var err error
	switch kind {
	case "cpa":
		a, err = NewCPA(cpa.Config{BaseURL: "http://127.0.0.1:8317", APIKey: "disposable-inventory-fixture", Timeout: 3 * time.Second})
	case "sub2api":
		a, err = NewSub2API(sub2api.Config{BaseURL: "http://127.0.0.1:8080", APIKey: "adm_sc_aaaaaaaaaaaaaaaaaaaaaaaa_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Timeout: 3 * time.Second}, sub2api.UploadOptions{})
	case "":
		t.Skip("optional release container fixture")
	default:
		t.Fatal("unsupported isolated fixture")
	}
	if err != nil {
		t.Fatal(err)
	}
	o, err := a.Observe(t.Context(), 0)
	if err != nil || !o.Complete || len(o.Records) != 0 {
		if kind == "sub2api" && errors.Is(err, ErrManagementLocked) && !o.Complete {
			// Distinguish the release's operator acknowledgement from an
			// unrelated proxy lock. Limit the request to this fresh instance.
			client := a.(*subTarget)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, client.base+"/api/v1/admin/accounts?page=1&page_size=100&platform=openai", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header = client.header.Clone()
			transport := *client.client
			transport.Timeout = 3 * time.Second
			resp, err := transport.Do(req)
			if err != nil {
				t.Fatal("isolated lock confirmation failed")
			}
			var lock struct {
				Code     string `json:"code"`
				Metadata struct {
					Version string `json:"version"`
				} `json:"metadata"`
			}
			decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&lock)
			resp.Body.Close()
			if decodeErr != nil || resp.StatusCode != http.StatusLocked || lock.Code != "ADMIN_COMPLIANCE_ACK_REQUIRED" || lock.Metadata.Version == "" {
				t.Fatal("target returned a different lock contract")
			}
			t.Logf("scoped key authenticated, release requires administrator acknowledgement %s", lock.Metadata.Version)
			return
		}
		t.Fatalf("expected new empty instance, found %d records: %v", len(o.Records), err)
	}
	d, err := a.Prepare(syntheticAccount(35), "isolated-container-acceptance", 0)
	if err != nil {
		t.Fatal(err)
	}
	id, err := a.Create(t.Context(), d)
	if err != nil || id == "" {
		t.Fatalf("synthetic create receipt unavailable: %v", err)
	}
	o, err = a.Observe(t.Context(), 0)
	if err != nil || !o.Complete || len(o.Records) != 1 {
		t.Fatalf("post-dispatch observation returned %d: %v", len(o.Records), err)
	}
	r := o.Records[0]
	if r.RemoteID != id || r.Binding != d.Binding || !r.InScope || r.State == Normal || r.CleanupProof != "" {
		t.Fatalf("post-dispatch projection binding=%t in-scope=%t state=%s reason=%s", r.Binding == d.Binding, r.InScope, r.State, r.Reason)
	}
	if kind == "sub2api" {
		if !o.IdentitiesRedacted || r.Email != "" || r.UserID != "" || r.AccountID != "" || r.QuotaID != "" || r.Generation != "" || r.Short.Status != "unknown" || r.Week.Status != "unknown" {
			t.Fatal("scoped account projection claimed grant identity or measured quota")
		}
		if _, err := a.Create(t.Context(), d); !errors.Is(err, ErrUnsent) || !errors.Is(err, ErrScopedIdentity) {
			t.Fatal("existing redacted OAuth did not prevent a second dispatch")
		}
	} else if r.Email != d.Email || r.UserID != d.UserID || r.AccountID != d.AccountID {
		t.Fatal("CPA projection lost the synthetic OAuth identity")
	}
	t.Logf("empty complete listing, one synthetic creation, matching single remote binding, health=%s reason=%s", r.State, r.Reason)
}

// Probe immediately exits once the loopback server accepts connections. Release
// images differ in the diagnostic commands they install.
func TestIsolatedReleaseReady(t *testing.T) {
	var addr string
	switch os.Getenv("TOSUB2_ISOLATED_INVENTORY_TARGET") {
	case "cpa":
		addr = "127.0.0.1:8317"
	case "sub2api":
		addr = "127.0.0.1:8080"
	default:
		t.Skip("optional release container fixture")
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("isolated target did not start")
}
