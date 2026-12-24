package application

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"tosub2-go-port/internal/accountquality"
	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/protocol"
	"tosub2-go-port/internal/transport"
)

func TestInventoryQualityUsesSavedPolicyAndSeparateReceipt(t *testing.T) {
	_, c := newQualityControllerFixture(t, jobs.AuthorizationMethodChatGPT)
	item := inventory.Item{ID: "distinct-inventory-source", Email: "stock@example.invalid", ClientID: protocol.DefaultCodexClientID, Workspace: "fixture-workspace", UserID: "owner"}
	account := map[string]any{"credentials": map[string]any{"access_token": "fixture-access", "email": item.Email, "client_id": item.ClientID, "chatgpt_account_id": item.Workspace, "chatgpt_user_id": item.UserID}}
	probes := 0
	c.transportFactory = func(string) (protocol.Doer, func(), error) {
		return qualityDoer(func(_ context.Context, r transport.Request) (*transport.Response, error) {
			probes++
			return qualitySyntheticResponse(r, false), nil
		}), func() {}, nil
	}
	var events []string
	record := func(code string) error { events = append(events, code); return nil }
	validate := func() error { return nil }
	guard, e := c.InventoryUploadCheck(t.Context(), item, account, validate, record)
	if e != nil || probes != 0 || guard() != nil {
		t.Fatal(e, probes)
	}
	enableQualityFixture(t, c, func(s *accountquality.Settings) { s.BlockDegraded = true })
	if !errors.Is(guard(), accountquality.ErrSuperseded) {
		t.Fatal("reused disabled gate after policy changed")
	}
	if _, e = c.InventoryUploadCheck(t.Context(), item, account, validate, record); e == nil || probes != 1 || len(events) != 2 || events[1] != "quality_probe_blocked" {
		t.Fatal(e, events, probes)
	}
	admitted := true
	if _, e := c.InventoryUploadCheck(t.Context(), item, account, func() error {
		if !admitted {
			return context.Canceled
		}
		return nil
	}, func(string) error { admitted = false; return nil }); !errors.Is(e, context.Canceled) || probes != 1 {
		t.Fatal("probe started after inventory admission closed", e, probes)
	}
	item.UserID = "other-user-in-same-workspace"
	if _, e := c.InventoryUploadCheck(t.Context(), item, account, validate, record); !errors.Is(e, ErrInsightGrantIdentity) || probes != 1 {
		t.Fatal("probe accepted another user's grant", e, probes)
	}
}

func TestInventoryRefreshBindsClientEndpointAndSingleAttempt(t *testing.T) {
	item := inventory.Item{State: "refreshing", OperationID: "synthetic-intent", Email: "stock@example.invalid",
		ClientID: protocol.DefaultCodexClientID, UserID: "owner", Workspace: "workspace"}
	creds := map[string]any{"client_id": item.ClientID, "chatgpt_user_id": item.UserID, "chatgpt_account_id": item.Workspace, "email": item.Email,
		"access_token": "synthetic-old-access", "refresh_token": "synthetic-old-refresh"}
	account := map[string]any{"credentials": creds}
	c := &AccountQualityController{cfg: config.Config{ProxyURL: "http://process-proxy.invalid:8080", AuthBase: "https://other.invalid"}}
	attempts, closed := 0, 0
	var networkErr error
	c.transportFactory = func(proxy string) (protocol.Doer, func(), error) {
		if proxy != c.cfg.ProxyURL {
			t.Fatal("effective process proxy was not used")
		}
		return qualityDoer(func(_ context.Context, req transport.Request) (*transport.Response, error) {
			attempts++
			form, err := url.ParseQuery(string(req.Body))
			if err != nil || len(form) != 3 || form.Get("client_id") != item.ClientID || form.Get("grant_type") != "refresh_token" || form.Get("refresh_token") != "synthetic-old-refresh" {
				t.Fatal("refresh request was not bound to this grant")
			}
			if req.Method != http.MethodPost || req.URL != "https://auth.openai.com/oauth/token" || !req.SingleAttempt || req.RetryBeforeSend || req.RetryReadOnly {
				t.Fatal("refresh request did not use the fixed single-attempt endpoint")
			}
			if networkErr != nil {
				return nil, networkErr
			}
			return &transport.Response{StatusCode: http.StatusOK, Body: []byte(`{"access_token":"synthetic-new-access","refresh_token":"synthetic-new-refresh","expires_in":3600}`)}, nil
		}), func() { closed++ }, nil
	}
	got, err := c.RefreshInventory(t.Context(), item, account)
	if err != nil || got.AccessToken != "synthetic-new-access" || got.RefreshToken != "synthetic-new-refresh" || attempts != 1 || closed != 1 {
		t.Fatal("single-attempt success", attempts, closed, err)
	}
	networkErr = context.DeadlineExceeded
	if _, err := c.RefreshInventory(t.Context(), item, account); !errors.Is(err, networkErr) || errors.Is(err, inventory.ErrRefreshUnsent) || attempts != 2 || closed != 2 {
		t.Fatal("ambiguous outcome was replayed or misclassified", attempts, closed, err)
	}
	setups := 0
	c.transportFactory = func(string) (protocol.Doer, func(), error) {
		setups++
		return nil, nil, errors.New("fixture transport unavailable")
	}
	if _, err := c.RefreshInventory(t.Context(), item, account); !errors.Is(err, inventory.ErrRefreshUnsent) || setups != 1 {
		t.Fatal("local transport initialization marked the grant as spent", err)
	}
	item.State = "accepted"
	if _, err := c.RefreshInventory(t.Context(), item, account); !errors.Is(err, inventory.ErrRefreshUnsent) || setups != 1 {
		t.Fatal("handed-off grant reached transport setup", err)
	}
	item.State = "refreshing"
	creds["client_id"] = protocol.DefaultBPSClientID
	if _, err := c.RefreshInventory(t.Context(), item, account); !errors.Is(err, ErrInsightGrantIdentity) || setups != 1 {
		t.Fatal("incompatible grant reached transport setup", err)
	}
}
