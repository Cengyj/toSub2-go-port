#!/usr/bin/env python3
"""Count owner collisions on the dense fixture. No call-site instrumentation in timing runs."""
import json
import os
from pathlib import Path
import runpy
import sys
here=Path(__file__).resolve().parent
root=Path.cwd()
old=Path(sys.argv[1]).resolve()
assert old!=root and (old/'internal/replenish/run_history.go').exists()
probe=runpy.run_path(str(here.parent/"round-2026-12-15/access.py"))
seed=(here/"dense.gotxt").read_text()
seed=seed[seed.index("func seedSyntheticOwners"):seed.index("func readSyntheticOwner")]
test=seed+r'''
func TestSyntheticAccessCounts(t *testing.T) {
    for _,children:=range []int{1,4,8} {
        s:=seedSyntheticOwners(t,children)
        look:=func(mode,id string,i int){
            counters=readCounters{}
            got,total,err:=s.Runs("sub2api",id,1,15)
            if err!=nil || got==nil || (i<0 && (total!=0 || len(got)!=0)) ||
                (i>=0 && (total!=1 || len(got)!=1 || got[0].OperationID!=historyRun(i).OperationID ||
                !got[0].ownsUploadOperation(id))) {t.Fatal("wrong owner",i,children,err)}
            if counters.BodyOpen!=counters.ReadAll {t.Fatal("incomplete body",i)}
            emitCounts(t,10000,fmt.Sprintf("children-%d/%s",children,mode))
        }
        key:=func(i int)string{return fmt.Sprintf("synthetic-%05d-%02d",i,children-1)}
        look("cold",key(0),0)
        for _,n:=range []int{0,1,5031,9999}{
            look(fmt.Sprintf("hit-%d",n),key(n),n)
        }
        for _,n:=range []int{99999,10001,20001,35042}{
            look(fmt.Sprintf("miss-%d",n),fmt.Sprintf("synthetic-%05d-00",n),-1)
        }
    }
}
'''
trees=[("old",old,{}),("new",root,{})]
if len(sys.argv)>2:
    folder=Path(sys.argv[2]).resolve().parent
    names=("run_owner.go","run_matrix_test.go","run_scope_test.go")
    files={root/"internal/replenish"/name:(folder/name).read_text() for name in names}
    trees.append(("contender",root,files))
result={}
for name,tree,extra in trees:
    os.chdir(tree)
    result[name]=probe["collect"]("replenish",["storage.go","run_history.go","run_index.go","run_version_darwin.go"],test,extra)
print(json.dumps(result,sort_keys=True,indent=2))
