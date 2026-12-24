#!/usr/bin/env python3
"""Count project-level filesystem calls or diagnose durable write stages in a separate overlay."""
import argparse, hashlib, json, os, re, subprocess, sys, tempfile
from pathlib import Path

D = Path(__file__).resolve().parent
PROBES = next((d for d in (D, D.parent, D.parent/"probes") if (d/"inventory_write.gotxt").is_file()), D.parent)
PACKAGES = ("privatefile", "privatestate", "inventory", "replenish", "accountlock")
JOBS = {
    "Write": ("inventory", "write.fresh,write.replay_real,write.duplicate,write.download,write.current,write.pause,write.activate,write.remove,write.reimport"),
    "Read": ("inventory", "read.cold,read.first,read.last,read.exact,read.get,read.snapshot,read.owned,read.concurrent,read.changed"),
    "History": ("replenish", "history.cold,history.first,history.last,history.deep,history.direct,history.child,history.miss,history.status,history.after-write,history.append"),
    "HistoryBody": ("replenish", "journal.finish,journal.latest,journal.one"),
    "Recent": ("console", "recent.open,recent.stable"),
    "Policy": ("replenish", "policy.idle,policy.observe,policy.preview,policy.advance"),
    "Lifecycle": ("console", "life.switch,life.import,life.replay,life.duplicate,life.pause,life.activate,life.download,life.remove,life.restore,life.manual,life.cpa,life.unknown,life.restart"),
    "Polling": ("console", "poll.open,poll.stable"),
    "HTTP": ("console", "http.first,http.lookup,http.history,http.manual,http.target,http.read,http.recheck,http.workflow"),
}
# Additional matrix probes can be requested without changing the default
# workload, keeping existing count runs and their selected cases reproducible.
OPTIONAL = {"Read": "read.broad,read.multi,read.cross", "Policy":"policy.idle100"}
# Every match delegates to the original Go operation, without changing values,
# flags, buffer sizes, call ordering, retry behavior or any durability branch.
# Tally point names so a missing overlay cannot silently report zero I/O.
def instrument(source, package, tally, filename):
    original = source
    prefix = "" if package == "privatefile" else "privatefile."
    path = package+"/"+filename
    def once(key, old, new=None):
        nonlocal source
        if source.count(old)!=1:
            raise RuntimeError(f"{path}: expected exactly one {key} site: {old}")
        if new is not None:
            source = source.replace(old,new)
        tally[key] = tally.get(key,0)+1

    # Only explicitly identified directory handles are counted. Preserve
    # defer placement (including closures) and the original returned error.
    def directory(handle, arg, deferred=True, flags=""):
        call = f"os.OpenFile({arg}, {flags}, 0)" if flags else f"os.Open({arg})"
        statement = f"{handle}, err := {call}"
        # Leave the original open expression for the shared os.Open and
        # os.OpenFile counters. Count directory attempts as a subset.
        once("directory_open", statement,
             statement+f'\n\t{prefix}AuditCompletion("directory_open", {arg}, err)')
        start = "defer " if deferred else ""
        once("directory_close", start+handle+".Close()",
             start+prefix+f'AuditClose("directory_close", {handle})')
    if path=="privatefile/durable.go":
        tally["deferred_cleanup"] = int("defer os.Remove(name)" in source)
        once("temp_cleanup", "os.Remove(name)", "AuditTempCleanup(name)")
    elif path=="privatefile/privatefile_unix.go":
        directory("file","path")
        if "func verifyUnixFile(" in source:
            call = "verifyUnixFile(info.Mode().IsRegular(), info.Mode().Perm())"
            once("permission","return "+call,"return auditVerified(auditBucket(file.Name()), "+call+")")
        else:
            cond = "!info.Mode().IsRegular() || info.Mode().Perm() != 0600"
            once("permission","if "+cond+" {","if auditPermission(auditBucket(file.Name()), "+cond+") {")
    elif path=="privatefile/durable_unix.go":
        directory("dir","path")
    elif path=="privatefile/version_linux.go" and "func LstatVersion(" in source:
        # Count one logical lookup before the retry loop and every direct
        # syscall inside it. LstatVersion on other platforms uses os.Lstat,
        # which the common path wrapper already counts exactly once.
        start = "func LstatVersion(path string) (Version, bool, error) {"
        once("linux_version",start,start+'\n\tauditScope := auditBucket(path)\n\tauditAdd(auditScope, "lstat_version", 1)\n\tauditAdd(auditScope, "lstat", 1)')
        call = "err := syscall.Lstat(path, &st)"
        once("raw_lstat",call,call+'\n\t\tauditRaw(auditScope, "raw_lstat", 0, err)')
    elif path=="privatefile/lstat_other.go":
        call = "info, err := os.Lstat(path)"
        once("other_version",call,'auditAdd(auditBucket(path), "lstat_version", 1)\n\t'+call)
    elif path=="inventory/repository.go" and "privatefile.LstatVersion(" in source:
        once("item_version","privatefile.LstatVersion(path)")
    elif path=="replenish/run_version_linux.go" and "privatefile.LstatVersion(" in source:
        directory("f","dir",False,"os.O_RDONLY|syscall.O_DIRECTORY")
        once("run_version",'privatefile.LstatVersion(dir + "/" + name)')
    elif path=="replenish/run_version_darwin.go":
        flags = "os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK" if "f, err := os.OpenFile(" in source else ""
        directory("f","dir",flags=flags)
        if "func (w *runWalk) prepareColdJournals(" in source:
            flags = "os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_DIRECTORY" if "dir, err := os.OpenFile(" in source else ""
            directory("dir","path",False,flags)
            once("relative_runs","privatefile.ReadVersionAt(dir, name.file(),")
    elif path=="replenish/run_index.go" and "w.prepareColdJournals(" in source:
        once("cold_journals","w.prepareColdJournals(s.runDir(target))")
    elif path=="inventory/scan.go":
        directory("f","dir",False)
    elif path=="inventory/scan_darwin.go":
        def named_close(kind, arg):
            create = f"f := os.NewFile(uintptr(fd), {arg})\n\tdefer "
            once(kind,create+"f.Close()",create+prefix+f'AuditClose("{kind}", f)')
        named_close("directory_close","dir")
        if "privatefile.ReadVersionAt(" in source:
            once("relative_items","privatefile.ReadVersionAt(dir, name,")
        else:
            named_close("relative_close","name")
    elif path=="privatefile/read_darwin.go" and "func ReadVersionAt(" in source:
        # Thread the directory bucket through the private reader rather
        # than guessing it from a basename, expected version or file size.
        once("relative_close","defer unix.Close(fd)",
             "auditScope := auditBucket(dir.Name())\n\tdefer auditDescriptorClose(auditScope, fd, unix.Close)")
        once("pre_read_fstat","v := descriptorVersion(fd)",
             'v := descriptorVersion(fd, auditScope, "pre_read_fstat")')
        once("post_read_fstat","!v.Matches(descriptorVersion(fd))",
             '!v.Matches(descriptorVersion(fd, auditScope, "post_read_fstat"))')
        once("direct_reader","func descriptorVersion(fd int) Version {",
             "func descriptorVersion(fd int, auditScope, auditStage string) Version {\n\tauditFstat(auditScope, auditStage)")
        once("raw_fstat","err := syscall.Fstat(fd, &stat)",
             'err := syscall.Fstat(fd, &stat)\n\t\tauditRaw(auditScope, "raw_fstat", 0, err)')
        call = "verifyUnixFile(v.Mode&syscall.S_IFMT == syscall.S_IFREG, os.FileMode(v.Mode).Perm())"
        once("permission",call,"auditVerified(auditScope, "+call+")")
        once("raw_type","type regularDescriptor int",
             "type regularDescriptor struct {\n\tnumber int\n\tgroup string\n}\n\n"
             "func (fd regularDescriptor) auditGroup() string { return fd.group }")
        once("raw_reader","readSized(regularDescriptor(fd),",
             "readSized(regularDescriptor{number: fd, group: auditScope},")
        once("raw_read","n, err := syscall.Read(int(fd), p)",
             'n, err := syscall.Read(fd.number, p)\n\t\tauditRaw(fd.group, "raw_read", n, err)')

    def fix(line):
        if line.lstrip().startswith("//"):
            return line
        def sub(key, pattern, replacement):
            nonlocal line
            line, count = re.subn(pattern, replacement, line)
            if count:
                tally[key] = tally.get(key, 0) + count
        for method in ("Lstat", "Stat", "Open"):
            sub(method, r"\bos\."+method+r"\b", prefix+'AuditPath("'+method.lower()+'", os.'+method+')')
        sub("openfile", r"\bos\.OpenFile\(", prefix+"AuditOpenFile(")
        sub("readdir", r"\bos\.ReadDir\(", prefix+"AuditReadDir(")
        sub("names", r"\bf\.Readdirnames\(", prefix+"AuditReadNames(f, ")
        if package=="inventory" and filename=="scan_darwin.go":
            sub("pre_read_fstat", r"(opened, err := )f\.Stat\(\)", r"\1"+prefix+'AuditFileStat(f, "pre_read_fstat")')
            sub("post_read_fstat", r"(after, err := )f\.Stat\(\)", r"\1"+prefix+'AuditFileStat(f, "post_read_fstat")')
        sub("fstat", r"\b(f|file)\.Stat\(\)", prefix+r'AuditFileStat(\1, "")')
        if re.search(r"\b\w+\.Stat\(\)",line):
            raise RuntimeError("unrecognized File.Stat in "+filename)
        if package=="replenish" and filename=="status_validation.go":
            sub("status_versions", r"\b(?:p\.file|proof\.file|before)\.Matches\((?:privatefile\.VersionOf\((?:info|opened)\)|before)\)",
                prefix+r"AuditStatusVersion(\g<0>)")
        sub("entry", r"\b(e|entry)\.Info\(\)", prefix+r'AuditInfo("entry_info", \1.Info)')
        sub("limited", r"\bio\.LimitReader\((f|file),", "io.LimitReader("+prefix+r"AuditRead(\1),")
        sub("full", r"\bio\.ReadFull\(f,", "io.ReadFull("+prefix+"AuditRead(f),")
        sub("write", r"\bfile\.Write\(data\)", prefix+"AuditWrite(file, data)")
        sub("replace", r"\bops\.replace\(name, path\)", prefix+r'AuditCompletion("renames", path, ops.replace(name, path))')
        sub("remove", r"\bops\.remove\(path\)", prefix+r'AuditCompletion("durable_removals", path, ops.remove(path))')
        for handle, label in (("file","file_sync"), ("dir","dir_sync")):
            sub(label, r"\b"+handle+r"\.Sync\(\)", prefix+'AuditCompletion("'+label+'", '+handle+'.Name(), '+handle+'.Sync())')
        if "unix.Open(" in line:
            found=re.search(r'\w+, (\w+) := unix\.Open\((\w+), [^,]*unix\.O_DIRECTORY[^,]*, 0\)$',line)
            if not found: raise RuntimeError("unrecognized directory-open measurement point")
            tally["unix_dir_open"]=tally.get("unix_dir_open",0)+1
            tally["directory_open"]=tally.get("directory_open",0)+1
            line += '\n\t'+prefix+'AuditCompletion("unix_dir_open", '+found[2]+', '+found[1]+')'
            line += '\n\t'+prefix+'AuditCompletion("directory_open", '+found[2]+', '+found[1]+')'
        if "unix.Openat(" in line:
            found=re.search(r'\w+, (\w+) := unix\.Openat\(int\((\w+)\.Fd\(\)\),.*\)$',line)
            if not found: raise RuntimeError("unrecognized relative-open measurement point")
            tally["openat"]=tally.get("openat",0)+1
            line += '\n\t'+prefix+'AuditCompletion("openat", '+found[2]+'.Name(), '+found[1]+')'
        if "syscall.Syscall6(unix.SYS_GETATTRLISTBULK," in line:
            tally["bulk"] = tally.get("bulk", 0) + 1
            line += "\n\t\t"+prefix+"AuditBulk(f,count,errno!=0)"
        if filename in ("bulk_darwin.go","run_version_darwin.go") and "if err := visit(name, v);" in line:
            tally["bulk_record_bytes"]=tally.get("bulk_record_bytes",0)+1
            line="\t\t\t"+prefix+"AuditBulkRecord(f,len(data)-len(rest))\n"+line
        return line
    body = "\n".join(fix(line) for line in source.split("\n"))
    if body != original and prefix and '"tosub2-go-port/internal/privatefile"' not in body:
        body=body.replace("package "+package+"\n", "package "+package+'\nimport "tosub2-go-port/internal/privatefile"\n', 1)
    return body

