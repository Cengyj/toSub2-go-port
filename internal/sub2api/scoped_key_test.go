package sub2api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testScopedKey = "adm_sc_0123456789abcdef01234567_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestScopedOnlyKeysRejectedBeforeAnyRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("invalid credentials reached %s", r.URL.Path) }))
	defer server.Close()
	for _, key := range []string{"adm_old", "sk-user", "adm_sc_short", strings.ToUpper(testScopedKey), testScopedKey + "\n", testScopedKey + "1", testScopedKey[:len(testScopedKey)-1]} {
		if !errors.Is(ValidateScopedAdminKey(key), ErrScopedAdminKey) {
			t.Fatal("invalid wire format")
		}
		_, err := New(Config{BaseURL: server.URL, APIKey: key}).Groups(t.Context())
		if !errors.Is(err, ErrScopedAdminKey) || strings.Contains(SafeError(err), key) {
			t.Fatal("invalid key passed or was exposed")
		}
	}
	if err := ValidateScopedAdminKey(testScopedKey); err != nil {
		t.Fatal("valid fixture rejected", err)
	}
}
