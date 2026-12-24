package sub2api

import (
	"testing"
	"tosub2-go-port/internal/protocol"
)

func TestUploadRequiresConsistentOAuthClient(t *testing.T) {
	local := uploadFixtureAccount("owner@example.test", "fixture-access")
	local["extra"].(map[string]any)["client_id"] = protocol.DefaultBPSClientID
	accounts, _, err := decodeOAuthUpload(uploadFixturePayload(local))
	if err != nil || accounts[0].account["credentials"].(map[string]any)["client_id"] != protocol.DefaultBPSClientID {
		t.Fatal("metadata OAuth client was not included in upload credentials")
	}
	local["credentials"].(map[string]any)["client_id"] = protocol.DefaultCodexClientID
	if _, _, err := decodeOAuthUpload(uploadFixturePayload(local)); err == nil {
		t.Fatal("conflicting OAuth clients accepted before upload")
	}
}