def overlay(src, build, probes, tests, variant):
    paths, tally = {}, {}
    def add(path, text):
        virtual=src/"internal"/path
        local=build/"shadow"/path
        local.parent.mkdir(exist_ok=True,parents=True)
        local.write_text(text)
        paths[str(virtual)]=str(local)
    for pkg in PACKAGES:
        for f in sorted((src/"internal"/pkg).glob("*.go")):
            if f.name.endswith(("_test.go","_windows.go")):
                continue
            orig=f.read_text()
            changed=instrument(orig,pkg,tally,f.name)
            if changed!=orig:
                add(Path(pkg)/f.name,changed)
    for key in ("Lstat","Stat","Open","openfile","readdir","fstat","entry","limited","write","replace","remove","file_sync","dir_sync","bulk"):
        if not tally.get(key):
            raise RuntimeError("missing measurement point "+key)
    # Fail before recording any measurements if either source no longer has
    # the known scan/read/status implementation. The same source overlays
    # are validated on Linux even though they include Darwin-only files.
    current = int(variant=="after")
    items = int(current and bool(tally.get("relative_items")))
    runs = int(current and bool(tally.get("cold_journals")))
    direct = int(bool(items or runs))
    portable = int(current and bool(tally.get("item_version")))
    # Legacy inventory had its own Openat. A transition with just the
    # history reader migrated legitimately contains two distinct sites.
    relative = current-items+direct
    directories = 3+2*current+runs+portable
    check=dict(limited=3-2*current,full=current,names=current+portable,unix_dir_open=current,
               item_version=portable,run_version=portable,linux_version=portable,
               other_version=portable,raw_lstat=portable,
               status_versions=3*current,bulk=1,bulk_record_bytes=1,temp_cleanup=1,
               directory_open=directories,directory_close=directories,
               relative_items=items,relative_runs=runs,cold_journals=runs,
               openat=relative,relative_close=relative,pre_read_fstat=relative,
               post_read_fstat=relative,permission=1+direct,direct_reader=direct,
               raw_type=direct,raw_reader=direct,raw_read=direct,raw_fstat=direct)
    for key,expected in check.items():
        if tally.get(key,0)!=expected:
            raise RuntimeError(f"{variant}: expected {expected} {key} measurement points, saw {tally.get(key,0)}")
    add(Path("privatefile/zz_audit_io.go"),(D/"io_counter.gotxt").read_text())
    # Polling uses the in-memory adapter declared by the main HTTP workload.
    for test in sorted(set(tests) | ({"HTTP"} if "Polling" in tests else set())):
        pkg=JOBS[test][0]
        probe=pkg+"_"+("body" if test=="HistoryBody" else test.lower())
        original=probes/(probe+".gotxt")
        if probe=="replenish_policy":
            sys.path.insert(0,str(probes))
            from probe_compat import policy_source
            body=policy_source(src, original)
        else:
            body=original.read_text()
        add(Path(pkg)/("zz_audit_"+probe+"_test.go"),body)
        add(Path(pkg)/"zz_audit_io_test.go",(D/"io_measure.gotxt").read_text().replace("package audit","package "+pkg,1))
    spec=build/"overlay.json"
    spec.write_text(json.dumps({"Replace":paths}))
    return spec, tally

