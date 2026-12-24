"""Independent edge retest with the binaries already checked by compare.py."""
import argparse,hashlib,json,os,subprocess,sys
from pathlib import Path
from contextlib import nullcontext
import fcntl

def require(ok,reason):
    if not ok: raise ValueError(reason)

def main():
    parser=argparse.ArgumentParser(description=__doc__)
    for name in ('src','probes','build','out'):
        parser.add_argument('--'+name,type=Path,required=True)
    parser.add_argument('--lock',type=Path)
    parser.add_argument('--variant',choices=['extra','sparse'],required=True)
    args=parser.parse_args()
    src,p,bins,out=[path.resolve() for path in (args.src,args.probes,args.build,args.out)]
    os.umask(0o077)
    out.mkdir()
    manifest=json.loads((bins/'manifest.json').read_text())
    env=dict(os.environ,TOSUB2_AUDIT_HISTORY_SPLIT='0',GOWORK='off',GOPROXY='off')
    for turn in range(1,5):
        with args.lock.open('a') if args.lock else nullcontext() as fp:
            if fp: fcntl.flock(fp.fileno(),fcntl.LOCK_EX)
            for name in (['base',args.variant] if turn in (1,4) else [args.variant,'base']):
                build=bins/name
                digest=hashlib.sha256((build/'replenish.test').read_bytes()).hexdigest()
                require(digest==manifest[name]['binary_sha256'],'program changed')
                print(turn,name,digest,flush=True)
                subprocess.run([sys.executable,'-B',str(p/'measure.py'),'--src',str(src),'--build',str(build),'--test','History','--size','200000','--samples','10','--variant',name,'--round',str(turn),'--cases','history.first,history.last','--output',str(out/'results.jsonl')],env=env,cwd=src,check=True)

if __name__=='__main__':main()
