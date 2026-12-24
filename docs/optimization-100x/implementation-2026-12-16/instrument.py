"""Disposable Go test overlays for stage, resource and fallback diagnostics."""
from pathlib import Path
import runpy

HERE = Path(__file__).resolve().parent
PREV = HERE.parent / "round-2026-12-15"

def once(text, old, new):
    if text.count(old) != 1:
        raise SystemExit("update overlay for "+old)
    return text.replace(old,new)

def stages(tree):
    prior = runpy.run_path(str(PREV/"stages.py"))
    jobs, store = tree/"internal/jobs", tree/"internal/store"
    step = prior["stage"]
    meta = (jobs/"metadata.go").read_text()
    projection = (jobs/"metadata_projection.go").read_text()
    disk = (store/"store.go").read_text()
    meta = step(meta,"projection","projection := m.metadataProjection.begin","projection.previous = nil","store.")
    expr = "sameMetadataSource(prior.source, source)" if "sameMetadataSource(" in projection else "reflect.DeepEqual(prior.source, &source)"
    if "c.sameSource(" in projection:
        expr = "c.sameSource(prior.source, source)"
    projection = once(projection,expr,'func()bool{defer store.TraceStage("compare")();return '+expr+'}()')
    expr = "snapshot := cloneJob(&source)"
    projection = step(projection,"copy",expr,expr,"store.")
    expr = "data, err := encodeMetadata(rows, trash, time.Now().UTC(), MetadataJSONLimit)"
    meta = step(meta,"json",expr,expr,"store.")
    for name,expr in (("write","n, err := write(tmp, data)"),("sync","err = tmp.Sync()")):
        disk = step(disk,name,expr,expr)
    for name,expr in (("rename","os.Rename(tmpName, target)"),("directory","syncDir(s.Root)")):
        disk=once(disk,expr,'func() error {defer TraceStage("'+name+'")();return '+expr+'}()')
    return {jobs/"metadata.go":meta, jobs/"metadata_projection.go":projection, store/"store.go":disk,
            store/"trace_stages.go":prior["TRACE"], jobs/"synthetic_commit_stages_test.go":(HERE/"stages.gotxt").read_text(),
            jobs/"save_round_test.go":(HERE/"samples.gotxt").read_text().replace("PACKAGE","jobs")}

def navigation(tree, label):
    # This is a different endpoint and a different shape in the candidate.
    # Inspect it separately, never label it as the regular compact request.
    path = tree/"internal/console/account_wire_benchmark_test.go"
    text = path.read_text()
    if label=="new":
        item = '{"summary", "GET", "/api/account-summary", ""},'
        text = once(text,'{"history", "GET", historyReadPath, ""},',item)
        text = once(text,'if tc.name == "history" {','''if tc.name == "summary" {
                        if string(first)!="{\\"total\\":1000}\\n" {b.Fatal("wrong summary")}
                    } else if tc.name == "history" {''')
    return {path:text}

def resources(pkg, tree, existing):
    package=tree/"internal"/pkg
    result={package/"measure_resources_test.go":(HERE/"metrics.gotxt").read_text().replace("PACKAGE",pkg)}
    files={"replenish":["run_history_benchmark","run_paths_benchmark","run_capacity_benchmark"],
           "console":["run_history_http","account_wire_benchmark"],
           "jobs":["scale_benchmark","lifecycle_scale_benchmark"],"inventory":["list_scale"]}
    owner={"replenish":"s","jobs":"m","inventory":"r","console":"s"}[pkg]
    for name in files[pkg]:
        path=package/(name+"_test.go")
        content=Path(existing.get(str(path), path)).read_text()
        marker="b.ReportAllocs()"
        offset=content.index("func BenchmarkMetadataCommitLockWait") if name=="lifecycle_scale_benchmark" else 0
        tail=content[offset:]
        assert marker in tail
        result[path]=content[:offset]+tail.replace(marker, marker+"\n defer sampleResources(b, "+owner+")()")
    return result

def apply(mode, pkg, tree, label, work, existing):
    additions={}
    if mode=="cycles" and pkg=="jobs":
        fixture=tree/"internal/jobs/scale_benchmark_test.go"
        additions[fixture]=once(fixture.read_text(),"func scaleFixture(b *testing.B,","func scaleFixture(b testing.TB,")
        cycle=(HERE/"account-cycle.gotxt").read_text()
        count="m.PublicAccountsFiltered(nil).Total" if label=="old" else "m.PublicAccountSummary().Total"
        check='if m.metadataProjection.current!=nil {t.Fatal("cache retained after close")}' if label=="new" else ""
        additions[fixture.with_name("account_cycle_test.go")]=once(once(cycle,"NAV_COUNT",count),"ASSERT_CLOSED",check)
    if mode=="interior":
        additions[tree/"internal/replenish/run_interior_test.go"]=(HERE/"interior.gotxt").read_text()
    if mode=="transition":
        additions[tree/"internal/replenish/run_transition_test.go"]=(HERE/"transition.gotxt").read_text()
    if mode=="dense":
        path=tree/"internal/replenish/synthetic_dense_test.go"
        additions[path]=(HERE/"dense.gotxt").read_text()
    if mode=="walk":
        path=tree/"internal/replenish/synthetic_history_stages_test.go"
        additions[path]=(HERE/"walk.gotxt").read_text()
    if mode=="stages":
        additions.update(stages(tree))
    if mode=="fallback":
        additions.update(runpy.run_path(str(HERE/"access.py"))["fallback"](tree))
    if mode in ("navigation","resources") and pkg=="console":
        additions.update(navigation(tree,label))
    if mode=="resources":
        temp={}
        for path,text in additions.items():
            file=work/(label+"_temp_"+path.name)
            file.write_text(text)
            temp[str(path)] = str(file)
        additions.update(resources(pkg,tree,{**existing,**temp}))
    for path,text in additions.items():
        target=work/(label+"_"+pkg+"_"+path.name)
        target.write_text(text)
        existing[str(path)]=str(target)

