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
	savePoolPolicy(t, s, "cpa", true)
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

func TestPoolMonitorLegacyInstanceCannotRevivePoliciesAfterPeerMigration(t *testing.T) {
	s, _ := sharedMonitorFixture(t)
	connectSharedMonitors(t, s, "https://sub2.synthetic.invalid", "https://cpa.synthetic.invalid")
	safetyInventoryPolicy(t, s, "sub2api", true, false)
	stale := NewServer(s.cfg, s.jobs, embed.FS{}, nil, s.monitorVault)
	t.Cleanup(stale.Close)
	if stale.poolMonitor.Version != 1 {
		t.Fatal("test requires a legacy reader before migration")
	}
	body := unifiedPoolPolicyBody(t, s, "inventory", "sub2api")
	policy := body["inventoryPolicy"].(replenish.Policy)
	policy.Enabled, policy.TargetCount = false, 83
	body["inventoryPolicy"] = policy
	applyUnifiedPool(t, s, body)
	if _, err := stale.replenish.ExportPolicy("sub2api"); !errors.Is(err, replenish.ErrPolicyUnreadable) {
		t.Fatalf("legacy instance reused superseded policy after peer migration: %v", err)
	}
	if _, err := stale.replenish.AutomaticTarget(); err == nil {
		t.Fatal("legacy instance reused superseded automatic selection")
	}
	if policy, err := s.replenish.ExportPolicy("sub2api"); err != nil || policy.Enabled || policy.TargetCount != 83 {
		t.Fatal("authoritative policy changed after stale read", err)
	}
}
