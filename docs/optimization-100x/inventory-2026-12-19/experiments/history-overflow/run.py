"""Generate isolated Go overlays, compare complete Service.RunsContext requests and verify raw rows."""
import argparse
import csv
import hashlib
import io
import json
import math
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

HERE=Path(__file__).resolve().parent
VARIANTS=('sparse','gap')
MODES=('normal','interior','edge','dense')
REQUIRED={'run_order.go','run_ranges.go','run_ranges_test.go','run_append.go'}


def check(ok,message):
    if not ok:
        raise ValueError(message)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def prepare(src,sparse,work,variant):
    pkg=src/'internal/replenish'
    sub=work/'internal/replenish'
    sub.mkdir(parents=True)
    files=set()
    for patch,required in [(sparse,REQUIRED)]+([(HERE/'first-gap.patch',{'run_index.go'})] if variant=='gap' else []):
        names={line[4:] for line in patch.read_text().splitlines() if line.startswith('+++ ')}
        check(names=={'b/internal/replenish/'+s for s in required},'unexpected source files')
        for name in sorted(required):
            shutil.copyfile(pkg/name,sub/name)
            files.add(name)
        subprocess.run(['patch','-s','-p1','-i',str(patch)],cwd=work,check=True)
    check({f.name for f in sub.iterdir()}==files,'patch rejects')
    storage=(pkg/'storage.go').read_text()
    i=storage.index('func decodeJournal(')
    j=storage.index('\n}',i)
    part=storage[i:j]
    check(part.count('return nil')==1 and 'overflowOpens' not in storage,'unexpected journal decoder')
    part=part.replace('return nil','overflowOpens++\n\toverflowBytes += len(data)\n\treturn nil')
    storage=storage[:i]+part+storage[j:]+'\nvar overflowOpens, overflowBytes int\n'
    (sub/'storage.go').write_text(storage)
    name='zz_audit_first_stream_overflow_test.go'
    check(not (pkg/name).exists(),'test collision')
    shutil.copyfile(HERE/'overflow.gotxt',sub/name)
    mapping={str(pkg/p.name):str(p) for p in sub.iterdir()}
    spec=work/'overlay.json'
    spec.write_text(json.dumps({'Replace':mapping},indent=2)+'\n')
    return spec,{p.name:digest(p) for p in sub.iterdir()}


def plan(rounds):
    for turn in range(1,rounds+1):
        for mode in (MODES if turn==1 else MODES[:1]):
            for side in (VARIANTS if turn%2 else VARIANTS[::-1]):
                yield turn,mode,side


def stages(mode,count):
    return (['cold']+['before']*3+['first-loss']+['after']*3+
            (['more']*(count-1)+['grown']*3 if mode=='normal' else [])+
            (['other']+['final']*3 if mode!='edge' else []))


