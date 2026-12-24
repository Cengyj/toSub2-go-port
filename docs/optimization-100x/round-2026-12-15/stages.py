#!/usr/bin/env python3
"""Single-threaded diagnostic build. Timings are nested, never summed."""
import json
import os
from pathlib import Path
import subprocess
import tempfile

TRACE = r'''
package store
import "time"
var StageTotals = make(map[string]int64)
func TraceStage(name string) func() {
    start:=time.Now()
    return func(){StageTotals[name]+=time.Since(start).Nanoseconds()}
}
'''

BENCH = r'''
package jobs
import (
    "testing"
    "time"
    "tosub2-go-port/internal/store"
)
func BenchmarkSyntheticCommitStages(b *testing.B){
    m:=scaleFixture(b,1000,20,true)
    m.persistLocked()
    if m.lastPersistError!=nil { b.Fatal(m.lastPersistError) }
    clear(store.StageTotals)
    for b.Loop() {
        m.mu.Lock()
        j:=m.jobs["scale-0000"]
        j.UpdatedAt=j.UpdatedAt.Add(time.Second)
        m.persistLocked()
        m.mu.Unlock()
        if m.lastPersistError!=nil { b.Fatal(m.lastPersistError) }
    }
    for _,name:=range []string{"projection","compare","copy","json","write","sync","rename","directory"} {
        if store.StageTotals[name]<=0 { b.Fatal(name) }
        b.ReportMetric(float64(store.StageTotals[name])/float64(b.N),name+"-ns/op")
    }
}
'''


def replace(text, before, after):
    if text.count(before) != 1:
        raise SystemExit("unrecognized source for " + before)
    return text.replace(before, after)


def add_store(text):
    if '"tosub2-go-port/internal/store"' not in text:
        text = replace(text, 'import (', 'import (\n "tosub2-go-port/internal/store"')
    return text


def stage(text, name, start, end, prefix=""):
    var = "finish" + name.capitalize()
    text = replace(text, start, f'{var}:={prefix}TraceStage("{name}")\n' + start)
    return replace(text, end, end + "\n" + var + "()")


def patched():
    internal = Path.cwd() / "internal"
    jobs = internal / "jobs"
    store = internal / "store"
    meta = add_store((jobs / "metadata.go").read_text())
    projection = add_store((jobs / "metadata_projection.go").read_text())
    disk = (store / "store.go").read_text()
    meta = stage(meta, "projection", "projection := m.metadataProjection.begin",
                 "m.metadataProjection = projection", "store.")
    projection = replace(projection, "reflect.DeepEqual(prior.source, &source)",
                         'func()bool{defer store.TraceStage("compare")();return reflect.DeepEqual(prior.source, &source)}()')
    clone = "snapshot := cloneJob(&source)"
    projection = stage(projection, "copy", clone, clone, "store.")
    if "encodeMetadata(rows," in meta:
        expr = "data, err := encodeMetadata(rows, trash, time.Now().UTC(), MetadataJSONLimit)"
        meta = stage(meta, "json", expr, expr, "store.")
    else:
        expr = 'data, err := json.MarshalIndent(value, "", "  ")'
        disk = stage(disk, "json", expr, expr)
    for expr, name in [
        ("n, err := write(tmp, data)" if "write(tmp, data)" in disk else "_, err = tmp.Write(data)", "write"),
        ("err = tmp.Sync()", "sync"),
    ]:
        disk = stage(disk, name, expr, expr)
    for expr, name in (("os.Rename(tmpName, target)", "rename"), ("syncDir(s.Root)", "directory")):
        disk = replace(disk, expr, f'func() error {{defer TraceStage("{name}")();return {expr}}}()')
    return {
        jobs / "metadata.go": meta,
        jobs / "metadata_projection.go": projection,
        store / "store.go": disk,
        store / "trace_stages.go": TRACE,
        jobs / "synthetic_commit_stages_test.go": BENCH,
    }


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="commit-stages-") as scratch:
        root = Path(scratch)
        mapping = {}
        for original, text in patched().items():
            new = root / original.name
            new.write_text(text)
            mapping[str(original)] = str(new)
        overlay = root / "overlay.json"
        overlay.write_text(json.dumps({"Replace": mapping}))
        subprocess.run(["go", "test", "-buildvcs=false", "-overlay=" + str(overlay),
                        "-run", "^$", "-bench", "^BenchmarkSyntheticCommitStages$",
                        "-benchtime=12x", "-count=3", "./internal/jobs"], check=True,
                       env=dict(os.environ, PWD=os.getcwd(), GOPROXY="off", GOTELEMETRY="off"))
