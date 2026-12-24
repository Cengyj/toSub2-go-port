#!/usr/bin/env python3
"""Paired, serial native benchmarks. Supply a restored opening tree and an empty output dir."""
import json, os, runpy, subprocess, sys, tempfile, time
from pathlib import Path
ROOT = Path.cwd()
OLD = Path(sys.argv[1]).resolve()
OUT = Path(sys.argv[2]).resolve()
MODE = sys.argv[3]
DIAGNOSTIC = "resources" if MODE=="resource-check" else MODE
if OLD == ROOT or not (OLD/'internal/replenish/run_history.go').is_file():
    raise SystemExit("use the saved working tree as old")
if ROOT in OUT.parents or OLD in OUT.parents:
    raise SystemExit("use a new output directory outside both source trees")
OUT.mkdir(parents=True,exist_ok=False)
instrument=runpy.run_path(str(Path(__file__).with_name("instrument.py")))
env = dict(os.environ, GOMAXPROCS="12", GOPROXY="off", GOTELEMETRY="off", GOWORK="off")
tmp = tempfile.TemporaryDirectory()
lab = Path(tmp.name)
pair_order = open(OUT/"order.tsv","w")
packages = set()
def compile_pair(pkg):
    if pkg in packages: return
    for label, tree in (("old",OLD),("new",ROOT)):
        replace = {}
        if pkg == "replenish":
            case = Path("internal/replenish/run_history_benchmark_test.go")
            data = (tree/case).read_text()
            assert data.count("[]int{100, 1000, 10000}") == 1
            output = lab/(label+"_scales_test.go")
            output.write_text(data.replace("[]int{100, 1000, 10000}", "[]int{100, 1000, 10000, 16383, 16384, 16385, 32768, 65537}"))
            replace[str(tree/case)] = str(output)
            shared = case.with_name("run_capacity_benchmark_test.go")
            if label=="old":
                assert not (tree/shared).exists()
                replace[str(tree/shared)] = str(ROOT/shared)
        if pkg == "console" and MODE.startswith("app"):
            shared = Path("internal/console/frontend_account_page_scope_browser_test.go")
            if label=="old":
                assert not (tree/shared).exists()
                replace[str(tree/shared)]=str(ROOT/shared)
        instrument["apply"](DIAGNOSTIC,pkg,tree,label,lab,replace)
        if not MODE.startswith("app") and DIAGNOSTIC not in ("stages","resources"):
            instrument["save_samples"](pkg,tree,label,lab,replace)
        overlay = lab/(label+".json")
        overlay.write_text(json.dumps({"Replace":replace}))
        subprocess.run(["go","test","-buildvcs=false","-mod=readonly","-overlay="+str(overlay),"-c","-o",str(lab/(label+pkg)),"./internal/"+pkg],cwd=tree,env=dict(env,PWD=str(tree)),check=True)
    packages.add(pkg)

def pair(tag,pkg,pattern,iterations=40,rounds=5,lines=1,extra=None):
    compile_pair(pkg)
    for i in range(1,rounds+1):
        for side in (("old","new") if i%2 else ("new","old")):
            path = OUT/(f"{tag}-{i}-{side}.txt")
            tree = OLD if side=="old" else ROOT
            wd = tree/"internal"/pkg
            args=[str(lab/(side+pkg)),"-test.count=1","-test.timeout=45m"]
            if iterations:
                case = pattern if isinstance(pattern,str) else pattern[side]
                args+=["-test.run=^$","-test.bench="+case,"-test.benchmem","-test.benchtime="+str(iterations)+"x"]
            else:
                args+=["-test.run="+pattern,"-test.v"]
                if pkg=="console": args+=["-upload-browser",env["BROWSER_BIN"]]
            started=time.time()
            with path.open("w") as stream:
                result=subprocess.run(args,cwd=wd,stdout=stream,stderr=subprocess.STDOUT,env=dict(env,PWD=str(wd),TOSUB2_SAMPLE_FILE=str(path.with_suffix(".jsonl")),**(extra or {})))
            print(tag,i,side,result.returncode,round(time.time()-started,3),sep="\t",file=pair_order,flush=True)
            text=path.read_text()
            if result.returncode or "\nPASS\n" not in text or "SKIP" in text or "no tests" in text:
                raise SystemExit("incomplete case: "+str(path))
            if iterations:
                if DIAGNOSTIC!="resources" and not path.with_suffix(".jsonl").is_file():
                    raise SystemExit("missing raw samples: "+str(path))
                measured=[ln for ln in text.splitlines() if ln.startswith("Benchmark")]
                if len(measured)!=lines or any(int(row.split()[1])!=iterations for row in measured):
                    raise SystemExit("missing samples: "+str(path))
            elif tag=="resources":
                assert "peak_sampled_heap=" in text
            elif tag=="chrome":
                assert "real-clock-us" in text
            else:
                assert text.count("app-window ")==int(extra["TOSUB2_APP_WINDOWS"])*len(extra["TOSUB2_APP_PAGES"].split(",")) and text.count("app-changes ")==1
        print(tag,i,flush=True)

