#!/usr/bin/env python3
"""Count calls in production readers, independently of latency measurement.

Run from either source tree with the common test fixtures. The temporary Go
overlay counts the Go call sites below, not arbitrary kernel I/O or cache hits.
Only the one synchronous synthetic test in each package is executed.
"""
import json
import os
from pathlib import Path
import subprocess
import tempfile

SHIM = r'''
import (
    "encoding/json"
    "fmt"
    "io"
    "os"
    "path/filepath"
    "testing"
    "tosub2-go-port/internal/privatefile"
)
type readCounters struct {
    BodyOpen, DirOpen, ReadDir, BulkCalls, Lstat, Stat, FileStat, Verify, ReadAll, BodyBytes, MaterialRead int
}
var counters readCounters
func countOpen(name string) (*os.File,error) {
    if filepath.Ext(name)==".json" { counters.BodyOpen++ } else { counters.DirOpen++ }
    return os.Open(name)
}
func countLstat(name string) (os.FileInfo,error) { counters.Lstat++; return os.Lstat(name) }
func countStat(name string) (os.FileInfo,error) { counters.Stat++; return os.Stat(name) }
func countFileStat(f *os.File) (os.FileInfo,error) { counters.FileStat++; return f.Stat() }
func countVerify(f *os.File) error { counters.Verify++; return privatefile.Verify(f) }
func countReadDir(name string) ([]os.DirEntry,error) { counters.ReadDir++; return os.ReadDir(name) }
func countReadAll(r io.Reader) ([]byte,error) {
    b,e := io.ReadAll(r); counters.ReadAll++; counters.BodyBytes += len(b); return b,e
}
func emitCounts(t *testing.T, n int, mode string) {
    if counters.BodyOpen!=counters.Verify || counters.BodyOpen!=counters.FileStat {
        t.Fatal("missing file validation",mode,n,counters)
    }
    b,err:=json.Marshal(counters)
    if err!=nil { t.Fatal(err) }
    t.Logf("ACCESS %s %s",fmt.Sprintf("rows-%d/%s",n,mode),b)
}
'''

HISTORY = r'''
func TestSyntheticAccessCounts(t *testing.T) {
    for _,n := range []int{100,1000,10000} {
        checkAccess(t, n)
    }
}
func checkAccess(t *testing.T, n int) {
    const target = "sub2api"
    root := t.TempDir()
    s := historyService(t,root)
    if err := os.MkdirAll(s.runDir(target),0700); err!=nil { t.Fatal(err) }
    for i:=range n {
        r:=historyRun(i)
        data,err:=json.Marshal(r)
        if err!=nil { t.Fatal(err) }
        if err=os.WriteFile(s.runPath(target,r.OperationID),data,0600); err!=nil { t.Fatal(err) }
    }
    read := func(mode,id string,total,page,first int) {
        counters=readCounters{}
        rows,got,e:=s.Runs(target,id,page,15)
        if e!=nil || got!=total || len(rows)!=min(total-15*(page-1),15) { t.Fatal(mode,got,e) }
        for i,r:=range rows {
            if r.Target!=target || r.OperationID!=historyRun(first-i).OperationID || r.Code!="plan_ready" { t.Fatal(mode,i) }
        }
        if counters.ReadAll!=counters.BodyOpen || counters.BodyOpen==0 { t.Fatal(mode,counters) }
        emitCounts(t,n,mode)
    }
    read("cold","",n,1,n-1)
    read("warm","",n,1,n-1)
    read("deep","",n,(n+14)/15,(n-1)%15)
    r:=historyRun(0)
    r.Planned++
    writeHistoryRun(t,s,r)
    read("after-off-page-write","",n,1,n-1)
    read("direct",historyRun(n-1).OperationID,1,1,n-1)
    read("miss","absent-synthetic",0,1,0)
    if err:=s.Close(t.Context()); err!=nil { t.Fatal(err) }
    s=historyService(t,root)
    read("restart","",n,1,n-1)
    writeHistoryRun(t,s,historyRun(n))
    read("append","",n+1,1,n)
    r.Results=[]UploadResult{{ID:"fixture",OperationID:"child-synthetic",Code:"plan_ready"}}
    writeHistoryRun(t,s,r)
    read("child","child-synthetic",1,1,0)
}
'''

INVENTORY = r'''
func TestSyntheticAccessCounts(t *testing.T) {
    for _,n := range []int{100,1000,10000} {
        checkAccess(t, n)
    }
}
func checkAccess(t *testing.T, n int) {
    r:=publicListFixture(t,n)
    for _, mode:=range []string{"cold","warm"} {
        counters=readCounters{}
        p,err:=r.List(t.Context(),Query{})
        if err!=nil || p.Total!=n*9/10 || len(p.Items)!=25 { t.Fatal(mode,p.Total,err) }
        if counters.MaterialRead!=0 || counters.ReadAll!=counters.BodyOpen || mode=="cold" && counters.BodyOpen!=n { t.Fatal(mode,counters) }
        emitCounts(t,n,mode)
    }
}
'''


def collect(package, files, test, overrides=None):
    directory = Path.cwd() / "internal" / package
    with tempfile.TemporaryDirectory(prefix="read-ops-") as temp:
        temp = Path(temp)
        overrides = overrides or {}
        mapping = {}
        originals = dict.fromkeys([directory / name for name in files] + list(overrides))
        for original in originals:
            if not original.exists():
                continue
            content = overrides[original] if original in overrides else original.read_text()
            for source, dest in (
                ("os.Open", "countOpen"), ("os.Lstat(", "countLstat("),
                ("os.Stat(", "countStat("), ("os.ReadDir(", "countReadDir("),
                ("io.ReadAll(", "countReadAll("),
                ("data = buf.Bytes()", "data = buf.Bytes()\ncounters.ReadAll++; counters.BodyBytes += len(data)"),
                ("f.Stat()", "countFileStat(f)"), ("privatefile.Verify(f)", "countVerify(f)"),
                ("count, _, errno := syscall.Syscall6", "counters.BulkCalls++\ncount, _, errno := syscall.Syscall6"),
                ("raw, b, err := r.registry.ReadJSONWithBinding", "counters.MaterialRead++\nraw, b, err := r.registry.ReadJSONWithBinding"),
            ):
                content = content.replace(source, dest)
            output = temp / original.name
            output.write_text(content)
            mapping[str(original)] = str(output)
        shim = temp / "synthetic_access_test.go"
        shim.write_text("package " + package + "\n" + SHIM + test)
        mapping[str(directory / shim.name)] = str(shim)
        overlay = temp / "overlay.json"
        overlay.write_text(json.dumps({"Replace": mapping}))
        result = subprocess.check_output(
            ["go", "test", "-buildvcs=false", "-overlay=" + str(overlay), "-count=1",
             "-v", "-run", "^TestSyntheticAccessCounts$", "./internal/" + package],
            text=True, env=dict(os.environ, PWD=os.getcwd(), GOPROXY="off", GOTELEMETRY="off"))
        rows = {}
        for line in result.splitlines():
            if "ACCESS " in line:
                mode, counts = line.split("ACCESS ")[1].split(" ", 1)
                rows[mode] = json.loads(counts)
        if len(rows) != (27 if package == "replenish" else 6):
            raise SystemExit("missing access counts for " + package)
        return rows


if __name__ == "__main__":
    print(json.dumps({
        "history": collect("replenish", ["storage.go", "run_history.go",
                            "run_index.go", "run_version_darwin.go"], HISTORY),
        "inventory": collect("inventory", ["repository.go"], INVENTORY),
    }, indent=2))
