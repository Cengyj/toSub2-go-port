package sub2api

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"tosub2-go-port/internal/protocol"
)

func oauthMetadataFixtureJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "synthetic." + base64.RawURLEncoding.EncodeToString(raw) + ".fixture"
}

func TestUploadOnlyUsesCompatibleClientEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, source, field string
		value               any
		accepted            bool
	}{
		{"legacy extra", "extra", "client_id", protocol.DefaultCodexClientID, true},
		{"credential", "credentials", "client_id", protocol.DefaultCodexClientID, true},
		{"trim legacy client", "credentials", "client_id", " " + protocol.DefaultCodexClientID + " ", true},
		{"unidentified legacy", "credentials", "other", true, true},
		{"foreign credential", "credentials", "client_id", "foreign-client", false},
		{"foreign extra", "extra", "client_id", "foreign-client", false},
		{"foreign access token", "credentials", "access_token", oauthMetadataFixtureJWT(t, map[string]any{"azp": "foreign-client"}), false},
		{"foreign ID token", "credentials", "id_token", oauthMetadataFixtureJWT(t, map[string]any{"aud": "foreign-client"}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := uploadFixtureAccount("owner@example.test", "fixture-access")
			source[tc.source].(map[string]any)[tc.field] = tc.value
			before, _ := json.Marshal(source)
			payload, buildErr := BuildUploadPayload([]map[string]any{source}, UploadOptions{})
			decoded, _, decodeErr := decodeOAuthUpload(uploadFixturePayload(source))
			_, scopedErr := BuildScopedCodexImport(source, false)
			for stage, err := range map[string]error{"build": buildErr, "decode": decodeErr, "scoped": scopedErr} {
				if (err == nil) != tc.accepted {
					t.Fatalf("%s accepted=%v err=%v", stage, err == nil, err)
				}
			}
			if tc.accepted && tc.field == "client_id" {
				built := payload["accounts"].([]any)[0].(map[string]any)
				for _, account := range []map[string]any{built, decoded[0].account} {
					for _, field := range []string{"credentials", "extra"} {
						if account[field].(map[string]any)["client_id"] != protocol.DefaultCodexClientID {
							t.Fatalf("lost client in %s", field)
						}
					}
				}
			}
			after, _ := json.Marshal(source)
			if string(before) != string(after) {
				t.Fatal("payload normalization mutated the source export")
			}
		})
	}
}

func TestForeignClientCannotAuthorizeRepair(t *testing.T) {
	for _, row := range []map[string]any{repairLocal(), repairFixture(1)} {
		row["credentials"].(map[string]any)["client_id"] = "foreign-client"
		if _, err := InspectRepairAccount(row); err == nil {
			t.Fatal("foreign remote client qualified for automatic login")
		}
		if _, err := RepairIdentity(row); err == nil {
			t.Fatal("foreign client qualified for replacement")
		}
	}
}
