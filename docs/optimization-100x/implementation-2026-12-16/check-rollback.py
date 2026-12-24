#!/usr/bin/env python3
"""Exercise every inverse in a private copy. The source tree is read-only."""
from contextlib import redirect_stdout
from io import StringIO
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile

here=Path(__file__).resolve().parent
root=Path.cwd()
script=here/"rollback.py"
restore=runpy.run_path(str(script))
config=json.loads((here/"revisions.json").read_text())
names=[step["name"] for step in config["parts"]]
paths=sorted(set(name for step in config["parts"] for name in step["files"]))
assert "--files-only" in sys.argv or len(sys.argv)==1

def run(tree,args,expect=True):
    process=subprocess.run(args,cwd=tree,env=dict(os.environ,PWD=str(tree),GOPROXY="off",GOWORK="off",GOTELEMETRY="off"),
                           text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
    if (process.returncode==0)!=expect:
        print(process.stdout[-2000:])
        raise SystemExit("unexpected result in rollback test")
    return process.stdout

def snapshot(tree):
    return {n:restore["read"](tree/n)[0] for n in paths}

def verify(tree):
    visible={p.relative_to(tree).as_posix() for p in tree.rglob("*") if p.is_file()}
    assert visible==set(config["opening"]), len(visible)
    assert all(restore["read"](tree/n)[0]==item for n,item in config["opening"].items())
    print("opening files, modes and digests matched:",len(visible),flush=True)

def test_stage(tree,name):
    if name=="web":
        run(tree,["go","run","./cmd/build-web","-check"])
    output=run(tree,["go","test","-count=1","-json","-timeout=5m","-run",
         "^Test(RunHistory(PagesAndOwnership|Status|Combined|LargeHead|Fallback|TimeBlock|Burst|EdgeOrder|StreamOrder|OwnerWidths)|PublicAccounts(Summary|Scratch)|Metadata(Projection|Commit)|Shutdown|MaintenanceClose|ConsoleCancellation|ConsoleLifecycle|ConsoleComponent|ConsoleClose|ManualExpiry|TrashDurabilityUncertain|SyncOutputs)",
         "./internal/jobs","./internal/console","./internal/replenish","./internal/maintenance","./cmd/tosub2"])
    events=[json.loads(s) for s in output.splitlines() if s.startswith("{")]
    cases=[e for e in events if e.get("Test") and "/" not in e["Test"] and e["Action"] in ("pass","skip","fail")]
    assert cases and all(e["Action"]=="pass" for e in cases)
    return len(cases)


def exercise_failure(tree, original):
    # A process-killing signal is outside the guarantee. For recoverable
    # file errors, verify both directions of the undo log in a private copy.
    steps = restore["plan"](tree,config,set(names))
    first_delete = next(i for i,(_,_,wanted,_) in enumerate(steps) if wanted is None)
    assert 1 < first_delete < len(steps)-1
    namespace = restore["main"].__globals__
    real, args = namespace["replace"], sys.argv
    for stop in (1, first_delete+1):
        done = []
        def fail_once(*params):
            done.append(params[0])
            if len(done)==stop+1:
                raise OSError("synthetic rollback failure")
            real(*params)
        try:
            # No fallback to the working directory if the test root is wrong.
            assert tree.is_dir() and tree != root and root not in tree.parents
            sys.argv = [str(script), "--root", str(tree), "all", "--apply"]
            namespace["replace"] = fail_once
            with redirect_stdout(StringIO()):
                restore["main"]()
            raise AssertionError("expected write failure")
        except OSError as exc:
            assert str(exc)=="synthetic rollback failure"
        finally:
            namespace["replace"],sys.argv = real,args
        assert len(done)==2*stop+1 and snapshot(tree)==original
        print("recoverable write failure after",stop,"changes, verified undo in private copy")


def independent_sets():
    for name in names:
        # Undo only the selected component and its live consumers. Every
        # unselected component must survive with the original postimages.
        chosen = {name}
        for step in config["parts"]:
            if chosen.intersection(step["requires"]):
                chosen.add(step["name"])
        expected={n:config["opening"].get(n) for n in paths}
        for step in config["parts"]:
            if step["name"] not in chosen:
                for n,(prior,after) in step["files"].items():
                    assert expected[n]==prior, (name,step["name"],n)
                    expected[n]=after
        yield name, sorted(chosen), expected


with tempfile.TemporaryDirectory(prefix="verify-inverse-") as lab:
    lab=Path(lab).resolve()
    tree=lab/"source"
    cmd=[sys.executable,"-B",str(script)]
    run(root,cmd+["--baseline",str(tree)])
    verify(tree)
    def load():
        for name in paths:
            if (root/name).exists():
                (tree/name).parent.mkdir(parents=True,exist_ok=True)
                shutil.copy2(root/name,tree/name)
            else:
                (tree/name).unlink(missing_ok=True)
    load()
    run(tree,cmd+["all"])
    original=snapshot(tree)
    exercise_failure(tree,original)
    damaged = lab/"damaged"
    damaged.mkdir()
    for file in ("rollback.py", "revisions.json"):
        shutil.copy2(here/file,damaged/file)
    data=(here/"preimages.zip").read_bytes()
    (damaged/"preimages.zip").write_bytes(data[:-1]+bytes([data[-1]^1]))
    message=run(tree,[sys.executable,"-B",str(damaged/"rollback.py"),"all","--apply"],False)
    assert "unexpected preimage archive" in message and original==snapshot(tree)
    print("corrupt archive refused without writes")
    changed=tree/"web/src/hooks/serverState.js"
    changed.write_bytes(changed.read_bytes()+b"\n// independent user edit\n")
    conflict=snapshot(tree)
    assert "refusing" in run(tree,cmd+["all","--apply"],False)
    assert conflict==snapshot(tree)
    changed.unlink()
    changed.symlink_to(tree/"go.mod")
    assert "symlink" in run(tree,cmd+["all","--apply"],False)
    changed.unlink()
    shutil.copy2(root/changed.relative_to(tree),changed)
    assert "dependent" in run(tree,cmd+["summary","--apply"],False)
    assert original==snapshot(tree)
    # A missing or edited marker is not proof that the dependent stage
    # was reverted. Simulate a later edit and a partial manual undo.
    run(tree,cmd+[name for name in names if name not in ("web","summary")]+["--apply"])
    anchor=tree/"web/src/app.jsx"
    for data in (anchor.read_bytes()+b"\n// later edit\n", None):
        if data is not None:
            anchor.write_bytes(data)
        else:
            anchor.unlink()
        conflict=snapshot(tree)
        assert "refusing" in run(tree,cmd+["summary","--apply"],False)
        assert snapshot(tree)==conflict
        shutil.copy2(root/anchor.relative_to(tree),anchor)
    load()
    assert snapshot(tree)==original
    print("edit, symlink, dependency, edited and missing marker refusals passed without partial writes")
    run(tree,cmd+["all","--apply"])
    verify(tree)
    for name,chosen,expected in independent_sets():
        load()
        assert snapshot(tree)==original
        run(tree,cmd+chosen+["--apply"])
        assert snapshot(tree)==expected, name
        repeat=run(tree,cmd+chosen+["--apply"])
        assert "verified: 0 files" in repeat
        n = 0 if "--files-only" in sys.argv else test_stage(tree,name)
        print("independent",name,"with",len(chosen)-1,"consumers, selected top-level passes",n,flush=True)
    load()
    for name in reversed(names):
        run(tree,cmd+[name,"--apply"])
        repeat=run(tree,cmd+[name,"--apply"])
        assert "verified: 0 files" in repeat,(name,repeat)
        n = 0 if "--files-only" in sys.argv else test_stage(tree,name)
        print("stage",name,"idempotent, selected top-level passes",n,flush=True)
    verify(tree)
