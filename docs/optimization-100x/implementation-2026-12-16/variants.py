#!/usr/bin/env python3
"""Run disposable read-only counterexamples and the separate snapshot contender."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

here = Path(__file__).resolve().parent
root = Path.cwd()
env = dict(os.environ, GOWORK="off", GOPROXY="off", GOTELEMETRY="off", PWD=str(root))
jobs = root/"internal/jobs"
history = root/"internal/replenish"
browser = root/"internal/console"
with tempfile.TemporaryDirectory(prefix="synthetic-variants-") as d:
    d=Path(d)
    files={}
    def add(path,body):
        dest=d/path.name
        dest.write_text(body)
        files[str(path)]=str(dest)
    def run(pkg,*args):
        overlay=d/"variants.json"
        overlay.write_text(json.dumps({"Replace":files}))
        result=subprocess.run(["go","test","-buildvcs=false","-overlay="+str(overlay),"-timeout=10m","-v",*args,pkg],env=env,stdout=subprocess.PIPE,text=True)
        if result.returncode or "PASS\n" not in result.stdout or "SKIP" in result.stdout or "no tests" in result.stdout:
            print(result.stdout[-3000:])
            raise SystemExit("variant incomplete")
        return result.stdout
    add(jobs/"experiment_test.go",(here/"snapshot-probe.gotxt").read_text())
    snapshot=run("./internal/jobs","-count=1","-run","^TestSyntheticSnapshotWarning$")
    assert "unchanged_document=true unchanged_total=true changed_warning=true" in snapshot
    print("commit-only snapshot: unchanged_document=true unchanged_total=true changed_warning=true", flush=True)
    if "--behavior" not in sys.argv:
        text=run("./internal/jobs","-count=5","-run","^$","-bench","^BenchmarkSyntheticSnapshotProbe$","-benchmem","-benchtime=40x")
        samples=[line for line in text.splitlines() if "read-p95-ns" in line]
        assert len(samples)==20 and all("40" in line.split() for line in samples)
        print(*samples,sep="\n", flush=True)
    files.clear()
    path = history/"run_order.go"
    text = path.read_text()
    before="func runBefore(a, b time.Time) bool { return a.After(b) }"
    assert text.count(before)==1
    add(path,text.replace(before,before.replace("After","Before")))
    add(history/"variant_order_test.go",r'''package replenish
import ("testing";"reflect")
func TestSyntheticOneOrderingRule(t *testing.T){
 s:=historyService(t,t.TempDir())
 for i:=range 56 {
  r:=historyRun(i)
  if i%2==0 {r.Target="cpa"}
  writeHistoryRun(t,s,r)
 }
 pages:=0
 for _,ties:=range []bool{false,true}{
  if ties {
   for i:=range 56{
    r:=historyRun(i)
    if i%2==0 {r.Target="cpa"}
    r.At=historyRun(i%5).At
    writeHistoryRun(t,s,r)
   }
  }
  for _,target:=range []string{"","cpa","sub2api"}{
   for page:=1;page<=9;page++{
    want,n,err:=s.scanRuns(t.Context(),target,"",page,7)
    if err!=nil {t.Fatal(err)}
    for i:=1;i<len(want);i++ {if want[i].At.Before(want[i-1].At){t.Fatal("order change ignored")}}
    got,total,err:=s.Runs(target,"",page,7)
    if err!=nil || total!=n || !reflect.DeepEqual(want,got){t.Fatal("ordering rule duplicated",page)}
    pages++
   }
  }
 }
 t.Logf("one-rule pages=%d",pages)
}
''')
    order=run("./internal/replenish","-count=1","-run","^TestSyntheticOneOrderingRule$")
    assert "one-rule pages=54" in order
    add(browser/"variant_order_http_test.go",r'''package console
import("testing";"encoding/json";"fmt")
func TestSyntheticOneOrderingHTTP(t *testing.T){
 s:=localReadConsole(t,45,0)
 w:=frontendRequest(s,"GET",historyReadPath,nil,"synthetic-token")
 var history struct{ Total int;Items []struct{OperationID string `json:"operationId"`}}
 if w.Code!=200 || json.Unmarshal(w.Body.Bytes(),&history)!=nil || history.Total!=45 || len(history.Items)!=15 {t.Fatal("shape")}
 for i,row:=range history.Items{
  if row.OperationID!=fmt.Sprintf("local-%08d",i){t.Fatal("HTTP reordered service result")}
 }
}
''')
    assert "--- PASS: TestSyntheticOneOrderingHTTP" in run("./internal/console","-count=1","-run","^TestSyntheticOneOrderingHTTP$")
    print("one rule reversed: 54/54 pages including ties and both scopes, 15/15 HTTP rows. No HTTP or UI production overlay.")
    files.clear()
    add(browser/"variant_display_test.go", (here/"display.gotxt").read_text())
    assert "single-label variants=2 rows=15 changed-files=0 changed-wire=0" in run("./internal/console","-count=1","-run","^TestSyntheticDisplayOnly$")
    print("one presentation label: 2 variants x 15 records, one GET, identical wire and journal hashes.")
