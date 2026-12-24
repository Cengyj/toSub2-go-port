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

func TestBuildUploadPayloadRoutesKnownClientsAndAppliesBPSDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, client string
		marker       bool
		keepModels   bool
	}{
		{"bps", protocol.DefaultBPSClientID, true, true},
		{"chatgpt", protocol.DefaultCodexClientID, false, false},
		{"custom-client", "fixture-other-client", false, false},
		{"unspecified", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := uploadFixtureAccount("owner@example.test", "fixture-access")
			sourceExtra := source["extra"].(map[string]any)
			sourceExtra["openai_excel_bps"] = true
			sourceExtra["openai_excel_bps_models"] = []string{"configured-model"}
			if tc.client != "" {
				sourceExtra["client_id"] = tc.client // Older exports stored this only in extra.
			}
			before, _ := json.Marshal(source)
			payload, err := BuildUploadPayload([]map[string]any{source}, UploadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			built := payload["accounts"].([]any)[0].(map[string]any)
			for name, account := range map[string]map[string]any{"build": built, "decode": nil} {
				if name == "decode" {
					decoded, _, decodeErr := decodeOAuthUpload(uploadFixturePayload(source))
					if decodeErr != nil {
						t.Fatal(decodeErr)
					}
					account = decoded[0].account
				}
				extra := account["extra"].(map[string]any)
				if extra["openai_excel_bps"] != tc.marker {
					t.Errorf("%s routed the selected OAuth client incorrectly", name)
				}
				_, hasModels := extra["openai_excel_bps_models"]
				if hasModels != tc.keepModels {
					t.Errorf("%s produced the wrong model configuration for the selected client", name)
				}
				if tc.client == protocol.DefaultBPSClientID {
					want := bpsDefaultConfigurationFixture()
					want["openai_excel_bps_models"] = []string{"configured-model"}
					assertBPSConfigurationFields(t, extra, want)
				} else if tc.client == "" {
					got, _ := json.Marshal(extra["openai_excel_bps_models"])
					if string(got) != `["configured-model"]` {
						t.Error("unidentified client lost its original model selection")
					}
				}
			}
			after, _ := json.Marshal(source)
			if string(before) != string(after) {
				t.Fatal("payload normalization mutated the source export")
			}
		})
	}
	plain := uploadFixtureAccount("owner@example.test", "fixture-access")
	plain["credentials"].(map[string]any)["client_id"] = protocol.DefaultBPSClientID
	payload, err := BuildUploadPayload([]map[string]any{plain}, UploadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	built := payload["accounts"].([]any)[0].(map[string]any)
	assertBPSDefaultConfiguration(t, built["extra"].(map[string]any))
	if built["credentials"].(map[string]any)["model_mapping_mode"] != "whitelist" {
		t.Fatal("BPS upload omitted the configured model mapping default")
	}
}
