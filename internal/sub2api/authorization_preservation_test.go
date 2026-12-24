package sub2api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMutationNumberDecodingRejectsTrailingJSON(t *testing.T) {
	for _, body := range []string{`{"ok":true} {"success":false}`, `{"ok":true} trailing-synthetic-value`} {
		t.Run(body, func(t *testing.T) {
			writes := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writes++
				fmt.Fprint(w, body)
			}))
			defer server.Close()
			_, err := New(Config{BaseURL: server.URL, APIKey: testScopedKey}).Update(t.Context(), "12", map[string]any{"status": "active"})
			if !errors.Is(err, ErrMutationOutcomeUnknown) || writes != 1 || strings.Contains(err.Error(), "trailing-synthetic") {
				t.Fatalf("trailing JSON accepted, replayed or leaked: writes=%d error=%v", writes, err)
			}
		})
	}
}

func TestPreservedJSONNumbersKeepExactIntegerCompatibility(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		want  int64
		valid bool
	}{
		{"1", 1, true}, {"1.0", 1, true}, {"1e2", 100, true},
		{"0", 0, true}, {"-0", 0, true}, {"0.0", 0, true}, {"0e2", 0, true},
		{"9007199254740991", 9007199254740991, true},
		{"1.00000000000000001", 0, false}, {"9007199254740990.1", 0, false},
		{"9007199254740993", 0, false}, {"1e1000000", 0, false}, {"1e-1000000", 0, false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			got, valid := nonnegativeInteger(json.Number(tc.raw))
			if got != tc.want || valid != tc.valid {
				t.Fatalf("integer=(%d,%t) want=(%d,%t)", got, valid, tc.want, tc.valid)
			}
		})
	}
}
