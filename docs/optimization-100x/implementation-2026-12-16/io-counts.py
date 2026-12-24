#!/usr/bin/env python3
"""Isolated metadata and discovery call counts. No benchmark timers or host paths in output."""
import json, os, subprocess, sys, tempfile
from pathlib import Path
root=Path.cwd()
old=Path(sys.argv[1]).resolve()
assert root!=old and (old/"internal/jobs/metadata.go").exists()
test=r'''
package console

import (
    "encoding/json"
    "fmt"
    "os"
    "path/filepath"
    "testing"
    "tosub2-go-port/internal/jobs"
    "tosub2-go-port/internal/store"
)

func TestSyntheticAccountIO(t *testing.T){
    s:=localReadConsole(t,0,1000)
    nav:="NAVIGATION"
    peek:=func(stage,url string,expect int){
        jobs.SyntheticDiscoveryCalls=0
        store.SyntheticIO=map[string]int{}
        w:=frontendRequest(s,"GET",url,nil,"synthetic-token")
        var decoded struct{
            Total int
            Pagination struct{Total int}
        }
        if w.Code!=200 || json.Unmarshal(w.Body.Bytes(),&decoded)!=nil ||
            max(decoded.Total,decoded.Pagination.Total)!=expect {t.Fatal("invalid read",stage,w.Code)}
        d:=store.SyntheticIO
        d["response"]=w.Body.Len()
        d["discovery"]=jobs.SyntheticDiscoveryCalls
        raw,_:=json.Marshal(d)
        t.Logf("METRIC %s %s",stage,raw)
    }
    const full="/api/jobs?selection=compact&page=1"
    peek("first",nav,1000)
    peek("throttled",nav,1000)
    peek("return",full,1000)
    for i:=range 3{
        name:=fmt.Sprintf("synthetic-%04d",i)
        dir:=filepath.Join(s.cfg.OutputRoot,name)
        if err:=os.Mkdir(dir,0700);err!=nil{t.Fatal(err)}
        if err:=os.WriteFile(filepath.Join(dir,"job-meta.json"),[]byte(fmt.Sprintf(`{"id":"%s","email":"%s@example.test","status":"imported"}`,name,name)),0600);err!=nil{t.Fatal(err)}
        // Force only the same existing local discovery code path. The timed
        // App trials use the unmodified 2s throttle, never this hook.
        jobs.SyntheticDiscoveryCalls=0
        store.SyntheticIO=map[string]int{}
        s.syncOutputs(t.Context(),true)
        d:=store.SyntheticIO
        if len(s.jobs.List())!=1001+i || jobs.SyntheticDiscoveryCalls!=1 || d["replacements"]!=1||d["dirSync"]!=1||d["fileSync"]!=1 {t.Fatal("publication counts",i)}
        raw,_:=json.Marshal(d)
        t.Logf("METRIC import-%d %s",i,raw)
        peek(fmt.Sprintf("after-%d",i),nav,1001+i)
    }
}
'''
def replace(body,needle,new):
    assert body.count(needle)==1,needle
    return body.replace(needle,new)

result={}
with tempfile.TemporaryDirectory() as work:
    tmp=Path(work).resolve()
    for side,tree in (("old",old),("new",root)):
        files={}
        def add(path, content):
            out=tmp/(side+path.name)
            out.write_text(content)
            files[str(path)]=str(out)
        folder=tree/"internal"
        path=folder/"store/store.go"
        body=path.read_text()
        for needle,attr in (("tmp, err := privatefile.CreateTemp(","temps"),("n, err := write(tmp, data)","writes"),
                            ("err = tmp.Sync()","fileSync"),("if err = os.Rename(tmpName, target)","replacements"),
                            ("if err := syncDir(s.Root);","dirSync")):
            count='SyntheticIO["'+attr+'"]++;'
            if attr=="writes":count+=' SyntheticIO["bytes"]+=len(data);'
            body=replace(body,needle,count+needle)
        add(path,body+'\nvar SyntheticIO=map[string]int{}\n')
        path=folder/"jobs/discovery.go"
        add(path,replace(path.read_text(),"entries, err := os.ReadDir(m.store.Root)","SyntheticDiscoveryCalls++; entries, err := os.ReadDir(m.store.Root)")+'\nvar SyntheticDiscoveryCalls int\n')
        nav="/api/jobs?selection=compact&page=1" if side=="old" else "/api/account-summary"
        add(folder/"console/synthetic_io_test.go",test.replace("NAVIGATION",nav))
        manifest=tmp/(side+".json")
        manifest.write_text(json.dumps({"Replace":files}))
        p=subprocess.run(["go","test","-buildvcs=false","-overlay="+str(manifest),"-count=1","-run","^TestSyntheticAccountIO$","-v","./internal/console"],
             cwd=tree,env=dict(os.environ,PWD=str(tree),GOPROXY="off",GOWORK="off",GOTELEMETRY="off"),stdout=subprocess.PIPE,text=True)
        if p.returncode or "PASS\n" not in p.stdout:
            print(p.stdout[-800:],file=sys.stderr)
            raise SystemExit("account IO trial failed")
        metrics={}
        for line in p.stdout.splitlines():
            if "METRIC " in line:
                stage,data=line.split("METRIC ",1)[1].split(" ",1)
                metrics[stage]=json.loads(data)
        assert len(metrics)==9 and metrics["first"]["discovery"]==1
        for key,value in metrics.items():
            if not key.startswith("import-"):
                assert value.get("writes",0)==0 and (key=="first" or not value["discovery"])
        result[side]=metrics
print(json.dumps(result,indent=2,sort_keys=True))
