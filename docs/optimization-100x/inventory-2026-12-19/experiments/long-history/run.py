#!/usr/bin/env python3
"""Run production browser components on disposable loopback data only."""
import argparse,json,os,subprocess,tempfile
from pathlib import Path

HERE=Path(__file__).resolve().parent
parser=argparse.ArgumentParser()
parser.add_argument("--before",type=Path,required=True)
parser.add_argument("--after",type=Path,required=True)
parser.add_argument("--output",type=Path,required=True)
parser.add_argument("--sizes",default="100,1000,10000")
parser.add_argument("--kinds",default="history,receipt,claim,vary")
parser.add_argument("--samples",type=int)
parser.add_argument("--rounds",type=int,default=1)
parser.add_argument("--chrome",default="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
parser.add_argument("--regression",action="store_true")
mode=parser.add_mutually_exclusive_group()
mode.add_argument("--summary-edge",action="store_true")
mode.add_argument("--find-mode",choices=["window","fragment","native"])
mode.add_argument("--calendar",action="store_true")
args=parser.parse_args()
if args.summary_edge or args.find_mode:
    args.samples=1
    args.sizes="4"
    args.kinds="history,claim" if args.find_mode in ("window","fragment") else "history"
if args.calendar:
    args.samples=1
    args.sizes="4"
    args.kinds="history,receipt"
roots={"before":args.before.resolve(),"after":args.after.resolve()}
def check_after(result):
    data=result["steps"][0]
    if args.summary_edge:
        return not data["closeSkippedToRefresh"] and all(data[k] for k in (
            "fromCloseBeforeRemoval","fromCloseAfterRemoval","fromMetadataToHistory",
            "fromOpenHistoryToFirstEvent","wrapAfterLastEvent","wrapAfterCollapsedHistory"))
    if args.find_mode=="window":
        return data["attempt"]["match"] and (result["kind"]!="history" or data["nestedAttempt"]["match"])
    if args.find_mode:
        return data["fragment"]["genericTarget"] and data["fragment"]["exposed"]
    if args.calendar:
        flags=("order","focus","disclosure")+(("history","tooltip") if result["kind"]=="history" else ("receipt","group","clock","observed"))
        return data["conditional"] and all(data[moment][key] for moment in ("initial","unchanged","zoneChange","nextDay") for key in flags)
    if "tab" in data:
        return data["tab"]["hidden"]==0
    return True

os.umask(0o077)
env={k:v for k,v in os.environ.items() if not k.startswith(("AUDIT_","TOSUB2_","CHECK_"))}
env["GOPROXY"]="off"
src=roots["before"]
for key in ["GOPATH","GOCACHE","GOMODCACHE"]:
    if not env.get(key):
        env[key]=subprocess.check_output(["go","env",key],cwd=src,text=True,env=env).strip()
with tempfile.TemporaryDirectory(prefix="inventory-long-") as basepath:
    scratch=Path(basepath).resolve()
    env.update(HOME=str(scratch),XDG_CACHE_HOME=str(scratch/"cache"),TMPDIR=str(scratch),TZ="UTC",GOMAXPROCS="3",GOFLAGS="-p=2")
    cdp=src/"internal/console/frontend_browser_cdp_test.go"
    original=cdp.read_text()
    if args.calendar:
        place="session := attached.Session"
        if original.count(place)!=1:raise SystemExit("unexpected isolated browser target")
        original=original.replace(place,place+"""
        if err := client.call(ctx, session, "Emulation.setTimezoneOverride", map[string]any{"timezoneId":"America/New_York"}, nil); err != nil { return result,err }
        """)
    tag="if options.RealTime {\n\t\tselect {"
    if original.count(tag)!=1:raise SystemExit("unexpected local real-clock probe")
    (scratch/"cdp.go").write_text(original.replace(tag,"if options.RealTime {\n\t\tgo dispatchLongKeys(ctx, client, session)\n\t\tselect {"))
    overlay=scratch/"overlay.json"
    overlay.write_text(json.dumps({"Replace":{str(cdp):str(scratch/"cdp.go"),
        str(src/"internal/console/zz_long_detail_test.go"):str(HERE/"long.gotxt")}}))
    binary=scratch/"browser.test"
    subprocess.run(["go","test","-c","-overlay",overlay,"-o",binary,"./internal/console"],cwd=src,env=env,check=True)
    driver=(HERE/("driver-clock.jsx" if args.calendar else "driver-find.jsx" if args.find_mode else "driver-edge.jsx" if args.summary_edge else "driver.jsx")).read_text()
    for side,root in roots.items():
        source=driver.replace("SOURCE/",str(root/"web/src")+"/")
        if args.calendar:
            reader=(root/"web/src/lib/inventory.js").read_text()
            source=source.replace("READER_MODE","conditional" if "X-Inventory-Validate" in reader else "plain")
        (scratch/(side+".jsx")).write_text(source)
    with args.output.open("x") as out:
        for n in map(int,args.sizes.split(",")):
            # A separate renderer per 10k sample bounds the peak live DOM.
            repeats = 3 if n==10000 and not args.samples else 1
            for cycle in range(args.rounds * repeats):
                samples=args.samples or {100:10,1000:5,10000:1}[n]
                for ki,kind in enumerate(args.kinds.split(",")):
                    sides=list(roots)
                    if (ki+cycle)%2:sides.reverse()
                    for side in sides:
                        print("trial",cycle+1,n,kind,side,flush=True)
                        trial=dict(env,CHECK_N=str(n),CHECK_SAMPLES=str(samples),CHECK_KIND=kind,CHECK_ENTRY=str(scratch/(side+".jsx")))
                        if args.find_mode:trial["CHECK_FIND"]=args.find_mode
                        cmd=[binary,"-test.count=1","-test.run=^TestAuditLongDetail$","-test.timeout=6m","-test.v","-upload-browser",args.chrome]
                        completed=subprocess.run(cmd,cwd=src/"internal/console",env=trial,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
                        found=[x for x in completed.stdout.splitlines() if x.startswith("LONGDETAIL ")]
                        if completed.returncode or len(found)!=1:raise SystemExit(completed.stdout)
                        result=json.loads(found[0].split(" ",1)[1])
                        result.update(side=side,round=cycle+1)
                        out.write(json.dumps(result,ensure_ascii=False)+"\n")
                        out.flush()
                        print("ms",result["wall_ms"],result["steps"][0],flush=True)
                        if side=="after" and not check_after(result):
                            raise SystemExit("candidate failed a browser postcondition")
    if args.regression:
        subprocess.run(["go","test","-count=1","-timeout","6m","-v","-run","^(TestFrontendInventoryInBrowser|TestFrontendInventoryBatchReadInBrowser)$/^(1280|320)$","./internal/console","-args","-upload-browser",args.chrome],cwd=roots["after"],env=env,check=True)
