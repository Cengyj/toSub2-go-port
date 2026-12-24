package credentials

import "testing"

func TestCredentialStoreDefaultsToPersistentPlaintext(t *testing.T) {
	root := t.TempDir()
	s, err := NewSecureFileStore(root)
	if err != nil || s == nil || !s.PlaintextStorage() || s.Root != root {
		t.Fatalf("expected local plaintext storage in the configured root: %v", err)
	}
}
