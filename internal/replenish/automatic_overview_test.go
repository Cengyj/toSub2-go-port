package replenish

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestAutomaticVetoPrecedesConnectionsAndJournal(t *testing.T) {
	for _, target := range historyTargets {
		t.Run(target, func(t *testing.T) {
			var connections, denied int
			svc, err := New(t.TempDir(), nil, Dependencies{
				GuardAutomatic: func(_ context.Context, got string) (func(), error) {
					if got != target {
						t.Error("guard checked the wrong target", got)
					}
					denied++
					return nil, ErrPaused
				},
				Connection: func(string) Connection { connections++; return Connection{} },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer svc.Close(t.Context())
			p := DefaultPolicy()
			p.CleanupEnabled = true
			if err := commit(t.Context(), svc.path(target, "policy"), storedPolicy{Schema: 2, Policy: p}); err != nil {
				t.Fatal(err)
			}
			svc.runScheduled(t.Context(), target, &targetSchedule{})
			for _, kind := range []string{"automatic", "auto-maintain", "auto-cleanup"} {
				if _, err := svc.Act(t.Context(), target, kind, "blocked-"+kind, 0, ""); !errors.Is(err, ErrPaused) {
					t.Fatal(kind, err)
				}
			}
			if connections != 0 || denied != 4 || svc.Activity() != 0 {
				t.Fatal(connections, denied, svc.Activity())
			}
			if _, n, err := svc.Runs(target, "", 1, 15); err != nil || n != 0 {
				t.Fatal("blocked tick produced history", n, err)
			}
			if _, err := svc.Act(t.Context(), target, "preview", "manual-boundary", 0, ""); !errors.Is(err, ErrConnection) || denied != 4 || connections != 1 {
				t.Fatal("manual path crossed the automatic-only guard", err, denied, connections)
			}
		})
	}
}

func TestAutomaticIntentPreservesIndependentSwitches(t *testing.T) {
	for _, selected := range []string{"", "cpa", "sub2api"} {
		for _, target := range historyTargets {
			for mask := 0; mask < 8; mask++ {
				state := AutomaticOverview{Selection: &AutomaticTarget{Target: selected}, Targets: map[string]AutomaticSwitches{
					"cpa": {Readable: true}, "sub2api": {Readable: true},
				}}
				state.Targets[target] = AutomaticSwitches{Readable: true, Enabled: mask&1 != 0, CleanupEnabled: mask&2 != 0, RefreshEnabled: mask&4 != 0}
				expected := (mask&3 != 0) && (selected == "" || selected == target)
				if enabled, known := state.AutomaticIntent(); !known || enabled != expected {
					t.Fatal("selector or switch mismatch", selected, target, mask)
				}
			}
		}
	}
}

func TestAutomaticOverviewDoesNotTreatPartialPoliciesAsDisabled(t *testing.T) {
	s, err := New(t.TempDir(), nil, Dependencies{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(t.Context())
	file := s.path("sub2api", "policy")
	raw, err := json.Marshal(storedPolicy{Schema: 4, Policy: DefaultPolicy()})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"revision", "enabled", "refreshEnabled", "cleanupEnabled"} {
		for _, missing := range []bool{false, true} {
			var value struct {
				Schema int
				Policy map[string]any
			}
			if err := json.Unmarshal(raw, &value); err != nil {
				t.Fatal(err)
			}
			if missing {
				delete(value.Policy, key)
			} else {
				value.Policy[key] = nil
			}
			if err := commit(t.Context(), file, value); err != nil {
				t.Fatal(err)
			}
			state := s.AutomaticOverview()
			if active, known := state.AutomaticIntent(); active || known || state.Targets["sub2api"].Readable || !state.Targets["cpa"].Readable {
				t.Fatal("invalid switch treated as a confirmed setting", key, missing)
			}
		}
	}
}

func TestAutomaticOverviewReadsHistoricalPoliciesWithoutWriting(t *testing.T) {
	for _, target := range historyTargets {
		for schema := 1; schema <= 7; schema++ {
			// Schemas 4 and 6 were introduced for just one integration.
			if schema == 4 && target != "sub2api" || schema == 6 && target != "cpa" {
				continue
			}
			t.Run(fmt.Sprintf("%s/v%d", target, schema), func(t *testing.T) {
				s, err := New(t.TempDir(), nil, Dependencies{})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close(t.Context())
				p := DefaultPolicy()
				p.Revision, p.IntervalMinutes, p.RefreshEnabled = int64(100+schema), 20+schema, true
				switch schema {
				case 1:
					p.QuotaBasis = ""
				case 3:
					p.SourceScope = SourceProject
				}
				if schema >= 6 && target == "cpa" {
					p.CPACleanupMode = CPACleanupTerminal
				}
				raw, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				if schema < 7 {
					delete(fields, "preUploadReview")
				}
				if schema < 5 {
					for _, name := range []string{"advanceVersion", "advanceEnabled", "advancePercent", "lifetimeMinutes", "leadMinutes"} {
						delete(fields, name)
					}
				}
				path := s.path(target, "policy")
				before, err := encodeAndCommit(t.Context(), path, map[string]any{"Schema": schema, "Policy": fields})
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					view := s.AutomaticOverview()
					got := view.Targets[target]
					if enabled, known := view.AutomaticIntent(); enabled || !known || view.Selection.Target != "" || !got.Readable || !got.Saved || !got.RefreshEnabled || got.Busy || got.Revision != p.Revision || got.IntervalMinutes != p.IntervalMinutes {
						t.Fatalf("misread legacy switches: %+v", got)
					}
				}
				if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
					t.Fatal("reading historical switches rewrote policy", err)
				}
				if _, err := os.Lstat(s.path("", "automatic-target")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("view materialized a missing selector")
				}
			})
		}
	}
}

func TestAutomaticOverviewUsesOneAuthorityEvenForLegacyFiles(t *testing.T) {
	x := setup(t)
	var probes int
	x.svc.deps.UnifiedOverview = func() (AutomaticTarget, map[string]Policy, bool, error) {
		probes++
		return AutomaticTarget{}, nil, false, nil
	}
	x.svc.deps.UnifiedTarget = func() (AutomaticTarget, bool, error) {
		probes++
		return AutomaticTarget{}, false, nil
	}
	x.svc.deps.UnifiedPolicy = func(string) (Policy, bool, error) {
		probes++
		return Policy{}, false, nil
	}
	view := x.svc.AutomaticOverview()
	if probes != 1 || view.Selection == nil || !view.Targets["cpa"].Saved || view.Targets["sub2api"].Saved {
		t.Fatal("one overview consulted multiple authorities or lost legacy defaults", probes, view)
	}
	// Callers without a composite provider still own their individual reads.
	x.svc.deps.UnifiedOverview = nil
	probes = 0
	view = x.svc.AutomaticOverview()
	if probes != 3 || !view.Targets["cpa"].Saved || view.Targets["sub2api"].Saved {
		t.Fatal("standalone providers were bypassed", probes, view)
	}
}

func TestAutomaticSnapshotDetachesEditorPoliciesFromPublicSummary(t *testing.T) {
	x := setup(t)
	policies := map[string]Policy{"cpa": x.p, "sub2api": DefaultPolicy()}
	selected := AutomaticTarget{Target: "cpa", Revision: 7}
	calls := 0
	x.svc.deps.UnifiedOverview = func() (AutomaticTarget, map[string]Policy, bool, error) {
		calls++
		return selected, policies, true, nil
	}
	view := x.svc.AutomaticSnapshot()
	if calls != 1 || !view.Unified || view.Selection == nil || *view.Selection != selected ||
		view.Policies["cpa"] != x.p || view.Targets["cpa"].Revision != view.Policies["cpa"].Revision {
		t.Fatal("snapshot mixed editor and summary generations")
	}
	public, err := json.Marshal(view.AutomaticOverview)
	all, otherErr := json.Marshal(view)
	if err != nil || otherErr != nil || !bytes.Equal(public, all) || bytes.Contains(public, []byte("targetCount")) {
		t.Fatal("editor policies leaked into public summary", err, otherErr)
	}
	delete(view.Policies, "cpa")
	view.Selection.Target = "sub2api"
	if policies["cpa"] != x.p || selected.Target != "cpa" {
		t.Fatal("editing mutated the provider's published configuration")
	}
}
