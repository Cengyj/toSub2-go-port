"""Create isolated instrumented Go overlays without touching the input tree."""
import argparse
import json
import shutil
import subprocess
from pathlib import Path

HERE = Path(__file__).resolve().parent
PKG = Path("internal/replenish")


def replace(text, old, new):
    if text.count(old) != 1:
        raise ValueError("Unexpected source around " + old)
    return text.replace(old, new)


def prepare(src, out, variant):
    root = out / variant
    pkg = root / PKG
    pkg.mkdir(parents=True)
    steps = [(HERE.parent / "history-spans/sparse.patch", {"run_append.go", "run_order.go", "run_ranges.go", "run_ranges_test.go"})]
    if variant == "spans":
        steps.append((HERE.parent / "history-full-spans/full-spans.patch", {"run_ranges.go"}))
    elif variant == "single":
        steps.append((HERE.parent / "history-single-spans/single-spans.patch", {"run_order.go", "run_ranges.go", "run_merge.go"}))
    for patch, names in steps:
        lines = patch.read_text().splitlines()
        for token, prefix in [("--- ", "a/"), ("+++ ", "b/")]:
            if {x[4:].split()[0] for x in lines if x.startswith(token)} != {prefix+str(PKG/name) for name in names}:
                raise ValueError("Unexpected files in "+str(patch))
        for name in names:
            if not (pkg/name).exists():
                shutil.copyfile(src/PKG/name, pkg/name)
        subprocess.run(["git", "apply", "--no-index", "--whitespace=error-all", str(patch)], cwd=root, check=True)
    storage = (src/PKG/"storage.go").read_text()
    ret = "\treturn data, info, nil\n}\n\nfunc decodeJournal("
    storage = replace(storage, ret, '\tif pairReads != nil {\n\t\tpairReads[target+"/"+id]++\n\t}\n'+ret)
    (pkg/"storage.go").write_text(storage+'\nvar pairReads map[string]int\n')
    test = (HERE/"run_span_pair_test.gotxt").read_text()
    marker = "\t\t\tkeys, err := globalRunPage"
    test = replace(test, marker, "\t\t\tpairReads = make(map[string]int)\n"+marker)
    marker = "\t\t\tgot, total, err := s.loadRunPage"
    test = replace(test, marker, (HERE/"checks.gotxt").read_text()+marker)
    marker = "\t\t\tfor j, row := range got {"
    test = replace(test, marker, '''			if len(pairReads) != len(got) {
				t.Fatal("wrong final page body count", len(pairReads), len(got))
			}
			for _, row := range got {
				if pairReads[row.Target+"/"+row.OperationID] != 1 {
					t.Fatal("duplicated page body")
				}
			}
			t.Logf("BODIES count=%d", len(got))
			pairReads = nil
'''+marker)
    if (src/PKG/"run_span_pair_test.go").exists():
        raise ValueError("test collision")
    (pkg/"run_span_pair_test.go").write_text(test)
    mapping = {str(src/PKG/p.name):str(p) for p in pkg.iterdir()}
    spec = root / "overlay.json"
    spec.write_text(json.dumps({"Replace": mapping}, indent=2)+"\n")
    print(spec)


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("source", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("variant", choices=["sparse", "spans", "single"], nargs="+")
    args = parser.parse_args()
    for variant in args.variant:
        prepare(args.source.resolve(), args.output.resolve(), variant)
