#!/usr/bin/env python3
"""Standalone cost probes in a temporary Go overlay. No production switches."""
import json
import os
from pathlib import Path
import subprocess
import tempfile

GO = r'''
package replenish

import (
    "bytes"
    "encoding/json"
    "os"
    "sort"
    "strings"
    "testing"
    "time"
)

func BenchmarkHistoryCost(b *testing.B) {
    const target = "sub2api"
    const n = 10000
    _, s := seedHistoryPaths(b,n)
    rows,total,err := s.Runs(target,"",1,15)
    if err!=nil || total!=n || len(rows)!=15 { b.Fatal(total,err) }
    dir:=s.runDir(target)
    measure:=func(b *testing.B, work func()) {
        work()
        var samples []int64
        b.ReportAllocs()
        for b.Loop(){
            start:=time.Now()
            work()
            samples=append(samples,time.Since(start).Nanoseconds())
        }
        historyQuantiles(b,samples,"")
    }
    b.Run("directory",func(b *testing.B){
        measure(b,func(){
            es,err:=os.ReadDir(dir)
            if err!=nil || len(es)!=n { b.Fatal(err,len(es)) }
        })
    })
    b.Run("response",func(b *testing.B){
        view:=map[string]any{"items":rows,"total":total}
        var buffer bytes.Buffer
        measure(b,func(){
            buffer.Reset()
            if err:=json.NewEncoder(&buffer).Encode(view);err!=nil || buffer.Len()!=4601 { b.Fatal(buffer.Len(),err) }
        })
        b.ReportMetric(float64(buffer.Len()),"response-B")
    })
    b.Run("full-decode-then-page",func(b *testing.B){
        // A lighter sorting slice by itself still validates every body.
        type key struct { id string; at time.Time }
        measure(b,func(){
            es,err:=os.ReadDir(dir)
            if err!=nil { b.Fatal(err) }
            keys:=make([]key,0,len(es))
            for _,e:=range es {
                id,ok:=strings.CutSuffix(e.Name(),".json")
                if !ok || !ValidID(id){continue}
                row,err:=s.readRun(target,id)
                if err!=nil { b.Fatal(err) }
                keys=append(keys,key{id,row.At})
            }
            if len(keys)!=n { b.Fatal(len(keys)) }
            sort.Slice(keys,func(i,j int)bool{return keys[i].at.After(keys[j].at)})
            page:=make([]Run,0,15)
            for _,k:=range keys[:15]{
                row,err:=s.readRun(target,k.id)
                if err!=nil { b.Fatal(err) }
                page=append(page,row)
            }
            for i,r:=range page {
                if r.OperationID!=rows[i].OperationID || r.Target!=target || r.Code!="plan_ready" { b.Fatal(i) }
            }
        })
    })
    // VERSION-WALK
}
'''

WALK = r'''
    b.Run("versions-only",func(b *testing.B){
        measure(b,func(){
            count:=0
            err:=walkRunFiles(b.Context(),dir,func(name []byte,v runVersion)error{
                if len(name)==0 { b.Fatal("empty name") }
                count++
                return nil
            })
            if err!=nil || count!=n { b.Fatal(err,count) }
        })
    })
'''


if __name__ == "__main__":
    directory = Path.cwd() / "internal/replenish"
    source = GO.replace("// VERSION-WALK", WALK if (directory / "run_index.go").is_file() else "")
    with tempfile.TemporaryDirectory(prefix="history-cost-") as tmp:
        fixture = Path(tmp) / "synthetic_cost_test.go"
        fixture.write_text(source)
        overlay = Path(tmp) / "overlay.json"
        overlay.write_text(json.dumps({"Replace": {str(directory / fixture.name): str(fixture)}}))
        for name, times, rounds in [("directory|response|versions-only", 40, 5),
                                    ("full-decode-then-page", 12, 3)]:
            subprocess.run(["go", "test", "-buildvcs=false", "-overlay=" + str(overlay),
                            "-run", "^$", "-bench", "^BenchmarkHistoryCost$/^(" + name + ")$",
                            "-benchmem", "-benchtime=" + str(times) + "x",
                            "-count=" + str(rounds), "./internal/replenish"], check=True,
                           env=dict(os.environ, PWD=os.getcwd(), GOPROXY="off", GOTELEMETRY="off"))
