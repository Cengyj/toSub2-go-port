#!/usr/bin/env python3
"""Derive the HTTP fixture without timing it and compare complete synthetic responses.

Run with a dedicated output directory. No measured source tree is modified.
The usual matrix probes and their measurements remain unchanged.
"""
import argparse
import base64
import datetime as dt
import difflib
import gzip
import hashlib
import json
import os
import re
import subprocess
import tempfile
from pathlib import Path

SELECTED = 'http.first,http.lookup,http.history,http.manual,http.target,http.read,http.recheck'
MANUAL = 'targets/cpa?view=manual'
FULL = 'targets/cpa'
DETAIL_KEYS = 'id revision generation email state actions compatible scopedReferences useTargetSettings removalRequestedAt removedAt'.split()
PAGE = 'items?page=1&pageSize=25'
HISTORY = 'runs?target=&operationId=&page=1&pageSize=15'
PREVIEW = 'targets/cpa/preview'
REVISION = 'beef0000ab12'
URL = 'https://audit.invalid'
REPEATS = 10

# Keep the fixture, original checks, request order, warmups and concurrent
# selection reads. Only the timing wrapper is replaced with a trace writer.
INIT = r"""
    t.Setenv("SUB2API_BASE_URL", "")
    t.Setenv("SUB2API_ADMIN_API_KEY", "")
    f, exportErr := os.OpenFile(os.Getenv("AUDIT_CAPTURE_PATH"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
    if exportErr != nil {t.Fatal(exportErr)}
    defer func(){if e:=f.Close(); e!=nil{t.Error(e)}}()
    enc := json.NewEncoder(f)
    var exportMu sync.Mutex
    emit := func(row map[string]any) {
        exportMu.Lock()
        defer exportMu.Unlock()
        if err:=enc.Encode(row); err!=nil{t.Error(err)}
    }
    phase,sample:="warm",0
    collect:=func(t *testing.T,name string,size int,fn func(int)int64){
        if size!=n{t.Fatal("fixture size changed")}
        repeat:=2
        if name=="http.workflow"{repeat=10}
        if name=="http.recheck"{repeat=1}
        for i:=0;i<repeat;i++{phase,sample=name,i;fn(i)}
    }
    seed:=sha256.New()
"""
SEED = r"""
        rel, err := filepath.Rel(root, file)
        if err!=nil {t.Fatal(err)}
        fmt.Fprintf(seed, "%d:%s%d:", len(rel),rel,len(b))
        seed.Write(b)
"""
RECORD = r"""
        hdr:=map[string][]string{}
        for _,key:=range []string{"Content-Type","Cache-Control","Cross-Origin-Resource-Policy","Referrer-Policy","X-Content-Type-Options","X-Frame-Options","ETag","Location"} {
            hdr[key]=res.Header.Values(key)
        }
        if req.Header.Get("Origin")!=server.URL||req.Header.Get("X-Console-Token")!="synthetic-token" || req.Header.Get("X-Inventory-Validate")!=""||req.Header.Get("If-None-Match")!=""{return 0,errors.New("request boundary mismatch")}
        emit(map[string]any{"phase":phase,"sample":sample,"method":method,"path":path,"request":b,"status":res.StatusCode,"headers":hdr,"response":outBody})
"""
END = r"""
    emit(map[string]any{"seed":fmt.Sprintf("%x",seed.Sum(nil)),"observes":a.observes.Load(),"forbidden":a.forbidden.Load()})
"""

def check(condition, detail):
    if not condition:
        raise ValueError(detail)

def sha(data):
    return hashlib.sha256(data).hexdigest()

def derive(path):
    src=path.read_text()
    for old,new,n in (
        ('func TestAuditHTTP(', 'func TestAuditHTTPSemantics(',1),
        ('n := auditSize(t)', 'n := auditSize(t)\n'+INIT,1),
        ('if err := os.WriteFile(file, b, 0600); err != nil {',SEED+'\nif err := os.WriteFile(file, b, 0600); err != nil {',1),
        ('if res.StatusCode != 200 ||',RECORD+'\nif res.StatusCode != 200 ||',1),
        ('auditMeasure(t,','collect(t,',2),
    ):
        check(src.count(old)==n,'unexpected fixture source at '+old)
        src=src.replace(old,new)
    check(src.rstrip().endswith('}'),'missing test function end')
    return src.rstrip()[:-1]+END+'}\n'

