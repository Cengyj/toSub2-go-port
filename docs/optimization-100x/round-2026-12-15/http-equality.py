#!/usr/bin/env python3
"""Byte-for-byte public HTTP comparison. Never print a response body."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

TEST = r'''
package console
import (
    "crypto/sha256"
    "encoding/json"
    "fmt"
    "testing"
)
func TestLocalResponseParity(t *testing.T){
    s:=localReadConsole(t,46,45)
    count:=0
    check:=func(method,route string,body any,code int) {
        w:=frontendRequest(s,method,route,body,"synthetic-token")
        if w.Code!=code || !json.Valid(w.Body.Bytes()) || w.Header().Get("Cache-Control")!="no-store" {
            t.Fatal("unexpected response",count,w.Code)
        }
        t.Logf("comparison %02d %d %d %x",count,code,w.Body.Len(),sha256.Sum256(w.Body.Bytes()))
        count++
    }
    for _, mode:=range []string{"","&selection=compact"} {
        for _,page:=range []int{1,2,3,5} {
            check("GET",fmt.Sprintf("/api/jobs?page=%d&pageSize=20%s",page,mode),nil,200)
        }
        for _,emails:=range [][]string{
            {"Scale-0000@example.test","scale-0001@example.test"},
            {"outside@example.test"},
        } {
            check("POST","/api/jobs/query?pageSize=20"+mode,map[string]any{"page":1,"emails":emails},200)
        }
    }
    for _, target:=range []string{"sub2api","cpa",""} {
        for _,page:=range []int{1,2,4,5} {
            check("GET",fmt.Sprintf("/api/inventory/runs?target=%s&page=%d&pageSize=15",target,page),nil,200)
        }
    }
    for _,id:=range []string{"local-00000045","absent-synthetic"}{
        check("GET","/api/inventory/runs?target=sub2api&pageSize=15&operationId="+id,nil,200)
    }
    check("GET","/api/inventory/runs?pageSize=101",nil,400)
    check("GET","/api/jobs?selection=wrong",nil,400)
    if count!=28 { t.Fatal(count) }
}
'''


def compare(tree):
    with tempfile.TemporaryDirectory(prefix="synthetic-compare-") as scratch:
        fixture = Path(scratch) / "synthetic_equality_test.go"
        fixture.write_text(TEST)
        overlay = Path(scratch) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {
            str(tree / "internal/console" / fixture.name): str(fixture)}}))
        result = subprocess.run(
            ["go", "test", "-v", "-count=1", "-buildvcs=false", "-overlay=" + str(overlay),
             "-run", "^TestLocalResponseParity$", "./internal/console"],
            cwd=tree, env=dict(os.environ, PWD=str(tree), GOPROXY="off", GOTELEMETRY="off"),
            text=True, stdout=subprocess.PIPE)
        if result.returncode:
            print(result.stdout)
            raise SystemExit("fixture failed")
        records = [line.split("comparison ")[1] for line in result.stdout.splitlines()
                   if "comparison " in line]
        assert len(records) == 28 and "\nPASS\n" in result.stdout
        return records


if __name__ == "__main__":
    if len(sys.argv) != 2 or Path(sys.argv[1]).resolve() == Path.cwd():
        raise SystemExit("usage: http-equality.py BASELINE_WITH_FIXTURES")
    old, new = compare(Path(sys.argv[1]).resolve()), compare(Path.cwd())
    for i, (a, b) in enumerate(zip(old, new)):
        if a != b:
            raise SystemExit(f"different HTTP response at case {i}")
    print("case status bytes sha256")
    print("\n".join(new))
    print("28/28 matched old and new status, body bytes, SHA-256 and no-store")
