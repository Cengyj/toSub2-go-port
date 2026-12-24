#!/usr/bin/env python3
"""Restore this round's exact preimages. No git, clean, staging, or runtime-directory access."""
import argparse
from hashlib import sha256
import json
import os
from pathlib import Path, PurePosixPath
import stat
import tempfile
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent


def digest(data):
    return sha256(data).hexdigest()


def checked(root, name):
    rel = PurePosixPath(name)
    if rel.is_absolute() or ".." in rel.parts or not rel.parts or rel.parts[0] in (".git", ".local-run") or "\\" in name:
        raise SystemExit("refusing invalid source path")
    path = root.joinpath(*rel.parts)
    if path.resolve() != path or path.is_symlink():
        raise SystemExit("refusing symlink: " + name)
    return path


def read(path):
    try:
        mode = path.lstat().st_mode
    except FileNotFoundError:
        return None, None
    if not stat.S_ISREG(mode):
        raise SystemExit("not a regular source file: "+path.name)
    data = path.read_bytes()
    return [digest(data),stat.S_IMODE(mode)],data


def blob(z, item):
    if not item:
        return None
    data = z.read(item[0])
    if digest(data) != item[0]:
        raise SystemExit("damaged preimage archive")
    return data


def replace(path, expected, wanted, data):
    # Stage next to the original, recheck immediately before each change.
    tmp = None
    try:
        if wanted is not None:
            if digest(data)!=wanted[0]:
                raise RuntimeError("preimage hash mismatch")
            path.parent.mkdir(parents=True,exist_ok=True)
            with tempfile.NamedTemporaryFile(dir=path.parent,delete=False) as stream:
                tmp=Path(stream.name)
                stream.write(data)
                stream.flush()
                os.fchmod(stream.fileno(),wanted[1])
                os.fsync(stream.fileno())
        if read(path)[0] != expected:
            raise RuntimeError("file changed during rollback: "+path.name)
        if wanted is None:
            path.unlink()
        elif expected is None:
            os.link(tmp,path)  # refuse to overwrite a newly created file
        else:
            os.replace(tmp,path)
    finally:
        if tmp is not None:
            tmp.unlink(missing_ok=True)


def baseline(root, dest, config, z):
    # Read only the opening manifest. Never recursively copy a worktree.
    opening = config["opening"]
    archived = set(z.namelist())
    if dest.exists() or root in dest.parents:
        raise SystemExit("baseline must be a new directory outside the source tree")
    for name, expected in opening.items():
        if expected[0] not in archived and read(checked(root,name))[0]!=expected:
            raise SystemExit("opening content unavailable: "+name)
    dest.mkdir(mode=0o700,parents=True)
    for name, item in opening.items():
        data = blob(z,item) if item[0] in archived else read(checked(root,name))[1]
        if data is None or digest(data)!=item[0]:
            raise SystemExit("source changed during export: "+name)
        new = checked(dest,name)
        new.parent.mkdir(parents=True,exist_ok=True)
        with new.open("xb") as f:
            f.write(data)
            os.fchmod(f.fileno(),item[1])
    print("opening files verified and exported:",len(opening))


def plan(root, config, chosen):
    parts = config["parts"]
    all_names = {name for step in parts for name in step["files"]}
    # Each stage has one distinctive postimage not modified by later stages.
    active = set()
    for step in parts:
        key=step["anchor"]
        if read(checked(root,key))[0] == step["files"][key][1]:
            active.add(step["name"])
    for step in parts:
        if step["name"] in active-chosen and chosen.intersection(step["requires"]):
            raise SystemExit("first include dependent stage: "+step["name"])
    # Recheck the entire affected closure, including stages that appear
    # absent. A user may have edited or restored just the anchor. Do not
    # treat that as a complete rollback and leave a live consumer orphaned.
    affected = chosen.copy()
    for step in parts:  # topological order in the revision manifest
        if affected.intersection(step["requires"]):
            affected.add(step["name"])
    inspected={name for step in parts if step["name"] in affected for name in step["files"]}
    wanted_names={name for step in parts if step["name"] in chosen for name in step["files"]}
    before = {name:config["opening"].get(name) for name in all_names}
    after = before.copy()
    for step in parts:
        if step["name"] not in active:
            continue
        for name,(old,new) in step["files"].items():
            if name in inspected and before[name] != old:
                raise SystemExit("cannot establish stage order for "+name)
            before[name] = new
            if step["name"] not in chosen:
                after[name] = new
    changes = []
    for name in sorted(inspected):
        path=checked(root,name)
        current,body=read(path)
        if current!=before[name]:
            raise SystemExit("refusing to overwrite a later edit: "+name)
        if name in wanted_names and current!=after[name]:
            changes.append((path,current,after[name],body))
    # Restore assets before HTML, and remove obsolete assets last.
    return sorted(changes,key=lambda row:(row[2] is None,row[0].name=="index.html"))


def main():
    config=json.loads((HERE/"revisions.json").read_text())
    names=[part["name"] for part in config["parts"]]
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("groups",nargs="*",help="all or: "+", ".join(names))
    parser.add_argument("--root",type=Path,default=Path.cwd())
    parser.add_argument("--apply",action="store_true",help="default only checks and prints the plan")
    parser.add_argument("--baseline",type=Path,help="export opening sources in a new directory")
    args=parser.parse_args()
    root=args.root.resolve()
    if not (root/"go.mod").is_file():
        parser.error("run from the project root")
    if args.baseline and (args.apply or args.groups):
        parser.error("use --baseline separately")
    archive=HERE/"preimages.zip"
    if digest(archive.read_bytes())!=config["archive_sha256"]:
        raise SystemExit("unexpected preimage archive")
    with ZipFile(archive) as z:
        if args.baseline:
            baseline(root,args.baseline.resolve(),config,z)
            return
        chosen = set(names if args.groups==["all"] or not args.groups else args.groups)
        if chosen-set(names) or args.apply and not args.groups:
            parser.error("explicitly name the groups to apply, or use all")
        rows=plan(root,config,chosen)
        ready=[(path,old,new,data,blob(z,new)) for path,old,new,data in rows]
        for path,old,new,_,_ in ready:
            print(("remove" if new is None else "restore"), path.relative_to(root))
        if not args.apply:
            print("dry run only:",len(rows),"files")
            return
        done=[]
        try:
            for path,old,new,prior,data in ready:
                replace(path,old,new,data)
                done.append((path,new,old,prior))
            for path,expected,_,_ in done:
                if read(path)[0]!=expected:
                    raise RuntimeError("postimage verification failed")
        except BaseException:
            for record in reversed(done):
                replace(*record)
            raise
        print("reverted and verified:",len(done),"files")


if __name__=="__main__":
    main()
