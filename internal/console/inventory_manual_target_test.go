package console

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestInventoryManualTargetProjection(t *testing.T) {
	s := localReadConsole(t, 12, 0)
	const target = "/api/inventory/targets/sub2api"
	const manual = target + "?view=manual"
	const token = "synthetic-token"
	if got := frontendRequest(s, http.MethodGet, manual, nil, ""); got.Code != http.StatusForbidden {
		t.Fatal("accepted unauthenticated review", got.Code)
	}
	read := func(path string) map[string]json.RawMessage {
		t.Helper()
		res := frontendRequest(s, http.MethodGet, path, nil, token)
		var view map[string]json.RawMessage
		if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(res.Body.Bytes(), &view) != nil {
			t.Fatal("invalid target status", res.Code)
		}
		return view
	}
	full, view := read(target), read(manual)
	var policy map[string]json.RawMessage
	if len(view) != 3 || string(view["running"]) != "false" || string(full["connection"]) != string(view["connection"]) ||
		json.Unmarshal(view["policy"], &policy) != nil || len(policy) != 1 || string(policy["revision"]) != "0" ||
		full["lastRun"] == nil || full["observation"] == nil || read(target + "?view=default")["lastRun"] == nil {
		t.Fatal("wrong projection or incompatible default status")
	}
	bad := filepath.Join(s.cfg.OutputRoot, "inventory-control-v1", "sub2api", "runs", "local-00000000.json")
	if err := privatefile.Write(t.Context(), bad, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if res := frontendRequest(s, http.MethodGet, target, nil, token); res.Code < 500 {
		t.Fatal("full status concealed a damaged journal", res.Code)
	}
	if len(read(manual)) != 3 {
		t.Fatal("unrelated journal changed manual review")
	}
}