def save_samples(pkg,tree,label,work,existing):
    # All anchors are outside the benchmark timer. The paired builds have
    # the same fixtures and numerical capture code. No production overlays.
    files={
        "replenish":[("run_history_benchmark","slices.Sort(samples)",'""',"samples"),
                     ("run_paths_benchmark","slices.Sort(samples)","prefix","samples")],
        "jobs":[("scale_benchmark","sort.Slice(samples,", '""',"samples"),
                ("lifecycle_scale_benchmark","sort.Slice(values,",'name+"-"',"values")],
        "inventory":[("list_scale","slices.Sort(values)",'""',"values")],
        "console":[("account_wire_benchmark","slices.Sort(samples)",'""',"samples"),
                   ("run_history_http","slices.Sort(samples)",'""',"samples")],
    }
    directory=tree/"internal"/pkg
    def overlay(path, content):
        file=work/(label+"_"+pkg+"_raw_"+path.name)
        file.write_text(content)
        existing[str(path)]=str(file)
    for name,mark,prefix,variable in files[pkg]:
        path=directory/(name+"_test.go")
        source=Path(existing.get(str(path),path)).read_text()
        overlay(path, once(source,mark, f"saveRoundSamples(b,{prefix},{variable})\n"+mark))
    overlay(directory/"save_round_test.go", (HERE/"samples.gotxt").read_text().replace("PACKAGE",pkg))


def trial_base(pkg, root, lab):
    """Materialize the pre-compression order in a scratch Go overlay only."""
    from hashlib import sha256
    import json
    from zipfile import ZipFile

    if pkg != "replenish":
        return {}
    meta = json.loads((HERE/"revisions.json").read_text())
    archive = HERE/"preimages.zip"
    if sha256(archive.read_bytes()).hexdigest() != meta["archive_sha256"]:
        raise SystemExit("prototype preimages do not match the revision log")
    result = {}
    with ZipFile(archive) as z:
        for part in reversed(meta["parts"]):
            if part["name"] not in ("order-storage", "interior-promotion", "stream", "burst"):
                continue
            for name, (before, after) in part["files"].items():
                rel = Path(name)
                assert rel.parent == Path("internal/replenish") and rel.suffix == ".go"
                key = str(root/rel)
                if after:
                    active = Path(result.get(key, key))
                    assert sha256(active.read_bytes()).hexdigest() == after[0], name
                if before is None:
                    result[key] = ""
                    continue
                data = z.read(before[0])
                assert sha256(data).hexdigest() == before[0]
                path = lab/part["name"]/rel
                path.parent.mkdir(parents=True, exist_ok=True)
                with path.open("xb") as f:
                    f.write(data)
                result[key] = str(path)
    return result


def prototype(mode, pkg, root, lab, base):
    """Patch a private copy of the relevant files, never the working tree."""
    import subprocess

    patch = HERE/"trials"/(mode+".diff")
    overlay = {}
    work = lab/"candidate"
    work.mkdir()
    for line in patch.read_text().splitlines():
        if not line.startswith("--- a/"):
            continue
        name = Path(line.removeprefix("--- a/"))
        assert name.parent == Path("internal")/pkg and name.suffix == ".go"
        source = str(root/name)
        copy = work/name
        copy.parent.mkdir(parents=True, exist_ok=True)
        with copy.open("xb") as f:
            f.write(Path(base.get(source, source)).read_bytes())
        overlay[source] = str(copy)
    for line in patch.read_text().splitlines():
        if not line.startswith("+++ b/"):
            continue
        name = Path(line.removeprefix("+++ b/"))
        assert name.parent == Path("internal")/pkg and name.suffix == ".go"
        path = root/name
        if str(path) not in overlay:
            assert base.get(str(path)) == "" or not path.exists()
            (work/name).parent.mkdir(parents=True, exist_ok=True)
            overlay[str(path)] = str(work/name)
    subprocess.run(["patch", "-p1", "-t", "-F", "0", "-i", str(patch)],
                   check=True, cwd=work, stdout=subprocess.DEVNULL)
    return overlay
