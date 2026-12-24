"""Replay a fixed set of pages and check real journal reads on a validated snapshot."""
from pathlib import Path
import argparse,csv,hashlib,io,json,os,subprocess,tempfile
ROOT=Path(__file__).resolve().parent

def check(ok,msg):
    if not ok: raise ValueError(msg)

def replace(source,old,new):
    check(source.count(old)==1,'source marker does not match')
    return source.replace(old,new)

def build(stage,probes,dest,variant,overlay):
    pkg=stage/'internal/replenish'
    mapping={} if overlay is None else json.loads(overlay.read_text())['Replace']
    mapping={key:value for key,value in mapping.items() if not Path(key).name.startswith('zz_audit_')}
    check(all(Path(k).parent==pkg and Path(v).is_file() for k,v in mapping.items()),'unrelated overlay')
    check((variant=='base')==(not mapping),'missing variant')
    source=(pkg/'storage.go').read_text()
    text=replace(source,'import (','import (\n\t"sync/atomic"')
    text=replace(text,'return data, info, nil','auditReads.Add(1); auditReadBytes.Add(int64(len(data))); return data, info, nil')
    text+='\nvar auditReads, auditReadBytes atomic.Int64\n'
    common=replace((probes/'shared.gotxt').read_text(),'package audit','package replenish')
    history=(probes/'replenish_history.gotxt').read_text()
    marker='\n\tif auditWant("history.cold") {'
    check(history.count(marker)==1,'history fixture changed')
    body=history[:history.index(marker)]+'\n'+(ROOT/'distribution.gotxt').read_text()
    for name,data in [('storage.go',text),('zz_count_shared_test.go',common),('zz_count_history_test.go',body)]:
        check(str(pkg/name) not in mapping and (name=='storage.go' or not (pkg/name).exists()),'collision')
        (dest/name).write_text(data)
        mapping[str(pkg/name)]=str(dest/name)
    spec=dest/'overlay.json'
    spec.write_text(json.dumps(dict(Replace=mapping)))
    binary=dest/'count.test'
    subprocess.run(['go','test','-mod=readonly','-c','-overlay='+str(spec),'-o',str(binary),'./internal/replenish'],cwd=stage,check=True)
    return binary, {Path(k).name:hashlib.sha256(Path(v).read_bytes()).hexdigest() for k,v in mapping.items()}

def plan(sizes,variants):
    for n,split in sizes:
        for variant in variants:yield n,split,variant

