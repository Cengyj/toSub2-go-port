package replenish

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestCPACleanupModeMigrationAndTargetIsolation(t *testing.T) {
	x := setup(t)
	path := x.svc.path("cpa", "policy")
	legacy := x.p
	legacy.CPACleanupMode = ""
	if err := commit(t.Context(), path, storedPolicy{Schema: 2, Policy: legacy}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		p, schema, err := x.svc.readPolicy("cpa")
		if err != nil || schema != 2 || p.CPACleanupMode != CPACleanupTerminal || p.Revision != legacy.Revision {
			t.Fatalf("old policy defaults: mode=%s schema=%d err=%v", p.CPACleanupMode, schema, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("reading old policy rewrote it", err)
	}
	legacy.CPACleanupMode = CPACleanupUpstream
	saved, err := x.svc.Save(t.Context(), "cpa", legacy)
	if err != nil {
		t.Fatal(err)
	}
	if got, schema, err := x.svc.readPolicy("cpa"); err != nil || schema != 6 || got != saved {
		t.Fatal("opt-in was not fenced against older readers", schema, err)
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
	if got, schema, err := x.svc.readPolicy("cpa"); err != nil || schema != 6 || got != saved || got.CPACleanupMode != CPACleanupTerminal {
		t.Fatal("explicitly restoring terminal-only mode failed", schema, err)
	}
	for _, tc := range []struct {
		schema int
		mode   string
	}{{2, CPACleanupUpstream}, {5, CPACleanupUpstream}, {6, ""}, {6, "invalid"}} {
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