def timing_overlay(src,build,probes):
    # Keep this deliberately separate from instrument(): no file-operation
    # counters or path classification are active in the timing binary.
    paths={}
    def add(path, text):
        virtual=src/"internal"/path
        file=build/"shadow"/path
        file.parent.mkdir(exist_ok=True,parents=True)
        file.write_text(text)
        paths[str(virtual)]=str(file)
    path=Path("privatefile/durable.go")
    body=(src/"internal"/path).read_text()
    names={
        "write":"writeDurable(ctx, path, data, platformDurableOps())",
        "ensure_chain":"ensureDurableParent(dir, ops.syncDir)",
        "ensure_parent":"EnsureParentDir(absolute)",
        "file_sync":"file.Sync()",
        "close_file":"file.Close()",
        "rename":"ops.replace(name, path)",
        "leaf_sync":"ops.syncDir(dir)",
        "ancestor":"syncDir(ancestors[i])",
    }
    for key,call in names.items():
        # The second ops.syncDir is the independent Remove implementation.
        if body.count(call)!=(2 if key=="leaf_sync" else 1):
            raise ValueError("missing durable stage "+key)
        name='fmt.Sprintf("ancestor.%02d",len(ancestors)-1-i)' if key=="ancestor" else '"'+key+'"'
        body=body.replace(call,'auditTimed('+name+',func()error{return '+call+'})',1)
    for key,kind,call in (("create_temp","*os.File",'CreateTemp(dir, ".private-*.tmp")'),("write_payload","int","file.Write(data)")):
        if body.count(call)!=1: raise ValueError("missing durable stage "+key)
        body=body.replace(call,'auditTimedValue("'+key+'",func()('+kind+',error){return '+call+'})')
    add(path,body)
    path=Path("privatefile/durable_unix.go")
    unix=(src/"internal"/path).read_text()
    if unix.count("return dir.Sync()")!=1: raise ValueError("unexpected directory sync")
    add(path,unix.replace("return dir.Sync()", 'return auditTimed("directory_sync_only",dir.Sync)'))
    add(Path("privatefile/zz_io_time.go"),(D/"io_timing.gotxt").read_text())
    harness=(D/"io_measure.gotxt").read_text().split("func auditMeasure(")[0]
    harness=harness.replace("package audit","package inventory",1).replace('"testing"', '"testing"\n "time"')
    add(Path("inventory/zz_io_test.go"),harness+(D/"io_stage_measure.gotxt").read_text())
    add(Path("inventory/zz_io_writes_test.go"),(probes/"inventory_write.gotxt").read_text())
    spec=build/"overlay.json"
    spec.write_text(json.dumps({"Replace":paths}))
    return spec,list(names)+["create_temp","write_payload","directory_sync_only"]

