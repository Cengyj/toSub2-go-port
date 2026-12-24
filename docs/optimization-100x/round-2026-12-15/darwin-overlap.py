#!/usr/bin/env python3
"""Darwin-only diagnostic. Alternate the delivered walker and an overlay.

The two-buffer test has one sequential directory handle. The producer joins
before that handle is closed. Test-only, no changes to the application.
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


PIPE = r'''
    type batch struct {
        buf []byte
        count uintptr
        errno syscall.Errno
    }
    buffers := make(chan []byte, 2)
    ready := make(chan batch)
    stop, joined := make(chan struct{}), make(chan struct{})
    buffers <- make([]byte, 32<<10)
    buffers <- make([]byte, 32<<10)
    go func() {
        defer close(joined)
        for {
            var buf []byte
            select {
            case <-stop: return
            case buf = <-buffers:
            }
            SYSCALL
            select {
            case <-stop: return
            case ready <- batch{buf,count,errno}:
            }
            if count==0 || errno!=0 {return}
        }
    }()
    defer func(){close(stop); <-joined}()
    for {
        if err := ctx.Err(); err != nil {return err}
        chunk := <-ready
        count, buf, errno := chunk.count,chunk.buf,chunk.errno
'''

CPU = r'''
			var cpuBefore, cpuAfter syscall.Rusage
			usage := func(s *syscall.Rusage) int64 {
				return (s.Utime.Sec+s.Stime.Sec)*1000000 + int64(s.Utime.Usec)+int64(s.Stime.Usec)
			}
			if syscall.Getrusage(syscall.RUSAGE_SELF, &cpuBefore) != nil { b.Fatal("rusage") }
'''


def make_overlays(tmp):
    root = Path.cwd() / "internal/replenish"
    walker = root / "run_version_darwin.go"
    source = walker.read_text()
    syscall, = [ln.strip() for ln in source.splitlines() if "syscall.Syscall6" in ln]
    body = source[:source.index("buf := make([]byte, 64<<10)")] + PIPE.replace("SYSCALL", syscall)
    body += source[source.index("if errno != 0 {"):]
    anchor = "data = rest\n\t\t}"
    if body.count(anchor) != 1:
        raise SystemExit("walker changed")
    (tmp / walker.name).write_text(body.replace(anchor, anchor + "\n\t\tbuffers <- buf"))
    case = root / "run_history_benchmark_test.go"
    base = case.read_text().replace('"testing"', '"testing"\n\t"syscall"')
    if base.count("b.ReportAllocs()") != 1 or base.count("slices.Sort(samples)") != 1:
        raise SystemExit("benchmark changed")
    base = base.replace("b.ReportAllocs()", "b.ReportAllocs()" + CPU)
    base = base.replace("slices.Sort(samples)", """
             if syscall.Getrusage(syscall.RUSAGE_SELF,&cpuAfter) != nil { b.Fatal("rusage") }
             b.ReportMetric(float64(usage(&cpuAfter)-usage(&cpuBefore))/float64(len(samples)),"cpu-us/op")
             slices.Sort(samples)""")
    (tmp / case.name).write_text(base)
    files = {str(case): str(tmp / case.name)}
    for kind in ("old", "new"):
        if kind == "new":
            files[str(walker)] = str(tmp / walker.name)
        (tmp / (kind + ".json")).write_text(json.dumps({"Replace": files}))


def run(tmp, results, mode):
    make_overlays(tmp)
    env = dict(os.environ, PWD=os.getcwd(), GOPROXY="off", GOTELEMETRY="off")
    pkg = "./internal/replenish"
    def go(*args):
        return subprocess.check_output(["go", *args], text=True, env=env)
    version = go("version") + go("env", "GOOS", "GOARCH", "CGO_ENABLED")
    (results / "environment.txt").write_text(version)
    # Race checks finish before the timed processes start.
    check = go("test", "-race", "-count=2", "-shuffle=20261215", "-buildvcs=false",
               "-overlay=" + str(tmp / "new.json"), "-run", "^TestRunHistory", "-json", pkg)
    outcomes = [json.loads(line) for line in check.splitlines()]
    top = [v for v in outcomes if v.get("Test") and "/" not in v["Test"] and v["Action"] in ("pass","skip","fail")]
    if not top or any(t["Action"] != "pass" for t in top):
        raise SystemExit("incomplete behavior check")
    print("overlay behavior with -race:", len(top), "passed, 0 skipped, 0 failed", flush=True)
    for kind in ("old", "new"):
        go("test", "-buildvcs=false", "-overlay=" + str(tmp / (kind+".json")), "-c", "-o", str(tmp/kind), pkg)
    order = []
    def pair(tag, rounds, iterations, pattern):
        for i in range(1, rounds+1):
            for side in (("old", "new") if i%2 else ("new", "old")):
                args = [str(tmp/side), "-test.count=1", "-test.timeout=5m"]
                if tag == "resources":
                    args.extend(["-test.v", "-test.run="+pattern])
                    env["TOSUB2_SYNTHETIC_HISTORY_RESOURCES"] = "1"
                else:
                    args.extend(["-test.run=^$", "-test.bench="+pattern, "-test.benchmem",
                                 f"-test.benchtime={iterations}x"])
                output = subprocess.check_output(args, cwd=pkg, env=env, text=True)
                if "\nPASS\n" not in output or "SKIP" in output or "FAIL" in output:
                    raise SystemExit("incomplete diagnostic")
                (results / f"{tag}-{i}-{side}.txt").write_text(output)
                order.append(f"{tag} {i} {side}\n")
                (results / "order.txt").write_text("".join(order))
            print(tag, i, flush=True)
    if mode == "--large":
        pair("main", 11, 600, "^BenchmarkLocalRunHistoryPage$/^rows-10000$")
        return
    extended = mode == "--extended"
    pair("main", 9 if extended else 7, 400 if extended else 120, "^BenchmarkLocalRunHistoryPage$")
    pair("paths", 7 if extended else 5, 80 if extended else 20, "^BenchmarkRunHistoryPaths$/^rows-10000$/^(after-write|concurrent)$")
    pair("resources", 1, 0, "^TestRunHistoryResourceCycle$")


if __name__ == "__main__":
    if (len(sys.argv) not in (2, 3) or len(sys.argv) == 3 and sys.argv[2] not in ("--extended", "--large")
            or sys.platform != "darwin"):
        raise SystemExit("usage on macOS: darwin-overlap.py NEW_OUTPUT_PATH [--extended|--large]")
    path = Path(sys.argv[1]).resolve()
    path.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(prefix="local-overlap-") as scratch:
        run(Path(scratch), path, sys.argv[2] if len(sys.argv) == 3 else "")