def modes(side):
    yield 'flow','http.workflow',False
    yield 'api',SELECTED,side=='after'
    if side=='after':
        # Independent verification of the still-supported per-ID endpoint.
        yield 'detail','http.recheck',False

def capture(args):
    probes=args.probes.resolve()
    shared=(probes/'shared.gotxt').read_text().replace('package audit','package console',1)
    derived=derive(probes/'console_http.gotxt')
    metadata={'fixture':sha((probes/'console_http.gotxt').read_bytes()),
              'common':sha((probes/'shared.gotxt').read_bytes()),
              'derived':sha(derived.encode())}
    (args.out/'source.json').write_text(json.dumps(metadata,sort_keys=True,indent=2)+'\n')
    with tempfile.TemporaryDirectory(prefix='isolated-semantic-',dir=args.out) as name:
        work=Path(name)
        trace=work/'derived.go'
        trace.write_text(derived)
        common=work/'shared.go'
        common.write_text(shared)
        names='PATH LANG LC_ALL GOTOOLCHAIN GOGC GOMAXPROCS GOPATH GOCACHE GOMODCACHE GOEXPERIMENT GOFLAGS'
        env={k:os.environ[k] for k in names.split() if os.environ.get(k)}
        env.update(HOME=name,TMPDIR=name+'/',XDG_CACHE_HOME=name+'/cache',TZ='UTC',GOPROXY='off',GOFLAGS='-p=2',GOMAXPROCS='3',GOGC='100')
        for side in ('before','after'):
            src=getattr(args,side).resolve()
            pkg=src/'internal'/'console'
            overlay=work/(side+'.json')
            overlay.write_text(json.dumps({'Replace':{str(pkg/'zz_audit_http_exact_test.go'):str(trace),str(pkg/'zz_audit_common_exact_test.go'):str(common)}}))
            binary=work/(side+'.test')
            subprocess.run(['go','test','-c','-overlay='+str(overlay),'-o',str(binary),'./internal/console'],cwd=src,env=env,check=True)
            (args.out/(side+'.sha256')).write_text(sha(binary.read_bytes())+'\n')
            for n in args.sizes:
                for mode,cases,batch in modes(side):
                    tag=f'{side}-{n}-{mode}'
                    path=work/(tag+'.jsonl')
                    print('capture',tag,flush=True)
                    runenv=dict(env,AUDIT_SIZE=str(n),AUDIT_CASES=cases,AUDIT_BATCH_READ='1' if batch else '0',AUDIT_CAPTURE_PATH=str(path))
                    log=args.out/(tag+'.log')
                    with log.open('wb') as f:
                        result=subprocess.run([str(binary),'-test.run=^TestAuditHTTPSemantics$','-test.v','-test.timeout=4m'],cwd=pkg,env=runenv,stdout=f,stderr=subprocess.STDOUT)
                    if path.exists():
                        (args.out/(tag+'.jsonl.gz')).write_bytes(gzip.compress(path.read_bytes(),mtime=0))
                    if result.returncode:
                        raise SystemExit('synthetic HTTP check failed, see '+str(log))

def settings():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--before',type=Path)
    parser.add_argument('--after',type=Path)
    parser.add_argument('--out',required=True,type=Path)
    parser.add_argument('--probes',type=Path,default=Path(__file__).resolve().parent)
    parser.add_argument('--sizes',type=int,nargs='+',default=[100,1000],choices=(100,1000))
    parser.add_argument('--verify-only',action='store_true',help='check the existing synthetic trace, without invoking Go')
    args=parser.parse_args()
    os.umask(0o077)
    args.out=args.out.resolve()
    check(len(args.sizes)==len(set(args.sizes)),'duplicate size')
    if not args.verify_only:
        check(args.before and args.after and args.before.resolve()!=args.after.resolve(),'two distinct source trees required')
        args.out.mkdir(parents=True,exist_ok=False)
        capture(args)
    return args

