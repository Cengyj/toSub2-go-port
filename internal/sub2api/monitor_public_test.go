package sub2api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPublicMonitorStateCopiesOnlyPublicData(t *testing.T) {
	at := time.Unix(1600000000, 1).UTC()
	svc := &MonitorService{Config: MonitorConfig{Enabled: true, BaseURL: "https://service.invalid", GroupIDs: []int{3}, ExcludedPlanTypes: []string{"team"}, OpenAIRequestTimezone: "UTC"},
		State: MonitorState{CredentialRef: "secret-ref", InventoryUploadOptions: &UploadOptions{},
			Cooldowns: map[string]CooldownEntry{"secret-a": {Reason: "private"}}, Permanent: map[string]string{"secret-b": "private"},
			UpdatedAt: at, LastCheckAt: &at, LastResult: &MonitorSummary{Checked: 17, Trigger: "secret-trigger", RepairLimitation: "secret-text"}, LastError: "public warning", Version: 2}}
	st := svc.PublicState()
	raw, err := json.Marshal(st)
	if err != nil || strings.Contains(string(raw), "secret") || st.Cooldowns != nil || st.Permanent != nil || st.InventoryUploadOptions != nil || st.CredentialRef != "" {
		t.Fatal("public state contains private data")
	}
	if st.Version != 2 || !st.Enabled || !st.UpdatedAt.Equal(at) || !st.LastCheckAt.Equal(at) || st.LastResult.Checked != 17 || st.LastError != "public warning" || st.OpenAIRequestTimezone != "UTC" {
		t.Fatal("lost public data")
	}
	st.GroupIDs[0] = 77
	st.ExcludedPlanTypes[0] = "changed"
	st.LastResult.Checked = 0
	*st.LastCheckAt = time.Time{}
	next := svc.PublicState()
	if next.GroupIDs[0] != 3 || next.ExcludedPlanTypes[0] != "team" || next.LastResult.Checked != 17 || next.LastCheckAt.IsZero() || len(svc.State.Cooldowns) != 1 || len(svc.State.Permanent) != 1 {
		t.Fatal("public response aliases private state")
	}
	svc.State.LastResult.Trigger = "manual"
	svc.State.LastResult.RepairLimitation = ErrScopedRepairIdentity.Error()
	if got := svc.PublicState().LastResult; got.Trigger != "manual" || got.RepairLimitation != ErrScopedRepairIdentity.Error() {
		t.Fatal("known public explanation lost")
	}
}
