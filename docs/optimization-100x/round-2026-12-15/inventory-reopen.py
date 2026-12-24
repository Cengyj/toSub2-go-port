#!/usr/bin/env python3
"""Native cold and warm public inventory reads, no external I/O."""
import argparse
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile

BASE = Path.cwd()
DOCS = Path(__file__).resolve().parent
sys.path.insert(0, str(DOCS))
UTIL = runpy.run_path(str(DOCS / "portable-cost.py"))
PACKAGE = BASE / "internal/inventory"
GO = r'''
package inventory

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func BenchmarkLocalPublicReopen(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		for _, mode := range []string{"cold", "warm", "filtered"} {
			b.Run(fmt.Sprintf("rows-%d/%s", n, mode), func(b *testing.B) {
				r := publicListFixture(b, n)
				root := filepath.Dir(filepath.Dir(r.root))
				query := Query{}
				var ids []string
				expected := n - n/10
				if mode == "filtered" {
					query.Search = "ROW-00001@"
					expected = 1
					ids = []string{fmt.Sprintf("%064x", 2)}
				} else {
					for j := n - 2; len(ids) < 25; j -= 2 {
						for _, k := range []int{j, j + 1} {
							if k%10 != 0 && len(ids) < 25 {
								ids = append(ids, fmt.Sprintf("%064x", k+1))
							}
						}
					}
				}
				list := func() {
					if mode == "cold" {
						r = NewMetadata(root)
					}
					got, err := r.List(b.Context(), query)
					if err != nil || got.Total != expected || got.Page != 1 || got.PageSize != 25 ||
						len(got.Items) != len(ids) || got.Counts["available"] != n-n/10 {
						b.Fatal("wrong page")
					}
					for i, v := range got.Items {
						if v.ID != ids[i] || v.History != nil || v.State != "available" ||
							!slices.Equal(v.Compatible, []string{"cpa", "sub2api"}) {
							b.Fatal("wrong row")
						}
					}
				}
				list()
				var values []int64
				b.ReportAllocs()
				for b.Loop() {
					start := time.Now()
					list()
					values = append(values, time.Since(start).Nanoseconds())
				}
				slices.Sort(values)
				b.ReportMetric(float64(values[len(values)/2]), "p50-ns")
				b.ReportMetric(float64(values[(len(values)-1)*95/100]), "p95-ns")
			})
		}
	}
}
'''


def new_sources():
    product = DOCS.parents[2] / "internal/inventory/repository.go"
    source = product.read_text()
    if (PACKAGE / "repository.go").read_text() == source:
        raise SystemExit("run inside the temporary before-buffer copy")
    return {PACKAGE / "repository.go": source}


def prepare(tmp, out, medium):
    fixture = PACKAGE / "public_reopen_test.go"
    formatted = subprocess.check_output(["gofmt"], text=True, input=GO)
    # Go resolves overlay keys from PWD, which can be an alias of the
    # physical directory returned by Path.cwd() on macOS. Use one spelling.
    env = dict(os.environ, PWD=str(BASE), GOPROXY="off", GOTELEMETRY="off")
    candidate = new_sources()

    def run(*args):
        return subprocess.check_output(args, env=env, text=True)
    (out / "environment.txt").write_text(run("go", "version") + run("go", "env", "GOOS", "GOARCH", "CGO_ENABLED"))
    for side in ("old", "new"):
        sources = {fixture: formatted}
        if side == "new":
            sources.update(candidate)
        overlay = UTIL["write_overlay"](tmp, side + "-overlay", sources)
        stream = run("go", "test", "-buildvcs=false", "-race", "-json", "-count=3", "-shuffle=20261215",
                     overlay, "-run", "^TestPublicInventoryList", "./internal/inventory")
        events = [json.loads(line) for line in stream.splitlines()]
        outcomes = [e for e in events if e.get("Test") and "/" not in e["Test"]
                    and e["Action"] in ("pass", "skip", "fail")]
        if len(outcomes) != 6 or any(e["Action"] != "pass" for e in outcomes):
            raise SystemExit("missing list checks")
        print(side, "6 race checks passed", flush=True)
        run("go", "test", "-buildvcs=false", overlay, "-c", "-o", str(tmp/side), "./internal/inventory")
    order = []
    sizes = "^rows-(100|1000|10000)$"
    groups = [
        ("cold", "^cold$", 5, 40, 3),
        ("warm", "^(warm|filtered)$", 7, 120, 6),
    ]
    if medium:
        sizes = "^rows-1000$"
        groups = [("cold", "^cold$", 11, 200, 1)]
    for tag, pattern, rounds, times, count in groups:
        for i in range(1, rounds + 1):
            for side in (["old", "new"] if i % 2 else ["new", "old"]):
                data = run(str(tmp/side), "-test.run=^$", "-test.count=1", "-test.timeout=5m", "-test.benchmem",
                           f"-test.benchtime={times}x", f"-test.bench=^BenchmarkLocalPublicReopen$/{sizes}/{pattern}")
                if "\nPASS\n" not in data or "SKIP" in data or data.count("Benchmark") != count:
                    raise SystemExit("incomplete list workload")
                (out/f"{tag}-{i}-{side}.txt").write_text(data)
                order.append(f"{tag} {i} {side}\n")
                (out/"order.txt").write_text("".join(order))
            print(tag, i, flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("results", type=Path, help="new output directory outside the source tree")
    parser.add_argument("--medium", action="store_true", help="extend the 1000-row cold case")
    args = parser.parse_args()
    dest = args.results.resolve()
    if BASE in dest.parents or DOCS.parents[2] in dest.parents:
        raise SystemExit("choose a new output directory outside the source tree")
    dest.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(prefix="public-inventory-") as tmp:
        prepare(Path(tmp), dest, args.medium)