if MODE=="main":
    pair("page","replenish","^BenchmarkLocalRunHistoryPage$/^rows-10000$")
    pair("boundary","replenish","^BenchmarkLocalRunHistoryPage$/^rows-(16383|16384|16385)$",lines=3)
    pair("combined","replenish","^BenchmarkRunHistoryCapacity$/^rows-16385$/^split$")
    pair("lookup","replenish","^BenchmarkRunHistoryPaths$/^rows-10000$/^(deep|direct|child|miss)$",lines=4)
elif MODE=="interior":
    pair("interior","replenish","^BenchmarkRunHistoryInterior$",lines=4)
elif MODE=="transition":
    pair("promotion","replenish","^BenchmarkRunHistoryTransition$",lines=2)
elif MODE=="dense":
    pair("owners","replenish","^BenchmarkSyntheticOwners$",lines=4)
elif MODE=="scale-check":
    pair("inventory","inventory","^BenchmarkPublicInventoryList$/^rows-10000$/^list$",iterations=120,rounds=9)
    pair("http","console","^BenchmarkLocalRunHistoryHTTP$/^rows-10000$",iterations=240,rounds=11)
    pair("compact","console","^BenchmarkLocalListTransport$/^rows-1000$/^compact$",iterations=240,rounds=11)
    pair("query","console","^BenchmarkLocalListTransport$/^rows-1000$/^(query-full|query-compact)$",iterations=1200,rounds=11,lines=2)
elif MODE=="chrome-check":
    pair("chrome","console","^TestFrontendLocalReadTimingInBrowser$",iterations=0,rounds=13)
elif MODE=="status-check":
    pair("completion","replenish","^BenchmarkRunHistoryCompletion$",iterations=100,rounds=9,lines=2)
elif MODE=="large":
    pair("large","replenish","^BenchmarkLocalRunHistoryPage$/^rows-(32768|65537)$",iterations=8,lines=2)
    pair("split","replenish","^BenchmarkRunHistoryCapacity$/^rows-(16385|32768)$/^(empty|skew|split)$",iterations=8,lines=5)
    pair("huge","replenish","^BenchmarkRunHistoryCapacity$/^rows-65537$/^split$",iterations=8)
    pair("updates","replenish","^BenchmarkRunHistoryCapacityWrite$",iterations=8,lines=3)
elif MODE=="matrix":
    pair("mixed","replenish","^BenchmarkRunHistoryCapacity$/^rows-16385$/^(skew|empty)$",lines=2)
    pair("updates","replenish","^BenchmarkRunHistoryCapacityWrite$",lines=3)
elif MODE=="status":
    pair("completion","replenish","^BenchmarkRunHistoryCompletion$",lines=2)
elif MODE=="inventory":
    pair("inventory","inventory","^BenchmarkPublicInventoryList$/^rows-10000$/^list$")
elif MODE=="fallback":
    pair("history","replenish","^BenchmarkLocalRunHistoryPage$/^rows-10000$")
    pair("inventory","inventory","^BenchmarkPublicInventoryList$/^rows-10000$/^list$")
elif MODE=="stages":
    pair("stages","jobs","^BenchmarkSyntheticCommitStages$")
elif MODE=="navigation":
    pattern="^BenchmarkLocalListTransport$/^rows-1000$/"
    pair("navigation","console",{"old":pattern+"^compact$","new":pattern+"^summary$"})
elif MODE=="resource-check":
    pair("page","replenish","^BenchmarkLocalRunHistoryPage$/^rows-16385$",iterations=40,rounds=9)
    pair("both","replenish","^BenchmarkRunHistoryCapacity$/^rows-16385$/^split$",iterations=40,rounds=9)
    pair("wire","console","^BenchmarkLocalListTransport$/^rows-1000$/^(compact|query-full|query-compact)$",iterations=400,rounds=9,lines=3)
    pair("hint","replenish","^BenchmarkRunHistoryCompletion$/^hint$",iterations=160,rounds=9)
