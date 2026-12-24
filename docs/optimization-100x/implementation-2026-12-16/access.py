#!/usr/bin/env python3
"""Re-use the opening round's isolated call-site instrumentation, outside timed runs."""
import json
import os
from pathlib import Path
import runpy
import sys

prior = Path(__file__).resolve().parent.parent / "round-2026-12-15"
access = runpy.run_path(str(prior / "access.py"))
HISTORY = r'''
func TestSyntheticAccessCounts(t *testing.T) {
	for _, n := range []int{SCALES} {
		root := t.TempDir()
		s := historyService(t, root)
		const target = "SCOPE"
		for _, name := range []string{"cpa","sub2api"} {
			if err:=os.MkdirAll(s.runDir(name),0700);err!=nil { t.Fatal(err) }
		}
		row:=func(i int) Run{
			r:=historyRun(i)
			if target=="" && i%2==0 { r.Target="cpa" }
			return r
		}
		for i:=range n {
			r:=row(i)
			data,err:=json.Marshal(r)
			if err!=nil { t.Fatal(err) }
			if err=os.WriteFile(s.runPath(r.Target,r.OperationID),data,0600);err!=nil { t.Fatal(err) }
		}
		read:=func(mode,id string,total,page,first int){
			counters=readCounters{}
			got,count,err:=s.Runs(target,id,page,15)
			if err!=nil || count!=total || len(got)!=min(total-15*(page-1),15) { t.Fatal(mode,count,err) }
			for i,r:=range got{
				want:=row(first-i)
				if r.OperationID!=want.OperationID || r.Target!=want.Target || r.Code!="plan_ready" { t.Fatal(mode,i) }
			}
			if counters.BodyOpen!=counters.ReadAll || total>0 && counters.BodyOpen==0 {t.Fatal("invalid count",mode)}
			emitCounts(t,n,mode)
		}
		read("cold","",n,1,n-1)
		read("warm","",n,1,n-1)
		read("deep","",n,(n+14)/15,(n-1)%15)
		read("direct",row(n-1).OperationID,1,1,n-1)
		read("miss","absent-synthetic",0,1,0)
		r:=row(0)
		r.Planned++
		r.Results=[]UploadResult{{ID:"fixture",OperationID:"child-synthetic",Code:"plan_ready"}}
		writeHistoryRun(t,s,r)
		read("after-write","",n,1,n-1)
		read("child","child-synthetic",1,1,0)
		if err:=s.Close(t.Context());err!=nil{t.Fatal(err)}
		s=historyService(t,root)
		read("restart","",n,1,n-1)
		writeHistoryRun(t,s,row(n))
		read("append","",n+1,1,n)
	}
}
'''

# Match the same native walker used by the page and count the hinted
# document as a body. A stale but valid hint is an explicit negative control.
STATUS = r'''
func TestSyntheticAccessCounts(t *testing.T) {
 for _,n:=range []int{100,1000,10000} {
  for _,mode:=range []string{"hint","missing","stale"} {
   root,s:=seedHistoryPaths(t,n)
   s.deps.Connection=func(string)Connection{return Connection{}}
   latest:=historyRun(n-1)
   if mode!="missing"{
    hint:=latest
    if mode=="stale"{hint=historyRun(0)}
    if err:=commit(t.Context(),s.path("sub2api","last"),hint);err!=nil{t.Fatal(err)}
   }
   for _,phase:=range []string{"cold","warm","restart"}{
    if phase=="restart"{
     if err:=s.Close(t.Context());err!=nil{t.Fatal(err)}
     s=historyService(t,root)
     s.deps.Connection=func(string)Connection{return Connection{}}
    }
    counters=readCounters{}
    state,err:=s.Status("sub2api")
    if err!=nil||state.LastRun==nil{t.Fatal("status read",mode,phase,err)}
    correct:=state.LastRun.OperationID==latest.OperationID
    if !correct && !(OPENING && mode=="stale" && state.LastRun.OperationID==historyRun(0).OperationID){t.Fatal("wrong result",mode,phase)}
    emitCounts(t,n,fmt.Sprintf("%s/%s/correct-%t",mode,phase,correct))
   }
  }
 }
}
'''

def fallback(tree):
    if sys.platform not in ("darwin", "linux"):
        raise SystemExit("force only on a native versioned reader")
    version = tree / "internal/privatefile"
    neutral = (version / "version_other.go").read_text().split("package privatefile",1)[1]
    walker = tree / "internal/replenish" / ("run_version_"+sys.platform+".go")
    assert walker.read_text().count("const historyVersions = true")==1
    return {version/("version_"+sys.platform+".go"):"package privatefile"+neutral,
            walker:walker.read_text().replace("const historyVersions = true","const historyVersions = false")}

def collect(tree, force, opening):
    os.chdir(tree)
    files=["storage.go","run_history.go","run_index.go","run_version_darwin.go"]
    overrides=fallback(tree) if force else {}
    results={}
    for key,scale,scope in (("one","10000,16384,16385","sub2api"),("split","10000,16385,32768","")):
        if force and key=="split": continue
        test=HISTORY.replace("SCALES",scale if not force else "100,1000,10000").replace("SCOPE",scope)
        results[key]=access["collect"]("replenish",files,test,overrides)
    if not force:
        files.extend(["run_recent.go","schedule.go"])
        results["status"]=access["collect"]("replenish",files,STATUS.replace("OPENING",str(opening).lower()),overrides)
    results["inventory"]=access["collect"]("inventory",["repository.go"],access["INVENTORY"],overrides)
    if force:
        for key in ("one","inventory"):
            assert results[key]["rows-10000/warm"]["BodyOpen"]==10000
    return results

if __name__=="__main__":
    old,root=Path(sys.argv[1]).resolve(),Path.cwd()
    assert old!=root
    result={}
    for key,tree in (("old",old),("new",root)):
        result[key]=collect(tree,False,key=="old")
        result[key+"-fallback"]=collect(tree,True,key=="old")
    print(json.dumps(result,indent=2,sort_keys=True))