def run(args):
    src=args.src.resolve(strict=True)
    sparse=args.sparse.resolve(strict=True)
    out=args.out.resolve()
    out.mkdir(exist_ok=False)
    env={k:v for k,v in os.environ.items() if not k.startswith(('TOSUB2_', 'SUB2API_', 'AUDIT_', 'OVERFLOW_'))}
    env.update(GOWORK='off',GOPROXY='off',GOMAXPROCS='4',GOGC='100',TZ='UTC',GOFLAGS='-p=2')
    env.update(OVERFLOW_APPEND=str(args.append))
    for key in ('GOCACHE','GOPATH','GOMODCACHE'):
        env[key]=subprocess.check_output(['go','env',key],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory(dir=out) as temp:
        work=Path(temp)
        env.update(HOME=temp,XDG_CACHE_HOME=temp+'/cache',TMPDIR=temp+'/')
        manifest=dict(append=args.append,rounds=args.rounds,sparse=digest(sparse),candidate=digest(HERE/'first-gap.patch'),
                      fixture=digest(HERE/'overflow.gotxt'),variants={})
        binaries={}
        for variant in VARIANTS:
            d=work/variant
            spec,files=prepare(src,sparse,d,variant)
            exe=d/'overflow.test'
            subprocess.run(['go','test','-mod=readonly','-c','-overlay='+str(spec),'-o',str(exe),'./internal/replenish'],cwd=src,env=env,check=True)
            manifest['variants'][variant]=dict(binary=digest(exe),files=files)
            binaries[variant]=exe
        (out/'programs.json').write_text(json.dumps(manifest,sort_keys=True,indent=2)+'\n')
        with (out/'raw.jsonl').open('x') as f:
            for turn,mode,variant in plan(args.rounds):
                print(time.strftime('%FT%TZ',time.gmtime()),turn,mode,variant,flush=True)
                env.update(OVERFLOW_VARIANT=variant,OVERFLOW_MODE=mode)
                start=time.time()
                res=subprocess.run([str(binaries[variant]),'-test.run=^TestHistoryFirstStreamOverflowAudit$',
                                    '-test.v','-test.timeout=20m'],cwd=src/'internal/replenish',
                                   env=env,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
                end=time.time()
                if res.returncode:
                    print(res.stdout[-1400:],file=sys.stderr,flush=True)
                check(not res.returncode and '--- PASS: TestHistoryFirstStreamOverflowAudit ' in res.stdout
                      and 'SKIP:' not in res.stdout and '--- FAIL:' not in res.stdout,'test failed '+mode+' '+variant)
                samples=[json.loads(s[9:]) for s in res.stdout.splitlines() if s.startswith('OVERFLOW ')]
                check([s['Stage'] for s in samples]==stages(mode,args.append),'stages differ')
                result=dict(round=turn,mode=mode,variant=variant,start=start,end=end,samples=samples,
                            binary=manifest['variants'][variant]['binary'])
                print(json.dumps(result,sort_keys=True,separators=(',',':')),file=f,flush=True)
    return out


def summary(out,replay):
    meta=json.loads((out/'programs.json').read_text())
    check(meta['candidate']==digest(HERE/'first-gap.patch') and meta['fixture']==digest(HERE/'overflow.gotxt'),'source drift')
    sa,ga=[meta['variants'][v]['files'] for v in VARIANTS]
    check(set(ga)-set(sa)=={'run_index.go'} and all(ga[k]==v for k,v in sa.items()),'different fixture code')
    runs=[json.loads(line) for line in (out/'raw.jsonl').read_text().splitlines()]
    check([(r['round'],r['mode'],r['variant']) for r in runs]==list(plan(meta['rounds'])),'run schedule')
    check(all(a['start']<=a['end']<=b['start'] for a,b in zip(runs,runs[1:])),'process overlap')
    rows=[];groups={}
    for i in range(0,len(runs),2):
        pair={x['variant']:x for x in runs[i:i+2]}
        a,b=[pair[v] for v in VARIANTS]
        mode=a['mode']
        for variant,r in pair.items():
            check(r['binary']==meta['variants'][variant]['binary'],'changed program')
            check([s['Stage'] for s in r['samples']]==stages(mode,meta['append']),'incomplete samples')
        for ia,ib in zip(a['samples'],b['samples']):
            for key in ('Stage','Total','Revision','Page','Returned','Digest','StreamBytes','MissingGroup','MissingCount'):
                check(ia[key]==ib[key],f'mismatch {mode} {key}')
            stage=ia['Stage']
            position='first' if ia['Page']==1 else 'last' if ia['Page']==(ia['Total']+14)//15 else 'middle'
            for variant,row in zip(VARIANTS,[ia,ib]):
                check(row['Total']==39219+row['Revision'] and row['QueryNS']>0 and row['Allocated']>0,'bad sample')
                check(row['StreamBytes']<=192*1024 and 0<row['IndexBytes']<=352*1024,'budget')
                check(row['Opened']>=row['Returned']>0 and row['Bytes']>0,'body count')
                check(row['Ranges']==(variant=='gap' and mode=='normal' and row['Revision']>0),'unexpected ranges')
                check((row['CommitNS']>0)==(stage in ('first-loss','more','other')),'commit phase')
                record=dict(round=a['round'],mode=mode,variant=variant,position=position,**row)
                rows.append(record)
                groups.setdefault((mode,stage,position,variant),[]).append(record)
            if position=='middle':
                check(ib['Opened']<=ia['Opened'] and ib['Bytes']<=ia['Bytes'],'higher inner-page candidate count')
                if mode=='normal' and ia['Revision']>0:
                    check(ib['Opened']<ia['Opened'],'missing benefit')
    table=[]
    for (mode,stage,position,variant),records in groups.items():
        ns=sorted(r['QueryNS'] for r in records)
        n=len(ns)
        p=lambda pct:ns[math.ceil(pct*n/100)-1]/1e6
        avg=lambda field:sum(r[field] for r in records)/n
        table.append(dict(mode=mode,stage=stage,position=position,variant=variant,samples=n,
                           p50_ms=p(50),p95_ms=p(95),p99_ms=p(99),mean_ms=avg('QueryNS')/1e6,
                           cpu_ms=avg('CPUNS')/1e6,commit_ms=avg('CommitNS')/1e6,allocated=avg('Allocated'),
                           allocs=avg('Mallocs'),gc=avg('GC'),gc_pause_ns=avg('GCPause'),body_reads=avg('Opened'),
                           body_bytes=avg('Bytes'),index_bytes=avg('IndexBytes'),ops_s=n*1e9/sum(ns)))
    for name,data in [('samples',rows),('summary',table)]:
        buf=io.StringIO(newline='')
        writer=csv.DictWriter(buf,fieldnames=data[0].keys())
        writer.writeheader();writer.writerows(data)
        f=out/(name+'.csv')
        if replay:
            check(f.read_bytes()==buf.getvalue().encode(),'summary mismatch '+name)
        else:
            f.write_bytes(buf.getvalue().encode())
    print('verified',len(runs),'processes and',len(rows),'queries')


def main():
    p=argparse.ArgumentParser(description=__doc__)
    for key in ['src','sparse','out','replay']:
        p.add_argument('--'+key,type=Path)
    p.add_argument('--rounds',type=int,default=2,choices=range(1,13))
    p.add_argument('--append',type=int,default=16,choices=range(2,513),metavar='COUNT')
    args=p.parse_args()
    os.umask(0o077)
    if args.replay:
        summary(args.replay.resolve(strict=True),True)
    else:
        if any(v is None for v in (args.src,args.sparse,args.out)):
            p.error('--src, --sparse and --out are required')
        summary(run(args),False)


if __name__=='__main__':
    main()
