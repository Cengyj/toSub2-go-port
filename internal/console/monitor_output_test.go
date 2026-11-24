package console

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeMonitorOutputFixture(t *testing.T, root, id string, accounts []map[string]any) {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"type": "sub2api-data", "version": 1, "accounts": accounts})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub2api-import-oauth.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
