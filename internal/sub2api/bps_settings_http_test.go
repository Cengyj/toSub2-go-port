package sub2api

import (
	"encoding/json"
	"testing"
)

// These expectations describe the user's import template independently of the
// production helper. The latest template explicitly selects nine models.
func bpsDefaultConfigurationFixture() map[string]any {
	return map[string]any{
		"openai_excel_bps": true,
		"openai_excel_bps_models": []string{
			"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "gpt-6-astra",
			"gpt-6.1-sol", "gpt-6.1-terra", "gpt-6-sol", "gpt-6-luna", "codex-auto-review",
		},
		"openai_excel_bps_config_mode":                   "initial",
		"openai_excel_bps_ignore_encrypted_content":      true,
		"openai_excel_bps_omit_unsupported_tools":        true,
		"openai_excel_bps_auto_disable_on_403":           true,
		"openai_excel_bps_auto_move_on_403":              true,
		"openai_excel_bps_403_target_group_id":           0,
		"openai_excel_bps_403_recovery_interval_minutes": 60,
	}
}

func assertBPSDefaultConfiguration(t *testing.T, extra map[string]any) {
	t.Helper()
	assertBPSConfigurationFields(t, extra, bpsDefaultConfigurationFixture())
}

func assertBPSConfigurationFields(t *testing.T, extra, want map[string]any) {
	t.Helper()
	for field, expected := range want {
		got, present := extra[field]
		actualJSON, err := json.Marshal(got)
		expectedJSON, expectedErr := json.Marshal(expected)
		if !present || err != nil || expectedErr != nil || string(actualJSON) != string(expectedJSON) {
			t.Errorf("BPS configuration field %s was missing or changed", field)
		}
	}
}
