#!/usr/bin/env python3
"""Compare two production readers under one repeatable local mutation history."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


GO = r'''
package replenish

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"tosub2-go-port/internal/inventory"
	"tosub2-go-port/internal/privatefile"
)

// Change only public evidence. Neither a warm ordered page nor an exact
// lookup may reuse a previous verification or rewrite the original result.
func TestLocalHistoryEvidence(t *testing.T) {
	root := t.TempDir()
	open := func() *Service {
		s, err := New(root, inventory.NewMetadata(root), Dependencies{})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	closeReader := func() {
		if err := s.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	defer closeReader()
	id := fmt.Sprintf("%064x", 1)
	itemPath := filepath.Join(root, "credential-inventory", "v1", "items", id+".json")
	r := historyRun(1)
	r.Target, r.Action, r.Code = "cpa", "cleanup", "delete_result_unknown"
	r.PolicyRevision, r.ConfigRevision, r.Pending = 3, "def002", 1
	r.CleanupResults = []CleanupResult{{
		OperationID: r.OperationID, InventoryID: id, RemoteID: "local-row", Outcome: "unknown",
	}}
	writeHistoryRun(t, s, r)
	journal := s.runPath(r.Target, r.OperationID)
	raw, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	base := inventory.Event{
		At: r.FinishedAt, CleanupOperationID: r.OperationID, Target: r.Target, RemoteID: "local-row",
		CleanupConfigVersion: Version(r.ConfigRevision), CleanupPolicyVersion: r.PolicyRevision,
		State: "deleted", Code: "absence_confirmed", Generation: 1,
	}
	digest := sha256.New()
	encode := json.NewEncoder(digest)
	var steps, reads int
	check := func(want string) {
		t.Helper()
		steps++
		expected := r
		expected.CleanupResults = append([]CleanupResult(nil), r.CleanupResults...)
		expected.CleanupResults[0].VerificationCode = want
		for _, scope := range []string{r.Target, ""} {
			for _, op := range []string{"", r.OperationID} {
				rows, total, err := s.Runs(scope, op, 1, 15)
				if err != nil || total != 1 || len(rows) != 1 || !reflect.DeepEqual(rows[0], expected) {
					t.Fatalf("first mismatch after evidence step=%d read=%d", steps, reads+1)
				}
				if err := encode.Encode(rows); err != nil {
					t.Fatal(err)
				}
				reads++
				rows[0].CleanupResults[0].VerificationCode = "caller-mutation"
				if after, err := os.ReadFile(journal); err != nil || !bytes.Equal(raw, after) {
					t.Fatalf("journal changed after evidence step=%d", steps)
				}
			}
		}
	}
	write := func(data []byte) {
		if err := privatefile.Write(t.Context(), itemPath, data); err != nil {
			t.Fatal(err)
		}
	}
	publish := func(event inventory.Event) {
		item := inventory.Item{ID: id, Revision: int64(steps + 1), Generation: 1, State: "deleted",
			Email: "row@example.test", History: []inventory.Event{event}}
		data, err := json.Marshal(map[string]any{
			"schema": 1, "item": item, "materialOperation": "synthetic", "fingerprint": id,
		})
		if err != nil {
			t.Fatal(err)
		}
		write(data)
	}
	check("")
	check("")
	publish(base)
	check("absence_confirmed")
	for _, mutate := range []func(*inventory.Event){
		func(e *inventory.Event) { e.Target = "sub2api" },
		func(e *inventory.Event) { e.RemoteID += "-other" },
		func(e *inventory.Event) { e.CleanupConfigVersion++ },
		func(e *inventory.Event) { e.CleanupPolicyVersion++ },
		func(e *inventory.Event) { e.CleanupOperationID += "-other" },
	} {
		other := base
		mutate(&other)
		publish(other)
		check("")
	}
	receipt := base
	receipt.Code = "cleanup_accepted"
	publish(receipt)
	check("delete_confirmed")
	write([]byte("{"))
	check("local_commit_pending")
	publish(base)
	check("absence_confirmed")
	closeReader()
	s = open()
	check("absence_confirmed")
	t.Logf("evidence steps=%d reads=%d restarts=1 digest=%x", steps, reads, digest.Sum(nil))
}

func TestLocalHistorySequence(t *testing.T) {
	const seed, steps = 20261215, 96
	rng := rand.New(rand.NewPCG(seed, 1))
	root := t.TempDir()
	writer := historyService(t, root)
	reader := historyService(t, root)
	targets := []string{"cpa", "sub2api", ""}
	sizes := []int{1, 15, 37, 100}
	digest := sha256.New()
	encode := json.NewEncoder(digest)
	var writes, deletes, restarts, requests int
	publish := func(target string, ordinal, step int) {
		r := historyRun(ordinal)
		r.Target = target
		// Many ties, sparse fractions, and dates outside UnixNano's range.
		r.At = time.Unix(int64(1700000000+rng.IntN(9)), 0).UTC()
		switch rng.IntN(8) {
		case 0:
			r.At = time.Time{}
		case 1:
			r.At = time.Date(2510, 1, 1, 0, 0, 0, rng.IntN(1000000000), time.UTC)
		case 2:
			r.At = r.At.Add(time.Duration(rng.IntN(1000000000)))
		}
		r.FinishedAt = r.At.Add(time.Second)
		r.Planned = step + 1
		r.Results = []UploadResult{{ID: "local", Code: "plan_ready"}}
		writeHistoryRun(t, writer, r)
		writes++
	}
	for i := range 48 {
		for _, target := range targets[:2] {
			publish(target, i, 0)
		}
	}
	for step := 1; step <= steps; step++ {
		target, ordinal := targets[rng.IntN(2)], rng.IntN(72)
		if step%5 == 0 {
			err := os.Remove(writer.runPath(target, historyRun(ordinal).OperationID))
			if err == nil {
				deletes++
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		} else {
			publish(target, ordinal, step)
		}
		if step%16 == 0 {
			if err := reader.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			reader = historyService(t, root)
			restarts++
		}
		for _, scope := range targets {
			expected := fullHistory(t, writer, scope, "")
			size := sizes[rng.IntN(len(sizes))]
			pages := (len(expected) + size - 1) / size
			for _, page := range []int{1, 1 + rng.IntN(max(1, pages)), pages + 1} {
				start := min((page-1)*size, len(expected))
				want := expected[start:min(start+size, len(expected))]
				rows, n, err := reader.Runs(scope, "", page, size)
				if err != nil || rows == nil || n != len(expected) || !reflect.DeepEqual(rows, want) {
					t.Fatalf("seed=%d first mismatch after step=%d scope=%q page=%d size=%d", seed, step, scope, page, size)
				}
				if err := encode.Encode([]any{scope, page, size, n, rows}); err != nil {
					t.Fatal(err)
				}
				requests++
				if len(rows) > 0 {
					rows[0].Results[0].Code = "caller-mutation"
				}
			}
		}
	}
	if requests != steps*9 || deletes == 0 || restarts != 6 {
		t.Fatal("incomplete history sequence")
	}
	t.Log(fmt.Sprintf("sequence seed=%d steps=%d requests=%d writes=%d deletes=%d restarts=%d digest=%x",
		seed, steps, requests, writes, deletes, restarts, digest.Sum(nil)))
}
'''


def run(tree, walker=None):
    with tempfile.TemporaryDirectory(prefix="history-sequence-") as scratch:
        case = Path(scratch) / "sequence_test.go"
        case.write_text(GO)
        package = tree / "internal/replenish"
        files = {str(package / case.name): str(case)}
        if walker:
            # Exercise portable enumeration on the native filesystem, then
            # force the unsupported case *after* one entry has been visited.
            # Keep the real gate, retry, context and full-scan paths intact.
            index = package / "run_index.go"
            source = index.read_text()
            call = "err := walkRunFiles(ctx, s.runDir(t),"
            if source.count(call) != 1:
                raise SystemExit("journal walk call site changed")
            source = source.replace(call, call.replace("walkRunFiles", walker))
            if walker == "partialUnsupported":
                source += r'''
func partialUnsupported(ctx context.Context, dir string, visit visitRunFile) error {
	return walkRunFilesPortable(ctx, dir, func(name []byte, version runVersion) error {
		if err := visit(name, version); err != nil {
			return err
		}
		return errRunWalkUnsupported
	})
}
'''
            modified = Path(scratch) / "reader.go"
            modified.write_text(source)
            files[str(index)] = str(modified)
        overlay = Path(scratch) / "fixture.json"
        overlay.write_text(json.dumps({"Replace": files}))
        result = subprocess.run(
            ["go", "test", "-buildvcs=false", "-race", "-count=1", "-timeout=5m",
             "-v", "-overlay=" + str(overlay), "-run", "^TestLocalHistory(Sequence|Evidence)$",
             "./internal/replenish"], cwd=tree, stdout=subprocess.PIPE, text=True,
            env=dict(os.environ, PWD=str(tree), GOPROXY="off", GOTELEMETRY="off"))
    if result.returncode or "\nPASS\n" not in result.stdout or "SKIP" in result.stdout:
        for line in result.stdout.splitlines():
            if "first mismatch after" in line or "journal changed after" in line:
                print(line)
        raise SystemExit("sequence test failed, no result accepted")
    row, = [line.split("sequence ")[1] for line in result.stdout.splitlines() if "sequence seed=" in line]
    evidence, = [line.split("evidence ")[1] for line in result.stdout.splitlines() if "evidence steps=" in line]
    return row, evidence


if __name__ == "__main__":
    if len(sys.argv) != 2 or Path(sys.argv[1]).resolve() == Path.cwd():
        raise SystemExit("usage: history-sequence.py BASELINE_WITH_FIXTURES")
    results = {}
    for label, tree, walker in (
        ("old", Path(sys.argv[1]).resolve(), None),
        ("new", Path.cwd(), None),
        ("portable", Path.cwd(), "walkRunFilesPortable"),
        ("interrupted-walk", Path.cwd(), "partialUnsupported"),
    ):
        if walker and sys.platform not in ("darwin", "linux"):
            continue  # No indexed reader on these platforms.
        results[label] = run(tree, walker)
        print(label, results[label][0], flush=True)
        print(label, "evidence", results[label][1], flush=True)
    if len(set(results.values())) != 1:
        raise SystemExit("histories differ")
    print("identical paginated history after every mutation and restart")
