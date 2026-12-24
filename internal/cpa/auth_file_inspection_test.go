package cpa

import (
	"errors"
	"reflect"
	"testing"

	"tosub2-go-port/internal/protocol"
)

func TestInspectAuthFilePreservesRejectionPriorityAndCompleteChecks(t *testing.T) {
	valid := testJWT(map[string]any{"client_id": protocol.DefaultCodexClientID, "exp": 1900000000})
	conflict := testJWT(map[string]any{"client_id": protocol.DefaultBPSClientID, "email": "other@example.invalid"})
	for _, tc := range []struct {
		name, access, id, last string
		want                   error
	}{
		{"valid", valid, "opaque", "", nil},
		{"invalid-last-refresh", valid, "opaque", "invalid-time", ErrInvalidAuthorization},
		{"malformed", "invalid.!.token", "opaque", "", ErrInvalidAuthorization},
		{"whitespace", " " + valid, "opaque", "", ErrInvalidAuthorization},
		{"client-before-email", conflict, "opaque", "", ErrUnsupportedAuthorization},
		{"client-before-malformed-id", conflict, "invalid.!.token", "", ErrUnsupportedAuthorization},
		{"client-before-malformed-access", "invalid.!.token", conflict, "", ErrUnsupportedAuthorization},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := testAccount()
			c := account["credentials"].(map[string]any)
			c["access_token"], c["id_token"], c["last_refresh"] = tc.access, tc.id, tc.last
			got, err := InspectAuthFile(account)
			if !errors.Is(err, tc.want) {
				t.Fatal("error priority changed", err)
			}
			if tc.want != nil && !reflect.DeepEqual(got, protocol.OAuthExportClaims{}) {
				t.Fatal("returned rejected claims")
			}
			if tc.want == nil && (got.Metadata.ExpiresAt != 1900000000 || got.Access["client_id"] != protocol.DefaultCodexClientID) {
				t.Fatal("lost validated metadata")
			}
		})
	}
}