def verify(rows,sizes,variants):
    results=[]
    for (n,split,mode),data in zip(plan(sizes,variants),rows):
        check((n,split,mode)==(data['Total'],data['Split'],data['variant']),'unexpected order')
        check(0<data['IndexBytes']<=352*1024*(1+split),'range budget')
        pages=[1]+[i for j in range(8) for i in (3+(4*j+1)*n//480,1+(4*j+2)*n//480)]+[1+n//30,(n+14)//15]
        check([item['Page'] for item in data['Rows']]==pages and len(set(pages))==len(pages),'incomplete page coverage')
        if mode=='base':original=data['Rows']
        if mode=='extra':prefix=data
        if mode=='sparse':
            check(prefix['Rows']==data['Rows'],'unneeded opens or lost rows')
            check(prefix['IndexBytes']>=data['IndexBytes'],'sparse exceeds retained prefix capacity')
        for j,(old,sample) in enumerate(zip(original,data['Rows'])):
            actual=min(n-15*(sample['Page']-1),15)
            check(actual>0 and all(type(sample[k])==int for k in ['Opens','Bytes']),'counter')
            check(actual<=sample['Opens']<=old['Opens'] and 0<sample['Bytes']<=old['Bytes'],'additional body reads')
            if j in (0,18):check(sample==old and old['Opens']==actual,'endpoint body reads')
            group='edge' if j in (0,18) else 'middle' if j==17 else 'inside' if j%2 else 'boundary'
            results.append(dict(size=n,targets=1+split,variant=mode,position=group,page=sample['Page'],rows=actual,
                                opens=sample['Opens'],extra=sample['Opens']-actual,bytes=sample['Bytes'],index=data['IndexBytes']))
    check(len(rows)==len(sizes)*len(variants) and len(results)==19*len(rows),'wrong observation count')
    return results

def run(src,probes,out,sizes,variants):
    out.mkdir(parents=True,exist_ok=False)
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        bins={};hashes={}
        for mode,overlay in variants.items():
            dest=Path(tmp)/mode;dest.mkdir()
            exe,hashes[mode]=build(src,probes,dest,mode,overlay)
            bins[mode]=exe
        with (out/'counts.jsonl').open('x') as f:
            for n,split,mode in plan(sizes,variants):
                env=dict(os.environ,AUDIT_SIZE=str(n),AUDIT_CASES='history.first',TOSUB2_AUDIT_HISTORY_SPLIT=str(split))
                res=subprocess.run([str(bins[mode]),'-test.run=^TestAuditHistory$','-test.timeout=30m','-test.v'],env=env,
                                   cwd=src/'internal/replenish',stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True)
                if res.returncode!=0:print(res.stdout[-1500:])
                check(res.returncode==0 and '--- PASS: TestAuditHistory ' in res.stdout and 'SKIP' not in res.stdout,'history test failed')
                counters=[json.loads(l.split(' ',1)[1]) for l in res.stdout.splitlines() if l.startswith('DISTRIBUTION ')]
                check(len(counters)==1,'missing count')
                row=dict(counters[0],variant=mode,sources=hashes[mode],binary=hashlib.sha256(bins[mode].read_bytes()).hexdigest())
                print(n,split,mode,'index',row['IndexBytes'],'opens',sum(a['Opens'] for a in row['Rows']),flush=True)
                print(json.dumps(row,sort_keys=True),file=f,flush=True)

def main():
    ap=argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--src',type=Path)
    ap.add_argument('--probes',type=Path)
    ap.add_argument('--build',type=Path)
    ap.add_argument('--compact',type=Path)
    ap.add_argument('--sparse',type=Path)
    ap.add_argument('--out',type=Path)
    ap.add_argument('--replay',type=Path)
    args=ap.parse_args()
    os.umask(0o077)
    sizes=[(50000,0),(100000,0),(100000,1),(200000,0)]
    if args.replay:
        out=args.replay
    else:
        os.environ.update(GOPROXY='off',GOWORK='off',GOFLAGS='-p=2',GOMAXPROCS='4',GOGC='100',TZ='UTC')
        out=args.out.resolve()
        sources={'base':None,'fixed':args.build/'fixed/replenish.json','extra':args.build/'extra/replenish.json'}
        if args.sparse:
            check(not args.compact,'select one comparison group')
            sources={'base':None,'extra':sources['extra'],'sparse':args.sparse.resolve()}
        elif args.compact:sources['compact']=args.compact.resolve()
        run(args.src.resolve(),args.probes.resolve(),out,sizes,sources)
    rows=[json.loads(s) for s in (out/'counts.jsonl').read_text().splitlines()]
    variants=['base','fixed','extra']
    if any(r['variant']=='compact' for r in rows):variants+=['compact']
    if any(r['variant']=='sparse' for r in rows):variants=['base','extra','sparse']
    for mode in variants:
        subset=[r for r in rows if r['variant']==mode]
        check(len({r['binary'] for r in subset})==1 and len({json.dumps(r['sources'],sort_keys=True) for r in subset})==1,'inconsistent program')
    results=verify(rows,sizes,variants)
    buf=io.StringIO(newline='')
    w=csv.DictWriter(buf,fieldnames=results[0])
    w.writeheader();w.writerows(results)
    if args.replay:check(buf.getvalue().encode()==(out/'counts.csv').read_bytes(),'counts CSV changed')
    else:(out/'counts.csv').write_bytes(buf.getvalue().encode())
    print('checked',len(results),'queries')
if __name__=='__main__':main()
