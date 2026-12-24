#!/usr/bin/env python3
"""Serial, mirrored comparisons of one patch at a time on the warm service path."""
import argparse
import fcntl
import hashlib
import json
import os
import re
from pathlib import Path
import subprocess
import sys
import tempfile
import time
from variants import isolated_env, overlay

def build(a,folder,tag,env):
    work=folder/tag
    work.mkdir()
    files=overlay(a.src,tag,work,env)
    dst=a.src/'internal/replenish/zz_inventory_soak_audit_test.go'
    if dst.exists(): raise FileExistsError(dst)
    files[str(dst)]=str(a.probes/'soak.gotxt')
    meta=work/'overlay.json'
    meta.write_text(json.dumps({'Replace':files}))
    binary=work/'audit.test'
    subprocess.run(['go','test','-c','-mod=readonly','-overlay='+str(meta),'-o',str(binary),'./internal/replenish'],
                    cwd=a.src,env=env,check=True)
    return binary,hashlib.sha256(binary.read_bytes()).hexdigest()

def trial(a,bininfo,tag,env,meta):
    import soak,soak_summary
    binary,digest=bininfo
    size,cycles,blocks=a.size,a.cycles,a.blocks
    params=dict(variant=tag.replace('+','-'),size=size,blocks=blocks,cycles=cycles,restarts=1,stops=1,race=False,
                procs=4,gogc=100,binary_sha256=digest,load=os.getloadavg(),start=time.time())
    out=meta.with_suffix('.partial')
    with out.open('x') as sink,subprocess.Popen([str(binary),'-test.run=^TestInventoryAuditSoak$','-test.timeout=15m','-test.v'],
          cwd=a.src/'internal/replenish',env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True,bufsize=1) as proc:
        for line in proc.stdout:
            if not line.startswith('SOAK '):
                if not line.startswith(('=== RUN','--- PASS','PASS')): print(line.rstrip(),flush=True)
                continue
            row=json.loads(line[5:])
            row.update(params,process_sample_time=time.time(),**soak.footprint(proc.pid))
            sink.write(json.dumps(row,separators=(',',':'))+'\n')
            proc.stdin.write('!')
            proc.stdin.flush()
        if proc.wait(): raise RuntimeError('soak failed')
    stats,stages=soak_summary.summarize(out)
    out.rename(meta)
    row=next(x for x in stats if x['metric']=='five_reads')
    steady=next(x for x in stages if x['stage']=='steady')
    n=row['samples']
    print(meta.name,round(row['work_ns']/n/1e3,1),'us',round(steady['cpu_ns']/n/1e3,1),'CPU us',round(steady['alloc_bytes']/n),'B',steady['gc'],'gc',flush=True)

def main(a):
    os.umask(0o077)
    a.src=a.src.resolve()
    a.probes=a.probes.resolve()
    sys.path.insert(0,str(a.probes))
    out=a.out.resolve()
    if (a.src==out or a.src in out.parents or
            not all(re.fullmatch(r'[a-z0-9]+(?:\+[a-z0-9]+)*', tag) for tag in a.variants) or
            len(set(a.variants))!=len(a.variants) or not 1<=a.cycles<=10000 or
            not 1<=a.blocks<=100 or not 1<=a.rounds<=10):
        raise ValueError('use external output and unique variants')
    out.mkdir(mode=0o700,parents=True,exist_ok=False)
    env=isolated_env()
    for k in ('GOPATH','GOMODCACHE','GOCACHE'):
        env[k]=subprocess.check_output(['go','env',k],cwd=a.src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory(dir=out) as temp, a.lock.open('a') as lock:
        env.update(TMPDIR=temp+'/',HOME=temp,XDG_CACHE_HOME=temp+'/cache',GOPROXY='off',GOWORK='off',
                   GOMAXPROCS='4',GOGC='100',SOAK_N=str(a.size),SOAK_CYCLES=str(a.cycles),SOAK_BLOCKS=str(a.blocks),
                   SOAK_RESTARTS='1',SOAK_STOPS='1',INVENTORY_SOAK_SANDBOX='yes',TZ='UTC',GOFLAGS='-p=3')
        fcntl.flock(lock.fileno(),fcntl.LOCK_EX)
        builds={tag:build(a,Path(temp),tag,env) for tag in a.variants}
        for i in range(a.rounds):
            for j,tag in enumerate(a.variants[::1 if i%2==0 else -1]):
                trial(a,builds[tag],tag,env,out/f'{i+1:02}-{j+1:02}-{tag}.jsonl')
if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for name in ('src','probes','out','lock'):p.add_argument('--'+name,type=Path,required=True)
    p.add_argument('--size',type=int,choices=(100,1000,10000,100000),default=1000)
    p.add_argument('--cycles',type=int,default=400)
    p.add_argument('--blocks',type=int,default=2)
    p.add_argument('--rounds',type=int,default=2)
    p.add_argument('--variants',nargs='+',default=['base','b16','b32','stack','idle3','stamps','sum','page','stamps+sum+page'])
    args=p.parse_args()
    if sys.platform!='darwin': p.error('the buffer experiments require macOS')
    main(args)
