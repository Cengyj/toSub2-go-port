"""Replay the complete single-target overflow fixture with 20 page triples per pair."""
import argparse
from pathlib import Path
from hashlib import sha256
import os
import shutil
import subprocess
import sys
import tempfile
from trial_single import replace

HERE = Path(__file__).resolve().parent


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--src", type=Path, help="measure on this reconstructed tree, otherwise replay")
    parser.add_argument("--sparse", type=Path, default=HERE.parent / "history-spans" / "sparse.patch")
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory() as td:
        folder = Path(td)
        entry = folder / "trial_single.py"
        shutil.copyfile(HERE / entry.name, entry)
        if sha256(entry.read_bytes()).hexdigest() != "4fb9692027450465981e5dffb99f3382084185477ce761c57ba99ec5f249eb5b":
            raise ValueError("unexpected driver")
        shutil.copyfile(HERE / "single-spans.patch", folder / "single-spans.patch")
        anchor = "        driver = work / 'run.py'"
        changes = '''
        replace(driver, '(MODES if turn==1 else MODES[:1])', 'MODES[:1]')
        replace(driver, 'VARIANTS if turn%2 else', 'VARIANTS if turn in (1,4) else')
        replace(driver, "['grown']*3", "['grown']*60")
        replace(work/'overflow.gotxt', 'pages("grown")', 'for range 20 { pages("grown") }')
'''
        replace(entry, anchor, anchor + changes)
        cmd = [sys.executable, "-B"] + ([] if __debug__ else ["-O"])
        cmd += [str(entry), "--full", str(HERE.parent / "history-full-spans"),
                "--common", str(HERE.parent / "history-overflow")]
        if args.src:
            cmd += ["--src", str(args.src), "--sparse", str(args.sparse), "--out", str(args.out),
                    "--append", "16", "--rounds", "4"]
        else:
            cmd += ["--replay", str(args.out)]
        subprocess.run(cmd, check=True)


if __name__ == "__main__":
    main()