elif MODE=="resources":
    # Separate processes. Includes diagnostic overhead and validation in CPU.
    pair("page","replenish","^BenchmarkLocalRunHistoryPage$/^rows-(10000|16385)$",iterations=12,rounds=3,lines=2)
    pair("both","replenish","^BenchmarkRunHistoryCapacity$/^rows-16385$/^split$",iterations=12,rounds=3)
    pair("lookup","replenish","^BenchmarkRunHistoryPaths$/^rows-10000$/^(deep|child|miss|restart|after-write|concurrent)$",iterations=12,rounds=3,lines=6)
    pair("exact","replenish","^BenchmarkRunHistoryPaths$/^rows-10000$/^direct$",iterations=2000,rounds=3)
    pair("status","replenish","^BenchmarkRunHistoryCompletion$",iterations=12,rounds=3,lines=2)
    pair("http","console","^BenchmarkLocalRunHistoryHTTP$/^rows-10000$",rounds=3)
    pattern="^BenchmarkLocalListTransport$/^rows-1000$/"
    pair("wire","console",pattern+"^(compact|full|query-full|query-compact)$",rounds=3,lines=4)
    pair("navigation","console",{"old":pattern+"^compact$","new":pattern+"^summary$"},rounds=3)
    pair("commit","jobs","^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$",rounds=3,lines=2)
    pair("inventory","inventory","^BenchmarkPublicInventoryList$/^rows-10000$/^list$",iterations=12,rounds=3)
elif MODE=="mix":
    pair("mix","jobs","^BenchmarkMetadataCommitMix$",lines=3)
    pair("restore","jobs","^BenchmarkLocalMetadataRestore$/^accounts-1000$")
elif MODE=="cycles":
    pair("resources","jobs","^TestSyntheticManagerResources$",iterations=0,rounds=1)
elif MODE=="cost":
    pair("cost","replenish","^BenchmarkRunHistoryPaths$/^rows-10000$/^(restart|after-write|write|concurrent)$",lines=4)
    pair("publish","replenish","^BenchmarkRunHistoryPublication$",lines=3)
    pair("resources","replenish","^TestRunHistoryResourceCycle$",iterations=0,rounds=1,extra={"TOSUB2_SYNTHETIC_HISTORY_RESOURCES":"1"})
elif MODE=="network":
    pair("http","console","^BenchmarkLocalRunHistoryHTTP$/^rows-10000$")
    pair("wire","console","^BenchmarkLocalListTransport$/^rows-1000$/^(compact|full|query-full|query-compact)$",lines=4)
    pair("chrome","console","^TestFrontendLocalReadTimingInBrowser$",iterations=0)
elif MODE=="metadata":
    pair("commit","jobs","^Benchmark(ScaleMetadataCommit|MetadataCommitLockWait)$/^accounts-1000$/^(logs|readers)-20$",lines=2)
    pair("accounts","jobs","^Benchmark(ScaleFilteredAccounts|ScalePublicAccounts)$/^accounts-1000$/^(logs-20|matched-2)$",lines=2)
elif MODE=="stable":
    # Independent rounds at and below the dense boundary. A new process
    # for each side avoids slowdown from the preceding oversized rebuild.
    pair("page","replenish","^BenchmarkLocalRunHistoryPage$/^rows-10000$",iterations=240,rounds=11)
    pair("boundary","replenish","^BenchmarkLocalRunHistoryPage$/^rows-(16383|16384)$",iterations=160,rounds=9,lines=2)
    pair("deep","replenish","^BenchmarkRunHistoryPaths$/^rows-10000$/^deep$",iterations=240,rounds=11)
elif MODE=="refresh":
    pair("publish","replenish","^BenchmarkRunHistoryPublication$",iterations=120,rounds=9,lines=3)
elif MODE=="walk":
    pair("walk","replenish","^BenchmarkSyntheticHistoryStages$",iterations=80,rounds=5,lines=2)
elif MODE=="guard":
    pair("page","replenish","^BenchmarkLocalRunHistoryPage$/^rows-10000$",iterations=120,rounds=7)
    pair("direct","replenish","^BenchmarkRunHistoryPaths$/^rows-10000$/^direct$",iterations=5000,rounds=9)
    pair("deep","replenish","^BenchmarkRunHistoryPaths$/^rows-10000$/^deep$",iterations=120,rounds=7)
elif MODE.startswith("app"):
    single={"app":"inventory","app-settings":"settings","app-monitor":"monitor","app-trash":"trash"}
    if MODE not in (*single,"app-smoke","app-review","app-extra","app-smoke-extra","app-changes"):
        raise SystemExit("unknown app suite")
    count,rounds = (40,5) if MODE in single else (1,1) if MODE.startswith("app-smoke") else (1,5) if MODE=="app-changes" else (3,5)
    pages = single.get(MODE, "settings,monitor,trash" if MODE.endswith("extra") else "inventory")
    pair("app","console","^TestFrontendAccountPageScopeInBrowser$",iterations=0,rounds=rounds,
         extra={"TOSUB2_APP_CHANGES":"40" if MODE=="app-changes" else "1","TOSUB2_APP_WINDOWS":str(count),"TOSUB2_APP_PAGES":pages,"TOSUB2_APP_DRIVER":str(ROOT/"web/test/account-page-scope.jsx")})
else:
    raise SystemExit("unknown suite")