HEADERS = {
    'Cache-Control':['no-store'], 'Content-Type':['application/json; charset=utf-8'],
    'Cross-Origin-Resource-Policy':['same-origin'], 'Referrer-Policy':['no-referrer'],
    'X-Content-Type-Options':['nosniff'], 'X-Frame-Options':['DENY'],
    'ETag':None, 'Location':None,
}
POLICY = dict(sourceScope='all',quotaBasis='sum',revision=0,enabled=False,
              countEnabled=True,quotaEnabled=False,advanceVersion=1,advanceEnabled=False,
              lifetimeMinutes=0,leadMinutes=0,advancePercent=50,targetCount=10,
              thresholdPercent=30,intervalMinutes=5,roundLimit=5,totalLimit=100,
              preUploadReview=dict(enabled=False,count=1,intervalSeconds=10),
              cooldownMinutes=5,refreshEnabled=False,cleanupEnabled=False,
              cpaCleanupMode='terminal',cleanupLimit=5)
CONNECTION = dict(configured=True,baseUrl=URL,revision=REVISION)
SNAPSHOT = {k:v for k,v in POLICY.items()
            if k not in ('quotaBasis','revision','enabled','advanceVersion','refreshEnabled')}
def unique(pairs):
    obj={}
    for key,value in pairs:
        check(key not in obj,'duplicate JSON member '+key)
        obj[key]=value
    return obj

def parse(raw):
    def reject(s):
        raise ValueError('not a JSON number '+s)
    return json.loads(raw,object_pairs_hook=unique,parse_constant=reject)

def canonical(obj,pretty=False):
    return json.dumps(obj,sort_keys=True,ensure_ascii=False,allow_nan=False,
                      indent=2 if pretty else None,separators=(',',': ' if pretty else ':'))

def equal(label,expected,actual):
    if canonical(expected)!=canonical(actual):
        old=canonical(expected,True).splitlines(True)
        new=canonical(actual,True).splitlines(True)
        diff=''.join(difflib.unified_diff(old,new,'expected','actual'))
        raise ValueError(label+'\n'+diff)

def key(i):
    return sha(f'audit-item-{i:09d}'.encode())

def email(i):
    return f'item-{i:09d}@example.invalid'

def stamp(i,plus=0):
    t=dt.datetime.fromtimestamp(1600000000+i+plus,dt.timezone.utc)
    ns=(i*976917)&0xfffffff
    return t.strftime('%Y-%m-%dT%H:%M:%S')+f'.{ns:09d}'.rstrip('0').rstrip('.')+'Z'

def nanos(s):
    match=re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z',s)
    check(match is not None,'expected UTC RFC3339Nano '+s)
    sec,frac=match.groups()
    check(not frac or frac[-1]!='0','non-canonical UTC time '+s)
    return int(dt.datetime.fromisoformat(sec+'+00:00').timestamp())*10**9+int((frac or '').ljust(9,'0'))

def item(i,history=False):
    at=stamp(i)
    row=dict(actions=dict(upload=True,repeatUpload=False,download=True,remove=True,activate=True),
             id=key(i),email=email(i),userId=f'user-{i:09d}',workspace='workspace',clientId='',
             plan='',source='sub2api',batchId='audit-import',fileIndex=0,itemIndex=0,
             state='available',code='SAVED_AVAILABLE',compatible=['cpa','sub2api'],
             scopedReferences=False,useTargetSettings=False,revision=2,generation=1,
             importedAt=at,enabledAt=at)
    if history:
        row['history']=[dict(at=at,state=state,code=code,generation=1) for state,code in
                        [('save_pending','IMPORT_RESERVED'),('available','SAVED_AVAILABLE')]]
    return row

