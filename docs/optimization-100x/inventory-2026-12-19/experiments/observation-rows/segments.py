#!/usr/bin/env python3
"""Separate same-process instrumentation of the project/no-created_at tail."""
import argparse
import json
import os
from pathlib import Path
import tempfile

from run import HERE, invoke, sha


def instrument(root, tmp):
    overlay = {}
    for name in ("owned", "shared", "segments"):
        virtual = root / "internal/replenish" / ("zz_obs_" + name + "_test.go")
        if virtual.exists():
            raise FileExistsError(virtual)
        overlay[str(virtual)] = str(HERE / (name + ".gotxt"))

    def rewrite(rel, edits, append=""):
        src = root / "internal" / rel
        text = src.read_text()
        for old, new in edits:
            if text.count(old) != 1:
                raise ValueError((rel, old))
            text = text.replace(old, new)
        path = tmp / src.name
        path.write_text(text + append)
        overlay[str(src)] = str(path)

    def timed(line, field):
        return (line, "{ t0 := time.Now(); " + line + "; ownerTrace." + field + " = time.Since(t0).Nanoseconds() }")

    rewrite("replenish/service.go", [
        ("obs, e := remote.ObserveSnapshot(readCtx, c.Adapter)", """
            var obs remote.Observation
            var e error
            startRemote := time.Now()
            if ownerTrace.A { obs, e = c.Adapter.Observe(readCtx) } else { obs, e = remote.ObserveSnapshot(readCtx, c.Adapter) }
            ownerTrace.Remote = time.Since(startRemote).Nanoseconds()"""),
        timed("stock, inventoryErr = s.repo.TargetStock(ctx, t, c.BaseURL)", "Stock"),
        timed("obs, e = s.scopeProjectRows(ctx, t, c, obs, stock.Activity)", "Scope"),
        ("v := evaluate(p, obs, time.Now(), true)", """
            startEvaluation := time.Now()
            v := evaluate(p, obs, time.Now(), true)
            ownerTrace.Evaluate = time.Since(startEvaluation).Nanoseconds()"""),
        ('if err := commit(ctx, s.path(t, "observation"), snapshot); err != nil {', """
            startCommit := time.Now()
            err := commit(ctx, s.path(t, "observation"), snapshot)
            ownerTrace.Commit = time.Since(startCommit).Nanoseconds()
            if err != nil {"""),
    ], """
type ownerTimes struct {
    A bool
    Remote, Stock, Scope, Clone, Evaluate, Commit, Write int64
}
var ownerTrace ownerTimes
""")
    # In the pre-change project branch the copy was here, after ownership lookup.
    # Both sides already owned the slice when passing it to evaluate.
    rewrite("replenish/source.go", [
        ('"slices"', '"slices"\n "time"'),
        ("seenMarker := make(map[string]bool)", """
            if ownerTrace.A {
                t0 := time.Now()
                obs.Records = slices.Clone(obs.Records)
                ownerTrace.Clone = time.Since(t0).Nanoseconds()
            }
            seenMarker := make(map[string]bool)"""),
    ])
    rewrite("replenish/storage.go", [
        ("return journalWriteError(privatefile.Write(ctx, path, b))", """
            t0 := time.Now()
            err := privatefile.Write(ctx, path, b)
            ownerTrace.Write = time.Since(t0).Nanoseconds()
            return journalWriteError(err)"""),
    ])
    rewrite("privatefile/durable.go", [
        ('"path/filepath"', '"path/filepath"\n "time"'),
        ("syncDir: syncDirectory}", "syncDir: ownerTimedDir}"),
        ("err = file.Sync()", """
            t0 := time.Now()
            err = file.Sync()
            OwnerFlush.FileNS += time.Since(t0).Nanoseconds()
            OwnerFlush.Files++"""),
    ], """
type OwnerFlushStats struct { Files, Dirs, FileNS, DirNS int64 }
var OwnerFlush OwnerFlushStats
func ownerTimedDir(path string) error {
    t0 := time.Now()
    err := syncDirectory(path)
    OwnerFlush.DirNS += time.Since(t0).Nanoseconds()
    OwnerFlush.Dirs++
    return err
}
""")
    return overlay


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("repo", type=Path)
    parser.add_argument("output_file", type=Path)
    args = parser.parse_args()
    root = args.repo.resolve()
    if args.output_file.exists():
        raise FileExistsError(args.output_file)
    os.umask(0o077)
    env = {k: v for k, v in os.environ.items() if not k.startswith(("TOSUB2_", "AUDIT_", "SELECT_", "GIT_"))}
    env.update(GOPROXY="off", GOWORK="off", GOFLAGS="-p=2", GOMAXPROCS="4", GOGC="100", TZ="UTC")
    env.update(json.loads(invoke(["go", "env", "-json", "GOCACHE", "GOPATH", "GOMODCACHE"], root, env)))
    with tempfile.TemporaryDirectory(prefix="observation-phases-") as work:
        tmp = Path(work).resolve()
        env.update(HOME=work, TMPDIR=work + os.sep, XDG_CACHE_HOME=str(tmp / "cache"))
        overlay = tmp / "segments.json"
        mapping = instrument(root, tmp)
        overlay.write_text(json.dumps({"Replace": mapping}))
        binary = tmp / "segments.test"
        invoke(["go", "test", "-c", "-mod=readonly", "-o", str(binary), "-overlay=" + str(overlay),
                "./internal/replenish"], root, env)
        output = invoke([str(binary), "-test.run=^TestOwnerSegments$", "-test.v"], tmp, env)
        result, = [json.loads(line.split(" ", 1)[1]) for line in output.splitlines() if line.startswith("OWNERSEGMENTS ")]
        if result["gets"] != 1030 or result["mutations"] or len(result["rows"]) != 1024:
            raise ValueError("incomplete probe")
        result["sha"] = sha(binary)
        with args.output_file.open("x") as dest:
            json.dump(result, dest, separators=(",", ":"))
            dest.write("\n")
        print("single-process phase checks passed")


if __name__ == "__main__":
    main()
