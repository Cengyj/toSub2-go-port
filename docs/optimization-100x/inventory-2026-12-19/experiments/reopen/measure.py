"""Alternating fresh-binary soak runs, with 25 local restarts per process."""
from pathlib import Path
import argparse, json, os, subprocess, sys

def order():
    for pair in range(1,7):
        for v in (('before','after') if pair % 2 else ('after','before')):
            yield f'{pair:02}-{v}', v

def run(a):
    os.umask(0o077)
    out=a.out.resolve()
    if any(x.resolve() == out or x.resolve() in out.parents for x in (a.before,a.after)):
        raise ValueError('use a separate output directory')
    out.mkdir(mode=0o700,parents=True,exist_ok=False)
    for k,side in order():
        raw=out/(k+'.jsonl')
        print(k,flush=True)
        subprocess.run([sys.executable,'-B',str(a.probes.resolve()/'soak.py'),'--src',str(getattr(a,side).resolve()),
            '--variant',k,'--size','1000','--blocks','1','--cycles','40','--restarts','25','--stops','1','--output',str(raw)],check=True)

if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    for name in ['probes','before','after','out']:parser.add_argument('--'+name,required=True,type=Path)
    run(parser.parse_args())
