"""Darwin fixture isolating directory resolution. Uses a temporary Go overlay."""
from pathlib import Path
import argparse, hashlib, json, os, subprocess, sys, tempfile, time
HERE=Path(__file__).resolve().parent
def one(s,a,b):
    if s.count(a)!=1:raise ValueError(a)
    return s.replace(a,b)
def make(src,probes,d):
    root=src/'internal/accountlock'
    text=(root/'directory_identity.go').read_text()
    text=text[text.index('func DirectoryIdentity('):].replace('existingDirectoryIdentity','existingDirectoryLstat')
    text=one(text,'func DirectoryIdentity(', 'func directoryIdentityLstat(')
    text=one(text,'candidate, err := entry.Info()\n\t\tif err != nil || !os.SameFile(info, candidate) {','if !sameByLstat(parentPath,entry,info) {')
    original=(HERE/'lookup.gotxt').read_text()
    trial=one(original,'import (','import (\n "crypto/sha256"\n "errors"')+'\n'+text
    shared=one((probes/'shared.gotxt').read_text(),'package audit','package accountlock')
    repl={}
    for k,s in [('fixture',trial),('shared',shared)]:
        absname=root/('zz_directory_trial_'+k+'_test.go')
        if absname.exists():raise FileExistsError(absname)
        file=d/(k+'.gotxt');file.write_text(s)
        repl[str(absname)]=str(file)
    path=d/'spec.json';path.write_text(json.dumps({'Replace':repl}))
    return path
def run(a):
    os.umask(0o077)
    src=a.src.resolve(strict=True); probes=a.probes.resolve(strict=True)
    if a.out.resolve().is_relative_to(src):raise ValueError('external output directory required')
    if sys.platform!='darwin':raise ValueError('Darwin only')
    a.out.mkdir(mode=0o700,exist_ok=False)
    env={k:v for k,v in os.environ.items() if not k.startswith(('AUDIT_','SUB2API_','TOSUB2_','SOAK_'))}
    for k in ['GOCACHE','GOPATH','GOMODCACHE']:
        env[k]=subprocess.check_output(['go','env',k],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory() as folder:
        d=Path(folder).resolve()
        env.update(HOME=str(d),TMPDIR=folder+'/',XDG_CACHE_HOME=folder+'/cache',TZ='UTC',GOMAXPROCS='4',GOFLAGS='-p=3',GOGC='100',
            GOWORK='off',GOPROXY='off',AUDIT_ISOLATED_DIRECTORY='1',AUDIT_CASES='directory.*')
        spec=make(src,probes,d)
        binary=d/'directory.test'
        subprocess.run(['go','test','-c','-mod=readonly','-overlay='+str(spec),'-o',str(binary),'./internal/accountlock'],cwd=src,env=env,check=True)
        digest=hashlib.sha256(binary.read_bytes()).hexdigest()
        def invoke(test):
            p=subprocess.run([str(binary),'-test.run=^TestDirectoryTrial'+test+'$','-test.timeout=10m','-test.v'],env=env,cwd=src/'internal/accountlock',text=True,capture_output=True)
            if p.returncode or '--- PASS: TestDirectoryTrial'+test not in p.stdout:raise ValueError((p.stdout+p.stderr)[-1500:])
            return p.stdout
        (a.out/'check.log').write_text(invoke('Alias'))
        with (a.out/'raw.jsonl').open('x') as f:
            for size,count in [(1,30),(100,30),(1000,30),(10000,12)]:
                env.update(AUDIT_SIZE=str(size),AUDIT_SAMPLES=str(count))
                start=time.time()
                data=invoke('')
                rows=[json.loads(i[6:]) for i in data.splitlines() if i.startswith('AUDIT ')]
                if len(rows)!=16 or any(r['size']!=size or len(r['ns'])!=count for r in rows):raise ValueError('incomplete fixture')
                for r in rows:
                    r.update(started=start,binary_sha256=digest)
                    print(json.dumps(r,separators=(',',':')),file=f,flush=True)
                print(size,count,'ok',flush=True)
if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for k in ('src','probes','out'):p.add_argument('--'+k,type=Path,required=True)
    run(p.parse_args())
