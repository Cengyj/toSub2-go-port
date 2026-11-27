package testsupport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

// LegacyPendingStock recreates the final public item record of an import made
// before automatic enrollment. The sealed material and its binding stay intact.
func LegacyPendingStock(t *testing.T, root, id string) {
	t.Helper()
	path := filepath.Join(root, "credential-inventory", "v1", "items", id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]json.RawMessage
	var item map[string]json.RawMessage
	var history []map[string]json.RawMessage
	if json.Unmarshal(data, &rec) != nil || json.Unmarshal(rec["item"], &item) != nil ||
		json.Unmarshal(item["history"], &history) != nil || len(history) == 0 || string(item["code"]) != `"SAVED_AVAILABLE"` {
		t.Fatal("expected a newly imported fixture")
	}
	for _, entry := range []map[string]json.RawMessage{item, history[len(history)-1]} {
		entry["state"], entry["code"] = json.RawMessage(`"pending"`), json.RawMessage(`"SAVED_PENDING_ACTIVATION"`)
	}
	delete(item, "enabledAt")
	item["useTargetSettings"] = json.RawMessage("false")
	encode := func(value any) json.RawMessage {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	item["history"] = encode(history)
	rec["item"] = encode(item)
	if err := privatefile.Write(t.Context(), path, encode(rec)); err != nil {
		t.Fatal(err)
	}
}
