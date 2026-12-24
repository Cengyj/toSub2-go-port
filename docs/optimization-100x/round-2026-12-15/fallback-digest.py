#!/usr/bin/env python3
"""Compare full re-reads with SHA-256 reuse or request-local buffering.

No application files are written. Only the synthetic read-only list fixtures
run the Go overlay. Both sides re-open and verify the same files every time.
"""
import argparse
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile

import access

HERE = Path.cwd()
UTIL = runpy.run_path(str(Path(__file__).with_name("portable-cost.py")))
PKG = "./internal/inventory"

HEAP = r'''
package inventory

import (
	"runtime"
	"testing"
)

func TestSyntheticInventoryCacheHeap(t *testing.T) {
	const n = 10000
	sample := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	r := publicListFixture(t, n)
	start := sample()
	read := func() {
		page, err := r.List(t.Context(), Query{})
		if err != nil || len(page.Items) != 25 || page.Total != 9000 {
			t.Fatal("unexpected public list")
		}
	}
	read()
	warm := sample()
	for range 8 {
		read()
	}
	steady := sample()
	rows := 0
	r.cache.Range(func(_, _ any) bool { rows++; return true })
	runtime.KeepAlive(r)
	r = nil
	stopped := sample()
	t.Logf("heap rows=%d initial=%d warm=%d steady=%d stopped=%d", rows, start, warm, steady, stopped)
}
'''


def variant():
    # Use the same cache and a fixed, finite synthetic dataset. All file
    # checks run as before. Only a complete digest match can avoid decoding.
    path = HERE / PKG / "repository.go"
    src = path.read_text()
    start = src.index("func (r *Repository) readRecord(")
    end = src.index("func (r *Repository) writeRecord(", start)
    split = src.index("if err != nil || len(data) > 4<<20 || json.Unmarshal(data, value) != nil", start)
    io = src[start:split].replace("readRecord(ctx context.Context, path string, value any) (os.FileInfo, error)",
                                  "verifiedPublicBytes(ctx context.Context, path string) (os.FileInfo, []byte, error)")
    io = io.replace("return nil, ", "return nil, nil, ") + """
    if err != nil || len(data) > 4<<20 { return nil, nil, ErrUnavailable }
    return opened, data, nil
}
func (r *Repository) readRecord(ctx context.Context, path string, value any) (os.FileInfo, error) {
    opened, data, err := r.verifiedPublicBytes(ctx, path)
    if err != nil { return nil, err }
    if json.Unmarshal(data, value) != nil { return nil, ErrUnavailable }
    return opened, nil
}
"""
    src = src[:start] + io + src[end:]
    start = src.index("if value, ok := r.cache.Load(id); ok {")
    end = src.index("i := saved.Item", start)
    src = src[:start] + """
    _, data, err := r.verifiedPublicBytes(ctx, path)
    if err != nil { return nil, err }
    digest := sha256.Sum256(data)
    if value, ok := r.cache.Load(id); ok {
        cached := value.(cachedRecord)
        if cached.digest == digest { return cached.record, nil }
    }
    var saved record
    if json.Unmarshal(data, &saved) != nil { return nil, ErrUnavailable }
    """ + src[end:]
    start = src.index("if version := privatefile.VersionOf(opened);")
    end = src.index("return &saved, nil", start)
    src = src[:start] + "r.cache.Store(id, cachedRecord{digest, &saved})\n" + src[end:]
    src = src.replace('"context"', '"context"\n"crypto/sha256"')
    src = src.replace("version privatefile.Version", "digest [sha256.Size]byte")
    return {path: subprocess.check_output(["gofmt"], text=True, input=src)}


