package application

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/config"
	"tosub2-go-port/internal/jobs"
)

func observationLookupFixture(tb testing.TB, size int) (*ObservationSubjects, *jobs.Manager, string) {
	tb.Helper()
	manager := jobs.NewManager(tb.Context(), 1, nil, nil)
	root := tb.TempDir()
	for i := range size {
		id := fmt.Sprintf("row-%04d", i)
		if _, err := manager.Submit(jobs.Spec{ID: id, Email: id + "@synthetic.invalid", ImportOnly: true}); err != nil {
			tb.Fatal(err)
		}
	}
	id := fmt.Sprintf("row-%04d", size-1)
	if err := os.Mkdir(filepath.Join(root, id), 0700); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, id, "sub2api-import-oauth.json"), []byte("{}"), 0600); err != nil {
		tb.Fatal(err)
	}
	manager.UpdateResult(id, true, "")
	return NewObservationSubjects(config.Config{OutputRoot: root}, manager, nil), manager, id
}

func TestObservationLookupMatchesCurrentListWithoutRetainingOldState(t *testing.T) {
	s, manager, id := observationLookupFixture(t, 4)
	check := func() {
		t.Helper()
		rows, err := s.List()
		if err != nil || len(rows) != 4 {
			t.Fatalf("read local observation list: %v", err)
		}
		for _, want := range rows {
			if got, found, err := s.Lookup(want.ID); err != nil || !found || got != want {
				t.Fatalf("single lookup disagrees with list for %q, found=%t error=%v", want.ID, found, err)
			}
		}
	}
	check()
	if got, found, err := s.Lookup(id); err != nil || !found || !got.CanQuery {
		t.Fatal("saved row missing from observation subjects")
	}
	manager.UpdateResult(id, false, "")
	check()
	if got, _, err := s.Lookup(id); err != nil || got.CanQuery {
		t.Fatal("removed observation eligibility was retained")
	}
	if _, found, err := s.Lookup("missing"); err != nil || found {
		t.Fatal("missing row inherited another subject")
	}
}

// The target exists and has a regular output file. No grant is opened.
// Measure the same public lookup with an increasing number of unrelated rows.
func BenchmarkObservationAccountLookup(b *testing.B) {
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("rows-%d", size), func(b *testing.B) {
			s, _, id := observationLookupFixture(b, size)
			b.ReportAllocs()
			for b.Loop() {
				got, ok, err := s.Lookup(id)
				if err != nil || !ok || !got.CanQuery || got.ID != id {
					b.Fatal("wrong subject", err)
				}
			}
		})
	}
}
