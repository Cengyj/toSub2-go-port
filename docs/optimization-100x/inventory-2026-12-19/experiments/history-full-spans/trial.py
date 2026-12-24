"""Replay the overflow experiment with complete range boundaries. The source and old fixtures stay untouched."""
import argparse
import hashlib
from pathlib import Path
import os
import shutil
import subprocess
import sys
import tempfile

ROOT=Path(__file__).resolve().parent
SHARED={
    'run.py':'8e4e20bc123585b6b7b91db46e5806e1d785492621f38d55a9ebc3bbae7f95dc',
    'overflow.gotxt':'93e39c5aac92462834a1b3f1dc699b045f09bc06b9bf937f7fed602345c35e0e',
    'test_overflow_summary.py':'7637fcbede4a39e9e7f123f5870be6c8fa6c45efd6e016354888c5cb68601b5a',
}


def prepare(common,work):
    for name,digest in SHARED.items():
        src=common/name
        if hashlib.sha256(src.read_bytes()).hexdigest()!=digest:
            raise ValueError('unexpected shared fixture '+name)
        shutil.copyfile(src,work/name)
    subprocess.run(['patch','-s','-p1','-i',str(ROOT/'fixture.patch')],cwd=work,check=True)
    if {f.name for f in work.iterdir()}!=set(SHARED):
        raise ValueError('unexpected patch output')
    # Keep diagnostics outside the timed region, changing only how a
    # failed invariant is reported. Neither side admits fallback samples.
    path = work / 'overflow.gotxt'
    if hashlib.sha256(path.read_bytes()).hexdigest() != '0091858b5eee32a970fef14aae47df504ab591ee9107e9c4fe960214185fc615':
        raise ValueError('unexpected patched fixture')
    test = path.read_text()
    start = test.index('\t\tif idx == nil || !idx.valid(target)')
    end = test.index('\t\tif prev != nil &&', start)
    diag = '''		if idx == nil {
			seen, integral := 0, 0
			err := walkRunFiles(t.Context(), s.runDir(target), func(_ []byte, v runVersion) error {
				seen++
				if v.Changed.Nanosecond() == 0 {
					integral++
				}
				return nil
			})
			t.Fatalf("index not published at %s, reads=%d, rewalk=%d, integral=%d, err=%v, query=%s", stage, overflowOpens, seen, integral, err, elapsed)
		}
		if !idx.valid(target) {
			t.Fatalf("invalid index at %s, seal matches=%v", stage, idx.seal == idx.checksum(target))
		}
		if idx.large == nil || idx.large.byGroup == nil {
			t.Fatalf("expected group streams at %s, dense=%v", stage, idx.large == nil)
		}
		if n := historyFootprint(t, idx); n > 352<<10 {
			t.Fatalf("index over budget at %s: %d", stage, n)
		}
'''
    path.write_text(test[:start] + diag + test[end:])
    shutil.copyfile(ROOT/'full-spans.patch',work/'full-spans.patch')


def main():
    parser=argparse.ArgumentParser(description=__doc__,allow_abbrev=False,add_help=False)
    parser.add_argument('--common',type=Path,default=ROOT.parent/'history-overflow')
    parser.add_argument('--self-test',action='store_true')
    args,other=parser.parse_known_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory() as d:
        work=Path(d)
        prepare(args.common.resolve(strict=True),work)
        cmd=[sys.executable,'-B']+(['-O'] if not __debug__ else [])
        if args.self_test:
            if other:
                parser.error('--self-test does not take measurement arguments')
            subprocess.run(cmd+['-m','unittest','-v','test_overflow_summary.py'],cwd=work,check=True)
        else:
            subprocess.run(cmd+[str(work/'run.py')]+other,check=True)


if __name__=='__main__':
    main()
