package console

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tosub2-go-port/internal/privatefile"
)

func TestPoolPipelineHistoryChecksCurrentJournalVersion(t *testing.T) {
	for _, change := range []string{"created", "replaced", "deleted", "same-revision", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			f := newPipelineFixture(t, true)
			p := f.p
			document := poolPipelineDocument{SchemaVersion: 1, Next: map[string]time.Time{}, Current: p.newCycle(f.cfg)}
			if change != "created" {
				if err := p.saveDocument(t.Context(), &document); err != nil {
					t.Fatal(err)
				}
			}
			snapshot, err := p.historyCycles(t.Context(), "")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(p.root, "state.json")
			switch change {
			case "unchanged":
				if err := p.verifyHistorySnapshot(t.Context(), snapshot); err != nil {
					t.Fatal(err)
				}
				return
			case "created", "replaced":
				document.Current = p.newCycle(f.cfg)
				err = p.saveDocument(t.Context(), &document)
			case "deleted":
				err = os.Remove(path)
			case "same-revision":
				info, statErr := os.Stat(path)
				if statErr != nil {
					t.Fatal(statErr)
				}
				document.Current.ID = poolPipelineID()
				if err := p.saveJSON(t.Context(), path, document); err != nil {
					t.Fatal(err)
				}
				err = os.Chtimes(path, info.ModTime(), info.ModTime())
			}
			if err != nil {
				t.Fatal(err)
			}
			if !errors.Is(p.verifyHistorySnapshot(t.Context(), snapshot), errPoolHistoryChanged) {
				t.Fatal("history combined different ownership snapshots")
			}
		})
	}
}

func TestPoolPipelineHistoryRejectsAmbiguousMaintenanceOwnership(t *testing.T) {
	s := localReadConsole(t, 1, 0)
	for _, id := range []string{"first-parent", "second-parent"} {
		cycle := historyPoolCycle(id, "sub2api", time.Unix(1700000010, 0).UTC())
		cycle.Maintenance = poolPipelineMaintenance{OperationID: "local-00000000", Found: true, Settled: true, FinishedAt: cycle.FinishedAt}
		writePoolHistoryCycle(t, s, cycle)
	}
	for _, id := range []string{"", "local-00000000"} {
		if _, _, err := s.readPoolHistory(t.Context(), "sub2api", id, 1, 25); !errors.Is(err, errPoolPipelineStorage) {
			t.Fatal("one maintenance run was attached to competing parents", err)
		}
	}
}

func TestPoolPipelineMissingKnownJournalIsNotFirstUse(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		f := newPipelineFixture(t, true)
		f.cfg.AutoReloginEnabled = waiting
		if err := f.p.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		count := len(f.order)
		path := filepath.Join(f.p.root, "state.json")
		if err := privatefile.Remove(t.Context(), path); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(f.p.Tick(t.Context()), errPoolPipelineStorage) || len(f.order) != count || !f.p.Status().SaveBlocked {
			t.Fatal("discarded an existing cycle after loss of its state file")
		}
		if !waiting {
			restarted, err := newPoolPipeline(f.p.dataRoot, f.p.deps)
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close(t.Context())
			if !errors.Is(restarted.SaveBarrier(t.Context()), errPoolPipelineStorage) || restarted.Status().Available {
				t.Fatal("existing archives were accepted as a new installation")
			}
		}
	}
}
