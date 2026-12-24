package replenish

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func withoutAdvanceFields(t *testing.T, p Policy) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"advanceVersion", "advanceEnabled", "lifetimeMinutes", "leadMinutes", "advancePercent"} {
		delete(fields, key)
	}
	return fields
}

func TestLegacyAdvancePolicyDefaultsWithoutRewriting(t *testing.T) {
	for _, tc := range []struct {
		target string
		schema int
		scope  string
	}{{"cpa", 1, SourceAll}, {"cpa", 2, SourceAll}, {"cpa", 3, SourceProject}, {"sub2api", 4, SourceAll}} {
		t.Run(tc.target+string(rune('0'+tc.schema)), func(t *testing.T) {
			x := setup(t)
			old := DefaultPolicy()
			old.Revision, old.ConfigRevision, old.SourceScope = 7, x.c.Revision, tc.scope
			if tc.schema == 1 {
				old.QuotaBasis = ""
			}
			path := x.svc.path(tc.target, "policy")
			if err := commit(t.Context(), path, map[string]any{"Schema": tc.schema, "Policy": withoutAdvanceFields(t, old)}); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			first, err := x.svc.policy(tc.target)
			if err != nil || first.AdvanceVersion != 1 || first.AdvanceEnabled || first.AdvancePercent != 50 || first.LifetimeMinutes != 0 || first.LeadMinutes != 0 || first.Revision != old.Revision {
				t.Fatalf("legacy advance defaults: %+v, %v", first, err)
			}
			again, err := x.svc.policy(tc.target)
			if err != nil || again != first {
				t.Fatalf("repeat read changed policy: %+v, %v", again, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatal("reading legacy advance defaults rewrote the file", err)
			}
			if _, err = x.svc.Save(t.Context(), tc.target, first); err != nil {
				t.Fatal(err)
			}
			var disk storedPolicy
			wantSchema := max(tc.schema, 2)
			if err = read(path, &disk); err != nil || disk.Schema != wantSchema || disk.Policy.AdvanceEnabled || disk.Policy.AdvancePercent != 50 || disk.Policy.AdvanceVersion != 1 {
				t.Fatalf("disabled legacy behavior changed format unnecessarily: %+v, %v", disk, err)
			}
		})
	}
}

func TestAdvancePolicyLegacyClientPreservesConditionAndDowngradeFence(t *testing.T) {
	x := setup(t)
	p := x.p
	p.CountEnabled, p.QuotaEnabled, p.AdvanceEnabled = false, false, true
	p.LifetimeMinutes, p.LeadMinutes, p.AdvancePercent = 120, 20, 50
	saved, err := x.svc.Save(t.Context(), "cpa", p)
	if err != nil {
		t.Fatal("advance-only enabled policy was rejected", err)
	}
	var oldClient Policy
	data, err := json.Marshal(withoutAdvanceFields(t, saved))
	if err != nil || json.Unmarshal(data, &oldClient) != nil {
		t.Fatal("prepare old client", err)
	}
	oldClient.IntervalMinutes = 3
	again, err := x.svc.Save(t.Context(), "cpa", oldClient)
	if err != nil || !again.AdvanceEnabled || again.LifetimeMinutes != 120 || again.LeadMinutes != 20 || again.AdvancePercent != 50 || again.IntervalMinutes != 3 {
		t.Fatalf("old client erased advance-only condition: %+v, %v", again, err)
	}
	checkSchema := func() {
		t.Helper()
		var disk storedPolicy
		if err := read(x.svc.path("cpa", "policy"), &disk); err != nil || disk.Schema != 5 {
			t.Fatalf("old binaries could ignore advance batches: schema %d, %v", disk.Schema, err)
		}
	}
	checkSchema()
	again.AdvanceEnabled, again.CountEnabled = false, true
	again, err = x.svc.Save(t.Context(), "cpa", again)
	if err != nil {
		t.Fatal(err)
	}
	checkSchema()
	restarted, err := New(x.svc.dataRoot, x.repo, x.svc.deps)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(t.Context())
	readback, err := restarted.policy("cpa")
	if err != nil || readback != again {
		t.Fatalf("disabled advance parameters lost across restart: %+v, %v", readback, err)
	}
}

func TestAdvancePolicyValidationAndRunSnapshot(t *testing.T) {
	x := setup(t)
	p := x.p
	p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes = true, 120, 20
	path := x.svc.path("cpa", "policy")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Policy){
		"missing lifetime": func(p *Policy) { p.LifetimeMinutes = 0 },
		"missing lead":     func(p *Policy) { p.LeadMinutes = 0 },
		"lead at lifetime": func(p *Policy) { p.LeadMinutes = p.LifetimeMinutes },
		"negative lifetime": func(p *Policy) {
			p.AdvanceEnabled, p.LifetimeMinutes = false, -1
		},
		"negative lead": func(p *Policy) { p.AdvanceEnabled, p.LeadMinutes = false, -1 },
		"lifetime too long": func(p *Policy) {
			p.AdvanceEnabled, p.LifetimeMinutes = false, maxLifetimeMinutes+1
		},
		"lead too long": func(p *Policy) { p.AdvanceEnabled, p.LeadMinutes = false, maxLifetimeMinutes+1 },
		"negative percent": func(p *Policy) {
			p.AdvanceEnabled, p.AdvancePercent = false, -1
		},
		"percent too large": func(p *Policy) { p.AdvanceEnabled, p.AdvancePercent = false, 101 },
	} {
		t.Run(name, func(t *testing.T) {
			bad := p
			change(&bad)
			if _, err := x.svc.Save(t.Context(), "cpa", bad); !errors.Is(err, ErrPolicy) {
				t.Fatal("invalid advance policy was accepted", err)
			}
		})
	}
	bad := p
	bad.AdvanceVersion = 2
	if _, err = x.svc.Save(t.Context(), "cpa", bad); !errors.Is(err, ErrAdvanceVersion) {
		t.Fatal("unknown advance semantics accepted", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected policy changed saved policy", err)
	}
	// An explicit 0% is valid and must remain 0 after reading, rather than
	// silently applying the default or granting a minimum of one spare.
	p.AdvancePercent, p.LifetimeMinutes = 0, maxLifetimeMinutes
	p, err = x.svc.Save(t.Context(), "cpa", p)
	if err != nil {
		t.Fatal(err)
	}
	readback, err := x.svc.policy("cpa")
	if err != nil || readback.AdvancePercent != 0 {
		t.Fatal("explicit zero reserve percent did not survive readback", err)
	}
	run, err := x.svc.Act(t.Context(), "cpa", "observe", newID(), p.Revision, x.c.Revision)
	if err != nil || run.PolicySnapshot == nil || !run.PolicySnapshot.AdvanceEnabled || run.PolicySnapshot.LifetimeMinutes != p.LifetimeMinutes || run.PolicySnapshot.LeadMinutes != p.LeadMinutes || run.PolicySnapshot.AdvancePercent != 0 {
		t.Fatalf("run did not preserve advance thresholds: %+v, %v", run.PolicySnapshot, err)
	}
}

func TestAdvancePolicyCannotHideEnabledConditionInOldSchema(t *testing.T) {
	x := setup(t)
	p := x.p
	p.AdvanceEnabled, p.LifetimeMinutes, p.LeadMinutes = true, 120, 20
	path := x.svc.path("cpa", "policy")
	if err := commit(t.Context(), path, storedPolicy{Schema: 2, Policy: p}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.svc.policy("cpa"); !errors.Is(err, ErrPolicyUnreadable) {
		t.Fatal("old format accepted semantics an old binary would ignore", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("unreadable policy was rewritten", err)
	}
}