def run(a):
    os.umask(0o077)
    src, probes=a.src.resolve(),a.probes.resolve()
    if a.timings:
        a.tests="Write"
        a.cases=a.cases or "write.fresh,write.pause"
        if set(a.cases.split(","))-{"write.fresh","write.pause"}:
            raise SystemExit("timings accepts only write.fresh or write.pause")
    selected=a.tests.split(",")
    if not set(selected).issubset(JOBS) or not selected or len(set(selected)) != len(selected):
        raise SystemExit("unsupported test selection")
    if not 1<=a.samples<=100 or not 1<=a.writes<=2000 or not 100<=a.size<=1000000:
        raise SystemExit("invalid sample count, write batch or read scale")
    if "Lifecycle" in selected and (a.writes > 100 or a.writes*a.samples > 2000):
        raise SystemExit("lifecycle requires 1..100 rows, at most 2000 across samples")
    if "Polling" in selected and a.size > 100000:
        raise SystemExit("polling requires at most 100000 observations")
    if sys.platform not in ("darwin","linux"):
        raise SystemExit("the counters cover macOS and Linux only")
    if not a.overlay_check and (a.out.exists() or not a.out.parent.is_dir()):
        raise SystemExit("provide a new output file in an existing directory")
    env={k:v for k,v in os.environ.items() if not k.startswith(("SUB2API_", "TOSUB2_","AUDIT_"))}
    for key in ["GOCACHE","GOMODCACHE","GOPATH"]:
        env[key]=subprocess.check_output(["go","env",key],cwd=src,env=env,text=True).strip()
    rows=[]
    with tempfile.TemporaryDirectory(prefix="io-measure-") as temp:
        build=Path(temp).resolve()
        env.update(HOME=str(build),XDG_CACHE_HOME=str(build/"cache"),TMPDIR=str(build)+"/",
                   GOMAXPROCS="4",GOGC="100",TZ="UTC",GOFLAGS="-p=3",GOPROXY="off")
        spec,tally=timing_overlay(src,build,probes) if a.timings else overlay(src,build,probes,selected,a.variant)
        if a.overlay_check:
            print(json.dumps(tally,sort_keys=True))
            return
        compiled={}
        for test in selected:
            pkg,cases=JOBS[test]
            if a.cases:
                cases=",".join(c for c in (cases+","+OPTIONAL.get(test,"")).split(",") if c and c in a.cases.split(","))
            if not cases:
                continue
            n=a.writes if test in ("Write","Lifecycle") else a.size
            exe=build/(pkg+".test")
            if pkg not in compiled:
                subprocess.run(["go","test","-c","-overlay="+str(spec),"-o",str(exe),"./internal/"+pkg],cwd=src,env=env,check=True)
                compiled[pkg]=hashlib.sha256(exe.read_bytes()).hexdigest()
            # Match the main matrix's single temporary directory below TMPDIR.
            # The number of directory durability barriers depends on depth.
            with tempfile.TemporaryDirectory(prefix="run-",dir=build.parent) as home:
                local=dict(env,HOME=home,XDG_CACHE_HOME=home+"/cache",TMPDIR=home+"/",
                           AUDIT_SAMPLES=str(a.samples),AUDIT_CASES=cases,AUDIT_SIZE=str(n),
                           AUDIT_BATCH_READ="1" if a.variant=="after" else "0")
                p=subprocess.run([str(exe),"-test.v","-test.run=^TestAudit"+test+"$","-test.timeout=2h"],cwd=src/"internal"/pkg,
                                 env=local,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
                found=[]
                extra=[]
                for line in p.stdout.splitlines():
                    if line.startswith("AUDITHTTP "):
                        extra.append(json.loads(line[len("AUDITHTTP "):]))
                        continue
                    if not line.startswith("AUDITIO "):
                        print(line,file=sys.stderr)
                        continue
                    r=json.loads(line[len("AUDITIO "):])
                    r.update(variant=a.variant,test=test,binary_sha256=compiled[pkg],procs=4,platform=sys.platform)
                    if a.timings:
                        if r["mode"]!="durable-stage-timing": raise ValueError("wrong timing binary")
                        print(a.variant,r["case"],n,round(r["elapsed_ns"]/1e6,3),"ms",flush=True)
                        found.append(r["case"])
                        rows.append(r)
                        continue
                    r["counter_schema"]=2
                    r["counter_detail"]=2
                    total=r["total"]
                    # All timed workload commits here are successful. Keep
                    # cleanup-on-failure probes separate from the matrix.
                    expected_cleanup = tally["deferred_cleanup"]*total.get("renames",0)
                    if (total.get("temp_cleanup_attempts",0)!=expected_cleanup or
                        total.get("temp_cleanup_missing",0)!=expected_cleanup or total.get("temp_cleanup_errors",0)):
                        raise ValueError("unexpected temporary cleanup after successful commit in "+r["case"])
                    print(a.variant,r["case"],n," ".join(k+"="+str(total.get(k,0)) for k in
                          ("content_reads","read_bytes","file_writes","write_bytes","file_sync","dir_sync","temp_cleanup_attempts","lstat","fstat","permission_checks","pre_read_fstat","post_read_fstat","directory_open","openat","raw_read","raw_fstat","status_versions","bulk_calls","bulk_entries")),flush=True)
                    found.append(r["case"])
                    rows.append(r)
                for item in extra:
                    for row in rows:
                        if row["test"]==test and ("case" not in item or row["case"]==item["case"]):
                            row["http_traffic" if "case" in item else "http_workload_totals"]=item
                if p.returncode or sorted(found)!=sorted(cases.split(",")):
                    raise SystemExit("measurement failed or selected rows not all present")
        if not rows:
            raise SystemExit("no matching workload")
        if a.cases and sorted(a.cases.split(","))!=sorted(r["case"] for r in rows):
            raise SystemExit("unrecognized case or excluded test")
        with a.out.open("x") as out:
            for r in rows:
                out.write(json.dumps(r,sort_keys=True,separators=(",",":"))+"\n")

if __name__=="__main__":
    p=argparse.ArgumentParser()
    p.add_argument("--src",type=Path,required=True)
    p.add_argument("--variant",choices=["before","after"],required=True)
    p.add_argument("--out",type=Path,required=True,help="new JSONL output file")
    p.add_argument("--probes",type=Path,default=PROBES)
    p.add_argument("--size",type=int,default=100)
    p.add_argument("--writes",type=int,default=3)
    p.add_argument("--samples",type=int,default=1)
    p.add_argument("--tests",default="Write,Read,History,HTTP",help="comma-separated tests, optional HistoryBody, Recent, Policy, Lifecycle and Polling")
    p.add_argument("--cases",help="comma-separated subset of defined metrics")
    p.add_argument("--timings",action="store_true",help="isolated timing mode for write.fresh and write.pause only")
    p.add_argument("--overlay-check",action="store_true",help="verify injection points without compiling")
    run(p.parse_args())
