package replenish

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestCPACleanupModeRequiredAndTargetIsolation(t *testing.T) {
	x := setup(t)
	path := x.svc.path("cpa", "policy")
	legacy := x.p
	legacy.CPACleanupMode = ""
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.svc.Save(t.Context(), "cpa", legacy); !errors.Is(err, ErrPolicy) {
		t.Fatal("missing cleanup mode was accepted", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("incomplete edit changed saved policy", err)
	}
	legacy.CPACleanupMode = CPACleanupUpstream
	saved, err := x.svc.Save(t.Context(), "cpa", legacy)
	if err != nil {
		t.Fatal(err)
	}
	if got, schema, err := x.svc.readPolicy("cpa"); err != nil || schema != policySchema || got != saved {
		t.Fatal("current schema did not preserve cleanup mode", schema, err)
	}
	// Sub2API has its own cleanup contract. A request for an unknown mode
	// must fail before any policy can be committed or run.
	wrong := saved
	wrong.Revision = 0
	if _, err = x.svc.Save(t.Context(), "sub2api", wrong); !errors.Is(err, ErrPolicy) {
		t.Fatal("CPA selector changed Sub2API policy", err)
	}
	bad := saved
	bad.CPACleanupMode = "anything"
	if _, err = x.svc.Save(t.Context(), "cpa", bad); !errors.Is(err, ErrPolicy) {
		t.Fatal("unknown cleanup policy accepted", err)
	}
	saved.CPACleanupMode = CPACleanupTerminal
	saved, err = x.svc.Save(t.Context(), "cpa", saved)
	if err != nil {
		t.Fatal(err)
	}
	if got, schema, err := x.svc.readPolicy("cpa"); err != nil || schema != policySchema || got != saved || got.CPACleanupMode != CPACleanupTerminal {
		t.Fatal("explicitly restoring terminal-only mode failed", schema, err)
	}
	for _, tc := range []struct {
		schema int
		mode   string
	}{{2, CPACleanupUpstream}, {5, CPACleanupUpstream}, {6, CPACleanupTerminal}, {policySchema, ""}, {policySchema, "invalid"}} {
		bad := saved
		bad.CPACleanupMode = tc.mode
		if err := commit(t.Context(), path, storedPolicy{Schema: tc.schema, Policy: bad}); err != nil {
			t.Fatal(err)
		}
		if _, err := x.svc.policy("cpa"); !errors.Is(err, ErrPolicyUnreadable) {
			t.Fatal("ambiguous cleanup policy executed", tc, err)
		}
	}
}