def page(n,filtered=False):
    indices=[n//2] if filtered else range(n-1,n-26,-1)
    return dict(items=[item(i) for i in indices],total=1 if filtered else n,
                page=1,pageSize=25,counts={'available':n})

def run(op,at,finished):
    return dict(schema=1,operationId=op,target='cpa',action='preview',at=at,
                finishedAt=finished,policyRevision=0,configRevision=REVISION,code='plan_ready',
                planned=0,dispatched=0,accepted=0,pending=0,cleanupDispatched=0,
                cleaned=0,remaining=0)

def seed_run(i):
    return run(key(i)[:32],stamp(i),stamp(i,1))

def target(last):
    return dict(policy=POLICY,connection=CONNECTION,observation=last.get('observation'),
                lastRun=last,running=False)

def preview(n,op,start,observed,finished):
    summary=dict(sourceScope='all',quotaBasis='sum',at=observed,complete=True,
                 observedRecords=0,countBasis='verified_identities',countComplete=True,
                 quotaComplete=True,normal=0,abnormal=0,unknown=0,capacity=0,percent=0,
                 countLow=True,quotaLow=False,reason='count_low',plans={})
    plan=[dict(id=key(i),revision=2,useTargetSettings=False) for i in range(5)]
    return dict(run(op,start,finished),policySnapshot=SNAPSHOT,trigger='count_low',
                candidatePlan=plan,localCandidates=n,planned=5,remaining=5,
                initialObservation=summary,observation=summary)

def normalized_run(row):
    op=row['operationId']
    if not op.startswith('preview-'):
        return row
    return dict(row,at=op+'.start',finishedAt=op+'.finish',
                observation=dict(row['observation'],at=op+'.observation'),
                initialObservation=dict(row['initialObservation'],at=op+'.observation'))

def normalized_page(doc):
    return dict(doc,items=[normalized_run(row) for row in doc['items']])

def decode(data):
    return parse(base64.b64decode(data,validate=True)) if data is not None else None

def load(path):
    with gzip.open(path,'rt',encoding='utf8') as f:
        rows=[parse(line) for line in f]
    tail=rows.pop()
    return rows,tail

class Trace:
    def __init__(self,tag,n,rows,tail,mode):
        self.tag=tag
        self.n=n
        self.rows=rows
        self.tail=tail
        self.pos=0
        self.mode=mode
        self.dig=hashlib.sha256()
        self.sizes={}
        check(re.fullmatch('[0-9a-f]{64}',tail['seed']),tag+' bad input digest')
        equal(tag+' remote calls',dict(seed=tail['seed'],observes=REPEATS if mode=='flow' else 0,
                                      forbidden=0),tail)
        self.seeds=[seed_run(i) for i in range(n-1,n-16,-1)]
        self.first=page(n)
        self.filtered=page(n,True)
        self.search=PAGE+'&state=available&q='+email(n//2)
        self.itempath='items/'+key(n//2)
        self.detail=item(n//2,True)
        self.history=dict(items=self.seeds,total=n)
        self.status=target(self.seeds[0])

    def get(self,phase,sample,path,expected,body=None):
        label=f'{self.tag} #{self.pos} {phase}.{sample} {path[:90]}'
        check(self.pos<len(self.rows),label+' missing response')
        row=self.rows[self.pos]
        self.pos+=1
        query=dict(phase=phase,sample=sample,path=path,method='GET' if body is None else 'POST',
                   request=body,headers=HEADERS,status=200)
        actual=dict(row)
        raw=actual.pop('response')
        check((actual['request'] is None)==(body is None),label+' request presence')
        actual['request']=decode(actual['request'])
        equal(label+' request and headers',query,actual)
        data=decode(raw)
        equal(label+' JSON',expected,data)
        self.sizes[phase]=self.sizes.get(phase,0)+len(base64.b64decode(raw,validate=True))
        return data

    def add(self,value):
        self.dig.update((canonical(value)+'\n').encode())

    def start(self):
        self.add(self.get('warm',0,PAGE,self.first))
        if self.mode!='detail':
            self.add(self.get('warm',0,HISTORY,self.history))

    def flow(self):
        latest=self.seeds[:]
        for i in range(REPEATS):
            phase='http.workflow'
            op=f'preview-{self.n+i:09d}'
            self.add(self.get(phase,i,PAGE,self.first))
            self.add(self.get(phase,i,self.search,self.filtered))
            self.add(self.get(phase,i,self.itempath,self.detail))
            status=self.get(phase,i,FULL,target(latest[0]))
            if status['observation'] is not None:
                prior=status['lastRun']['operationId']
                status['observation']['at']=prior+'.observation'
            status['lastRun']=normalized_run(status['lastRun'])
            self.add(status)
            # Pull only the three live timestamps from the creating POST. All
            # rereads must match those exact strings, including nanoseconds.
            row=decode(self.rows[self.pos]['response'])
            start,observed,finished=row['at'],row['observation']['at'],row['finishedAt']
            check(nanos(latest[0]['finishedAt'])<=nanos(start)<=nanos(observed)<=nanos(finished),
                  self.tag+' timestamp order failed '+op)
            result=preview(self.n,op,start,observed,finished)
            req=dict(operationId=op,policyRevision=0,configRevision=REVISION)
            self.add(normalized_run(self.get(phase,i,PREVIEW,result,req)))
            path='runs?target=cpa&operationId='+op+'&page=1&pageSize=15'
            receipt=self.get(phase,i,path,dict(items=[result],total=1))
            self.add(normalized_page(receipt))
            latest=[result]+latest[:14]
            history=self.get(phase,i,HISTORY,dict(items=latest,total=self.n+i+1))
            self.add(normalized_page(history))

    def api(self,after):
        manual=dict(policy=dict(revision=0),connection=CONNECTION,running=False)
        first=[(PAGE,self.first)]
        lookup=[(self.search,self.filtered),(self.itempath,self.detail)]
        hist=[(HISTORY,self.history)]
        status=[(FULL,self.status)]
        for name,requests in [('first',first),('lookup',lookup),('history',hist),('target',status),
                               ('manual',[(MANUAL,manual if after else self.status)]),
                               ('read',first+lookup+status+hist)]:
            for i in range(2):
                for path,expected in requests:
                    doc=self.get('http.'+name,i,path,expected)
                    if path==MANUAL:
                        self.add(dict(policy=dict(revision=doc['policy']['revision']),
                                      connection=doc['connection'],running=doc['running']))
                    else:
                        self.add(doc)

    def singles(self):
        details=[]
        for off in range(0,self.n,8):
            # The original client waits for all eight reads before the next group.
            end=min(off+8,self.n)
            pending={'items/'+key(i):i for i in range(off,end)}
            batch={}
            for _ in range(off,end):
                path=self.rows[self.pos]['path']
                check(path in pending,self.tag+' repeated or out-of-group ID '+path)
                i=pending.pop(path)
                batch[i]=self.get('http.recheck',0,path,item(i,True))
            details.extend(batch[i] for i in range(off,end))
        return details

    def groups(self,details):
        for off in range(0,self.n,100):
            group=details[off:off+100]
            ids=','.join(row['id'] for row in group)
            expected=[{k:row[k] for k in DETAIL_KEYS if k in row} for row in group]
            self.get('http.recheck',0,'item-states?ids='+ids,dict(items=expected))

    def finish(self):
        equal(self.tag+' trace length',self.pos,len(self.rows))
        return dict(responses=self.pos,seed=self.tail['seed'],observations=self.tail['observes'],
                    forbidden=self.tail['forbidden'],responseBytes=self.sizes)

def verify_size(out,n,negative):
    summary={}
    traces={}
    for side in ('before','after'):
        for mode,_,_ in modes(side):
            tag=f'{side}-{n}-{mode}'
            path=out/(tag+'.jsonl.gz')
            rows,tail=load(path)
            tr=Trace(tag,n,rows,tail,mode)
            traces[side,mode]=tr
            tr.start()
            if mode=='flow':
                tr.flow()
            else:
                if mode=='api':
                    tr.api(side=='after')
                if side=='before':
                    singles=tr.singles()
                elif mode=='api':
                    tr.groups(singles)
                else:
                    equal('full per-ID response comparison',singles,tr.singles())
            summary[side+'-'+mode]=tr.finish()
            summary[side+'-'+mode]['traceSHA256']=sha(path.read_bytes())

    digests={}
    stable={}
    for mode in ('flow','api'):
        before=traces['before',mode]
        after=traces['after',mode]
        equal(mode+' fixture bytes',before.tail['seed'],after.tail['seed'])
        equal(mode+' same semantic result',before.dig.hexdigest(),after.dig.hexdigest())
        digests[mode]=before.dig.hexdigest()
        # This is diagnostic. A change in object key order or whitespace is
        # visible here but the equality contract above is decoded JSON.
        pairs=[]
        for old,new in zip(before.rows,after.rows):
            if old['phase']=='http.recheck' or old['path']==MANUAL:
                continue
            if mode=='flow' and old['phase']!='warm':
                if old['path'] not in (PAGE,before.search,before.itempath) and not (
                        old['path']==FULL and old['sample']==0):
                    continue
            pairs.append(old['response']==new['response'])
        stable[mode]={'sameRawBody':sum(pairs),'stableBodyPairs':len(pairs)}

    def reads(tr):
        return {row['path']:row['response'] for row in tr.rows if row['phase']=='http.recheck'}
    before=reads(traces['before','api'])
    after=reads(traces['after','detail'])
    stable['fullDetail']={'sameRawBody':sum(v==after[k] for k,v in before.items()),
                          'stableBodyPairs':len(before)}
    equal('identical initial seeds across full fixtures',traces['before','flow'].tail['seed'],
          traces['before','api'].tail['seed'])
    if negative:
        controls=negative_checks(traces['after','flow'],traces['after','api'],singles)
    else:
        controls=[]
    return dict(size=n,traces=summary,comparableSHA256=digests,stableBodies=stable,
                fullPerItemComparisons=len(singles),batchProjectionItems=len(singles),
                negativeChecks=controls)

def negative_checks(flow,api,singles):
    # Only in-memory copies of completed traces are mutated. No HTTP request.
    passed=[]
    def rejected(name,fn):
        try:
            fn()
        except ValueError:
            passed.append(name)
            return
        raise AssertionError('mutation was accepted '+name)

    def altered(source,index,fn):
        rows=list(source.rows)
        row=rows[index].copy()
        obj=decode(row['response'])
        fn(obj)
        row['response']=base64.b64encode(canonical(obj).encode()).decode()
        rows[index]=row
        tr=Trace('negative-'+source.mode,source.n,rows,source.tail,source.mode)
        tr.start()
        if tr.mode=='flow':
            tr.flow()
        else:
            tr.api(True)
            tr.groups(singles)
        tr.finish()

    def set_value(path,value):
        def mutate(obj):
            for k in path[:-1]:
                obj=obj[k]
            obj[path[-1]]=value
        return mutate

    for label,tr,i,path,value in [
        ('middle page row',flow,2,('items',12,'email'),'changed@example.invalid'),
        ('seed revision type',flow,2,('items',2,'generation'),True),
        ('lastRun identity',flow,5,('lastRun','operationId'),'changed-seed-id'),
        ('observation basis',flow,6,('observation','countBasis'),'changed'),
        ('numbered timestamp',flow,7,('items',0,'at'),stamp(0)),
        ('merged ordering',flow,8,('items',9,'operationId'),'wrong-id'),
        ('prior observation time',flow,12,('observation','at'),stamp(0)),
        ('batch state',api,-1,('items',10,'actions','upload'),False),
        ('batch order',api,-1,('items',4,'id'),key(1)),
    ]:
        rejected(label,lambda:altered(tr,i,set_value(path,value)))
    rejected('missing history row',lambda:altered(flow,8,lambda x:x['items'].pop(11)))
    rejected('duplicate JSON member',lambda:parse('{"a":1,"a":1}'))
    return passed

def verify(args):
    out=args.out
    result={'type':'untimed-http-semantics',
            'probeSources':parse((out/'source.json').read_text()),
            'binaries':{k:(out/(k+'.sha256')).read_text().strip() for k in ('before','after')},
            'verifierSHA256':sha(Path(__file__).read_bytes())}
    for side,value in dict(result['binaries'],**result['probeSources']).items():
        check(re.fullmatch('[0-9a-f]{64}',value),'bad '+side+' digest')
    result['results']=[verify_size(out,n,True) for n in args.sizes]
    result['responses']=sum(entry['responses'] for sample in result['results']
                            for entry in sample['traces'].values())
    return result

def main():
    args=settings()
    try:
        result=verify(args)
    except Exception as e:
        # Raw trace files and logs stay available even if the first differing
        # object is very large. Do not replace a previous diagnostic.
        path=args.out/('difference-'+dt.datetime.now(dt.timezone.utc).strftime('%Y%m%dT%H%M%S%fZ')+'.txt')
        path.write_text(str(e)+'\n')
        raise SystemExit('untimed comparison failed, see '+str(path)) from e
    data=canonical(result,True)+'\n'
    (args.out/'verification.json').write_text(data)
    print(data,end='')

if __name__=='__main__':
    main()
