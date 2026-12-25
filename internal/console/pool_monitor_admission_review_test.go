package console

import (
	"embed"
	"errors"
	"sync"
	"testing"

	"tosub2-go-port/internal/replenish"
)

// Reapplying an unchanged connection must not turn its temporary runtime gate
// into a permanent admission rejection for an otherwise eligible queued job.
func TestPoolMonitorAdmissionUsesOneConfigurationSnapshot(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	applyPoolV3(t, s, repairAdmissionBody(t, s, "cpa"))
	var workers sync.WaitGroup
	start := make(chan struct{})
	errors := make(chan error, 2)
	workers.Go(func() {
		<-start
		for range 100 {
			s.poolMonitorMu.Lock()
			err := s.applyPoolMonitorLocked()
			s.poolMonitorMu.Unlock()
			if err != nil {
				errors <- err
				return
			}
		}
	})
	workers.Go(func() {
		<-start
		for range 100 {
			release, err := s.guardAccountMonitor(t.Context(), "cpa")
			if err != nil {
				errors <- err
				return
			}
			release()
		}
	})
	close(start)
	workers.Wait()
	close(errors)
	for err := range errors {
		t.Errorf("unchanged active configuration was rejected: %v", err)
	}
}

func TestPoolMonitorStaleInstanceCannotReviveStandalonePoliciesAfterPeerEdit(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	safetyInventoryPolicy(t, s, "sub2api", true, false)
	stale := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(stale.Close)
	if p, err := stale.replenish.ExportPolicy("sub2api"); err != nil || p.Enabled || p.Revision != 0 {
		t.Fatal("standalone policy affected a fresh v3 reader", err)
	}
	body := pipelinePoolPolicyBody(t, s, "cpa", false)
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.Enabled, policy.TargetCount = false, 83
	body["inventoryPolicy"] = policy
	applyUnifiedPool(t, s, body)
	if _, err := stale.replenish.ExportPolicy("sub2api"); !errors.Is(err, replenish.ErrPolicyUnreadable) {
		t.Fatalf("stale instance reused superseded policy after peer save: %v", err)
	}
	if _, err := stale.replenish.AutomaticTarget(); err == nil {
		t.Fatal("stale instance reused superseded automatic selection")
	}
	if policy, err := s.replenish.ExportPolicy("cpa"); err != nil || policy.Enabled || policy.TargetCount != 83 {
		t.Fatal("authoritative policy changed after stale read", err)
	}
}