def buffered():
    repo = HERE / "internal/inventory/repository.go"
    source = repo.read_text()

    def sub(a, b):
        nonlocal source
        if source.count(a) != 1:
            raise SystemExit("inventory scan changed")
        source = source.replace(a, b)

    sub('import (\n\t"context"', 'import (\n\t"bytes"\n\t"context"')
    read = "func (r *Repository) readRecord(ctx context.Context, path string, value any) (os.FileInfo, error) {"
    sub(read, read + '''
        return r.readBufferedRecord(ctx, path, value, nil)
    }

    // A scan owns one bounded buffer. JSON decoding copies the public fields
    // before the next file can reuse the backing array. Individual reads do
    // not retain any buffer. All callers still check the opened file itself.
    func (r *Repository) readBufferedRecord(ctx context.Context, path string, value any, buf *bytes.Buffer) (os.FileInfo, error) {''')
    sub('data, err := io.ReadAll(io.LimitReader(f, 4<<20+1))','''var data []byte
        limited := io.LimitReader(f, 4<<20+1)
        if buf == nil {
            data, err = io.ReadAll(limited)
        } else {
            buf.Reset()
            _, err = buf.ReadFrom(limited)
            data = buf.Bytes()
        }''')
    sub('r.cachedRecord(ctx, id)', 'r.cachedRecord(ctx, id, nil)')
    sub('cachedRecord(ctx context.Context, id string)', 'cachedRecord(ctx context.Context, id string, buf *bytes.Buffer)')
    sub('opened, err := r.readRecord(ctx, path, &saved)', 'opened, err := r.readBufferedRecord(ctx, path, &saved, buf)')
    sub('result := make([]*record, 0, len(files))','var buf bytes.Buffer\nresult := make([]*record, 0, len(files))')
    sub('r.cachedRecord(ctx, strings.TrimSuffix(f.Name(), ".json"))','r.cachedRecord(ctx, strings.TrimSuffix(f.Name(), ".json"), &buf)')
    return {repo: subprocess.check_output(["gofmt"], text=True, input=source)}


def run(original, results, temp, buffer):
    plain, _ = UTIL["switches"](original)
    sides = {"old": plain, "new": {**plain, **(buffered() if buffer else variant())}}
    # Go resolves overlay keys from PWD, which can be an alias of the
    # physical directory returned by Path.cwd() on macOS. Use one spelling.
    env = dict(os.environ, PWD=str(HERE), GOPROXY="off", GOTELEMETRY="off")
    def command(*args):
        return subprocess.check_output(args, env=env, text=True)
    (results / "environment.txt").write_text(command("go", "version") +
        command("go", "env", "GOOS", "GOARCH", "CGO_ENABLED"))
    fixture = HERE / PKG / "synthetic_public_heap_test.go"
    binaries = {}
    for side, sources in sides.items():
        overlay = UTIL["write_overlay"](temp, side, {**sources, fixture: HEAP})
        check = command("go", "test", "-buildvcs=false", overlay, "-race", "-count=3",
                        "-shuffle=20261215", "-json", "-run", "^TestPublicInventoryList", PKG)
        events = [json.loads(line) for line in check.splitlines()]
        top = [e for e in events if e.get("Test") and "/" not in e["Test"]
               and e["Action"] in ("pass", "skip", "fail")]
        if len(top) != 6 or any(e["Action"] != "pass" for e in top):
            raise SystemExit("incomplete list checks")
        calls = access.collect("inventory", ["repository.go"], access.INVENTORY, sources)
        counts = calls["rows-10000/warm"]
        if counts["MaterialRead"] or counts["Verify"] != 10000 or counts["ReadAll"] != 10000:
            raise SystemExit("unverified or unexpected read")
        print(side, "race=6", json.dumps(counts, sort_keys=True), flush=True)
        binary = temp / (side + ".test")
        command("go", "test", "-buildvcs=false", overlay, "-c", "-o", str(binary), PKG)
        binaries[side] = str(binary)
    order = []
    for i in range(1, 6):
        for side in (["old", "new"] if i % 2 else ["new", "old"]):
            usage = command(binaries[side], "-test.run=^TestSyntheticInventoryCacheHeap$", "-test.v")
            heap, = [ln.split("heap ")[1] for ln in usage.splitlines() if "heap rows=" in ln]
            print(side, i, heap, flush=True)
            output = command(binaries[side], "-test.count=1", "-test.timeout=5m", "-test.run=^$",
                             "-test.benchmem", "-test.benchtime=40x",
                             "-test.bench=^BenchmarkPublicInventoryList$/^rows-(100|1000|10000)$/^list$")
            if "\nPASS\n" not in output or "SKIP" in output or output.count("Benchmark") != 3:
                raise SystemExit("incomplete digest diagnostic")
            (results / f"list-{i}-{side}.txt").write_text(output)
            order.append(f"list {i} {side}\n")
            (results / "order.txt").write_text("".join(order))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("results", type=Path)
    parser.add_argument("--buffer", action="store_true", help="reuse a per-scan buffer instead of cached rows")
    args = parser.parse_args()
    original, out = args.baseline.resolve(), args.results.resolve()
    if sys.platform not in ("darwin", "linux") or original == HERE:
        parser.error("run on Darwin or Linux with a separate baseline tree")
    if original in out.parents or HERE in out.parents:
        parser.error("use a new results directory outside the source trees")
    out.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(prefix="read-by-digest-") as temp:
        run(original, out, Path(temp), args.buffer)
