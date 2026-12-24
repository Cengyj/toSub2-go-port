#!/usr/bin/env python3
"""Profile repeated service reads or blocked-schedule recovery, preserving runtime counters."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile

def insert(src,marker,replacement):
    if src.count(marker)!=1:
        raise ValueError('changed fixture marker: '+marker)
    return src.replace(marker,replacement)

def main(a):
    os.umask(0o077)
    src,out=a.src.resolve(),a.out.resolve()
    if src==out or src in out.parents: raise ValueError('use an external output directory')
    out.mkdir(mode=0o700,parents=True,exist_ok=False)
    pkg=src/'internal/replenish'
    target=pkg/'zz_inventory_alloc_test.go'
    if target.exists() or not pkg.is_dir(): raise ValueError('unexpected tree')
    template=(a.probes/'soak.gotxt').read_text()
    template=insert(template,'"runtime"','"runtime"\n    "runtime/pprof"')
    begin='for block := 1; block <= blocks; block++ {'
    if a.blocked: begin='for turn := range stops {'
    template=insert(template,begin,'''sample := func(name string) {
        runtime.GC()
        runtime.GC()
        f, err := os.Create(filepath.Join(os.Getenv("TMPDIR"), name))
        if err != nil { t.Fatal(err) }
        if err := pprof.Lookup("allocs").WriteTo(f,0); err != nil { t.Fatal(err) }
        if err := f.Close(); err != nil { t.Fatal(err) }
    }
    sample("beg.pprof")
    '''+begin)
    end='for turn := 1; turn <= restarts; turn++ {'
    if a.blocked: end='// Do not count workers in the interval'
    template=insert(template,end,'sample("end.pprof")\n    '+end)
    env={k:v for k,v in os.environ.items() if not k.startswith(('TOSUB2_','AUDIT_','SOAK_'))}
    env.update(GOPROXY='off',GOWORK='off',GOGC='100',GOMAXPROCS='4',GOFLAGS='-p=3',TZ='UTC',
               INVENTORY_SOAK_SANDBOX='yes',SOAK_N=str(a.size),SOAK_BLOCKS='2',
               SOAK_CYCLES=str(a.cycles),SOAK_RESTARTS='1',SOAK_STOPS='1')
    rate=4096 if a.blocked else 131072
    if a.blocked: env.update(SOAK_CYCLES='1',SOAK_STOPS=str(a.blocked))
    for k in ('GOPATH','GOMODCACHE','GOCACHE'):
        env[k]=subprocess.check_output(['go','env',k],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        env.update(HOME=tmp,XDG_CACHE_HOME=tmp+'/cache',TMPDIR=tmp+'/')
        d=Path(tmp)
        go,overlay,binary=d/'capture.gotxt',d/'overlay.json',d/'profile.test'
        go.write_text(template)
        overlay.write_text(json.dumps({'Replace':{str(target):str(go)}}))
        subprocess.run(['go','test','-mod=readonly','-c','-overlay='+str(overlay),'-o',str(binary),'./internal/replenish'],cwd=src,env=env,check=True)
        output=subprocess.check_output([str(binary),'-test.run=^TestInventoryAuditSoak$','-test.v',
                     '-test.memprofilerate='+str(rate),'-test.timeout=10m'],cwd=pkg,env=env,text=True,input='!'*(6+(a.blocked or 1)))
        rows=[json.loads(x[5:]) for x in output.splitlines() if x.startswith('SOAK ')]
        if [x['stage'] for x in rows]!=['baseline','warm','steady','steady','restart']+['blocked']*(a.blocked or 1)+['closed'] or '--- PASS' not in output:
            raise ValueError('missing run stages')
        steady=rows[5:-1] if a.blocked else rows[2:4]
        if not a.blocked and any(len(r['ns']['five_reads'])!=a.cycles for r in steady):
            raise ValueError('missing samples')
        counters={k:sum(x[k] for x in steady) for k in ['allocs','alloc_bytes','gc','gc_pause_ns','elapsed_ns','user_ns','system_ns']}
        counters.update(items=a.size,groups=a.blocked or a.cycles*2,binary_sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
                        bytes_per_sample=rate)
        if a.blocked: counters['stage']='blocked'
        for metric in ('alloc_space','alloc_objects'):
            for order in ('cum','flat'):
                data=subprocess.check_output(['go','tool','pprof','-top','-'+order,'-nodecount=45',
                        '-base='+str(d/'beg.pprof'),'-sample_index='+metric,str(binary),str(d/'end.pprof')],cwd=src,env=env,text=True)
                if 'flat%' not in data or tmp in data or str(src) in data: raise ValueError('invalid function table')
                (out/(metric+'-'+order+'.txt')).write_text(data)
        (out/'counts.json').write_text(json.dumps(counters,indent=2,sort_keys=True)+'\n')
        print(a.size,counters['alloc_bytes']//counters['groups'], 'bytes/group',counters['gc'],'GCs')

if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for name in ['src','probes','out']: p.add_argument('--'+name,type=Path,required=True)
    p.add_argument('--size',type=int,choices=(100,1000,10000,100000),default=1000)
    p.add_argument('--cycles',type=int,default=1000)
    p.add_argument('--blocked',type=int,default=0,help='profile the specified number of blocked-closing iterations instead')
    a=p.parse_args()
    if not 0<=a.blocked<=300: p.error('use 1..300 blocked stops')
    if not 1<=a.cycles<=10000: p.error('1 to 10000 cycles in each of two blocks')
    main(a)
