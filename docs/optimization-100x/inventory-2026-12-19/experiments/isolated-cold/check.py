"""Exercise local adaptive-candidate admission, read order and error handling, without altering any source file."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
from run import HERE, RELS, PATCHES

TESTS=['TestColdWalkAdmission','TestColdWalkReturnsOwnership','TestRunHistoryColdOverlapEquivalence',
       'TestRunHistoryColdOverlapFailureAndAdmission','TestRunHistoryColdOverlapSizeGate']

def test(a):
    os.umask(0o077)
    src=a.src.resolve()
    with tempfile.TemporaryDirectory() as temp:
        work=Path(temp)
        for rel in RELS:
            out=work/'internal'/rel
            out.parent.mkdir(parents=True,exist_ok=True)
            shutil.copyfile(src/'internal'/rel,out)
        env=dict(PATH=os.environ['PATH'],HOME=temp,GIT_CONFIG_NOSYSTEM='1',GIT_CEILING_DIRECTORIES=str(work.parent))
        for patch in PATCHES+('stock-tests.patch','history-tests.patch'):
            for opt in (['--check'],[],['--reverse','--check']):
                subprocess.run(['git','apply','--no-index','--whitespace=error',*opt,str(HERE/patch)],env=env,cwd=work,check=True)
        mapping={str(src/path.relative_to(work)):str(path) for path in work.rglob('*.go')}
        if len(mapping)!=7: raise ValueError('patch enumeration')
        for name in mapping:
            if name.endswith('_test.go') and Path(name).exists(): raise FileExistsError(name)
        patch=work/'overlay.json'
        patch.write_text(json.dumps(dict(Replace=mapping)))
        print('Seven overlay targets verified',flush=True)
        if a.apply_only:return
        env={k:v for k,v in os.environ.items() if not k.startswith(('TOSUB2_','AUDIT_','SOAK_'))}
        for k in ('GOPATH','GOCACHE','GOMODCACHE'):
            env[k]=subprocess.check_output(['go','env',k],env=env,cwd=src,text=True).strip()
        env.update(HOME=temp,TMPDIR=temp+'/',XDG_CACHE_HOME=temp+'/cache',TZ='UTC',GOPROXY='off',GOWORK='off',GOFLAGS='-p=2',GOMAXPROCS='3')
        pattern='^('+'|'.join(TESTS)+')$'
        cmd=['go','test','-mod=readonly','-race','-count=3','-timeout=10m','-v','-overlay='+str(patch),'-run='+pattern,'./internal/inventory','./internal/replenish']
        result=subprocess.run(cmd,env=env,cwd=src,text=True,capture_output=True)
        print(result.stdout,result.stderr)
        if result.returncode or any(result.stdout.count('--- PASS: '+name+' (')!=3 for name in TESTS) or '--- SKIP' in result.stdout:
            raise RuntimeError('candidate regression check failed or incomplete')
if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--src',type=Path,required=True)
    p.add_argument('--apply-only',action='store_true')
    test(p.parse_args())
