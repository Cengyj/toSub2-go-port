#!/usr/bin/env python3
"""Time independent 10-second reads on the synthetic service. No remote adapters are invoked."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

HERE=Path(__file__).resolve().parent
PATCHES=('stock.patch','history.patch')
RELS=('inventory/scan_darwin.go','replenish/run_index.go','replenish/run_groups.go','replenish/run_version_darwin.go')
STAGES=['stock','history','stock-repeat','history-repeat']

def once(src,a,b):
    if src.count(a)!=1: raise ValueError('changed source marker '+a)
    return src.replace(a,b)

def build(src, probes, tag, d, env):
    d.mkdir()
    for rel in RELS:
        target=d/'internal'/rel
        target.parent.mkdir(parents=True,exist_ok=True)
        shutil.copyfile(src/'internal'/rel,target)
    if tag=='B':
        sandbox=dict(PATH=os.environ['PATH'],HOME=str(d),GIT_CONFIG_NOSYSTEM='1',GIT_CEILING_DIRECTORIES=str(d.parent))
        for patch in PATCHES:
            for opts in (['--check'],[],['-R','--check']):
                subprocess.run(['git','apply','--no-index','--whitespace=error',*opts,str(HERE/patch)],cwd=d,env=sandbox,check=True)
        for rel,mark in [('inventory/cold_assist_darwin.go','a.saved, a.err = readVerifiedRecord'),
                         ('replenish/run_version_darwin.go','next.v, next.err = read(')]:
            path=d/'internal'/rel
            path.write_text(once(path.read_text(),mark,'privatefile.AuditExtraReads.Add(1)\n\t\t\t'+mark))
    read=src/'internal/privatefile/read_darwin.go'
    text=once(read.read_text(),'"syscall"','"syscall"\n    "sync/atomic"')
    text=once(text,'return v, nil','AuditColdCount.Add(1)\n\tAuditColdBytes.Add(uint64(v.Size))\n\treturn v, nil')
    text+='\nvar AuditColdCount, AuditColdBytes, AuditExtraReads atomic.Uint64\n'
    dest=d/'internal/privatefile'/read.name
    dest.parent.mkdir()
    dest.write_text(text)
    orig=(probes/'console_http.gotxt').read_text()
    orig=once(orig,'func TestAuditHTTP(','func TestAuditIsolatedCold(')
    orig=once(orig,'"path/filepath"','"path/filepath"\n    "runtime"\n    "tosub2-go-port/internal/privatefile"')
    mark='server := httptest.NewServer(s.Handler())'
    orig=once(orig,mark,(HERE/'isolated.gotxt').read_text()+mark)
    shared=once((probes/'shared.gotxt').read_text(),'package audit','package console')
    for k,t in [('stage',orig),('shared',shared)]:
        rel='internal/console/zz_separate_'+k+'_test.go'
        if (src/rel).exists(): raise FileExistsError(rel)
        (d/rel).parent.mkdir(exist_ok=True)
        (d/rel).write_text(t)
    mapping={str(src/name.relative_to(d)):str(name) for name in (d/'internal').rglob('*.go')}
    overlay=d/'overlay.json'
    overlay.write_text(json.dumps({'Replace':mapping}))
    binary=d/'check.test'
    subprocess.run(['go','test','-mod=readonly','-overlay='+str(overlay),'-c','-o',str(binary),'./internal/console'],
                   env=env,cwd=src,check=True)
    return binary,hashlib.sha256(binary.read_bytes()).hexdigest()

def run(a):
    os.umask(0o077)
    src=a.src.resolve()
    probes=a.probes.resolve()
    sys.path.insert(0,str(probes))
    from soak import footprint
    out=a.out.resolve()
    if src==out or src in out.parents: raise ValueError('output must be outside the source tree')
    out.parent.mkdir(parents=True,exist_ok=True)
    env={k:v for k,v in os.environ.items() if not k.startswith(('TOSUB2_','AUDIT_','SOAK_'))}
    for key in ('GOPATH','GOMODCACHE','GOCACHE'):
        env[key]=subprocess.check_output(['go','env',key],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory(dir=out.parent) as name, out.open('x') as sink:
        env.update(TMPDIR=name+'/',HOME=name,XDG_CACHE_HOME=name+'/cache',GOFLAGS='-p=2',TZ='UTC',GOGC='100',
                   GOMAXPROCS='3',GOPROXY='off',GOWORK='off',AUDIT_SIZE=str(a.size),AUDIT_SAMPLES='1',
                   AUDIT_IPC='1',AUDIT_CASES='http.workflow')
        builds={k:build(src,probes,k,Path(name)/k,env) for k in ('A','B')}
        for i,label in enumerate(a.order,1):
            exe,digest=builds[label]
            rec={'size':a.size,'turn':i,'variant':label,'binary_sha256':digest,'started':time.time(),
                 'load':list(os.getloadavg()),'reads':[]}
            points={}
            cmd=[str(exe),'-test.v','-test.timeout=45m','-test.run=^TestAuditIsolatedCold$']
            with subprocess.Popen(cmd,cwd=src/'internal/console',env=env,stdin=subprocess.PIPE,
                                  stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,bufsize=1) as proc:
                try:
                    for line in proc.stdout:
                        if line.startswith("AUDITPOINT "):
                            _,stage,begin=line.split()
                            key='begin' if begin=='true' else 'end'
                            if key in points or stage!=STAGES[len(rec['reads'])]: raise ValueError('invalid stage')
                            points[key]=footprint(proc.pid)
                            proc.stdin.write('!')
                            proc.stdin.flush()
                        elif line.startswith('SEGMENT '):
                            r=json.loads(line[8:])
                            if not {'begin','end'}==set(points) or r['stage']!=STAGES[len(rec['reads'])]:
                                raise ValueError('unpaired stage')
                            r.update(points)
                            points.clear()
                            rec['reads'].append(r)
                            print(i,label,r['stage'],r['outcome'],round(r['elapsed_ns']/1e6,2),r['direct_ok'],r['helper_attempts'],flush=True)
                        elif not line.startswith(('=== RUN','--- PASS','PASS')):
                            print(line.rstrip(),flush=True)
                except BaseException:
                    proc.kill()
                    raise
                if proc.wait()!=0 or len(rec['reads'])!=4:
                    raise RuntimeError('incomplete service test')
            rec['ended']=time.time()
            sink.write(json.dumps(rec,separators=(',',':'))+'\n')
            sink.flush()

if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for k in ('src','probes','out'):p.add_argument('--'+k,type=Path,required=True)
    p.add_argument('--size',type=int,choices=[100,1000,10000,100000],required=True)
    p.add_argument('--order',choices=['AB','BA','ABBA','BAAB'],default='ABBA')
    if sys.platform!='darwin':p.error('macOS only')
    run(p.parse_args())
