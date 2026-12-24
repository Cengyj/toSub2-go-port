"""Time each local call and durable sync of the shared, synthetic HTTP scenario."""
import argparse, hashlib, json, os, subprocess, sys, tempfile, time
from pathlib import Path

HERE = Path(__file__).resolve().parent
SIDES = ('before','after')
METRICS = ['first','lookup','detail','status','preview','receipt','history']

def once(text,a,b):
    if text.count(a)!=1: raise ValueError('fixture changed: '+a)
    return text.replace(a,b)

def build(src,folder,probes,env):
    import io_counts
    folder.mkdir()
    spec,_=io_counts.timing_overlay(src,folder,probes)
    paths={p:q for p,q in json.loads(spec.read_text())['Replace'].items() if '/internal/privatefile/' in p}
    if len(paths)!=3: raise ValueError('unexpected timing instrumentation')
    common=once((probes/'shared.gotxt').read_text(),'package audit','package console')
    common=once(common,'"runtime/pprof"', '"runtime/pprof"\n "tosub2-go-port/internal/privatefile"')
    common=once(common,'func auditMeasure(','''type localTiming struct {
        Calls []int64 `json:"calls_ns"`
        Stages map[string]privatefile.AuditStage `json:"stages"`
    }
    var countedCalls *[]int64
    func auditMeasure(''')
    common=once(common,'started := time.Now()','measurements:=make([]localTiming,len(samples))\n started := time.Now()')
    common=once(common,'start := time.Now()','''measurements[i].Calls=make([]int64,0,7)
        countedCalls=&measurements[i].Calls
        privatefile.AuditTimingBegin()
        start := time.Now()''')
    end='samples[i] = time.Since(start).Nanoseconds()'
    common=once(common,end,end+'''
        measurements[i].Stages = privatefile.AuditTimingEnd()
        countedCalls=nil
        if len(measurements[i].Calls)!=7 { t.Fatal("incomplete workflow") }''')
    common=once(common,'runtime.ReadMemStats(&c)','''runtime.ReadMemStats(&c)
    trace,errTrace:=json.Marshal(measurements)
    if errTrace!=nil {t.Fatal(errTrace)}
    fmt.Printf("LOCAL %s\\n",trace)''')
    source=(probes/'console_http.gotxt').read_text()
    begin='call := func(path string, input any, out any) (int64, error) {'
    source=once(source,begin,begin+'''
        if countedCalls!=nil {
            tick:=time.Now()
            defer func(){ *countedCalls=append(*countedCalls,time.Since(tick).Nanoseconds()) }()
        }''')
    for name,txt in [('flow',source),('shared',common)]:
        v=src/'internal/console'/('zz_local_'+name+'_test.go')
        if v.exists(): raise FileExistsError(v)
        adjusted=folder/v.name
        adjusted.write_text(txt)
        paths[str(v)]=str(adjusted)
    spec.write_text(json.dumps({'Replace':paths}))
    binary=folder/'http.test'
    subprocess.run(['go','test','-mod=readonly','-c','-overlay='+str(spec),'-o',str(binary),'./internal/console'],
                    env=env,cwd=src,check=True)
    return binary,hashlib.sha256(binary.read_bytes()).hexdigest()

def main(a):
    if sys.platform!='darwin':raise RuntimeError('macOS only')
    os.umask(0o077)
    for name in ('before','after','probes'):
        p=getattr(a,name).resolve(strict=True)
        setattr(a,name,p)
        if a.out.resolve().is_relative_to(p):raise ValueError('use an external output')
    sys.path.insert(0,str(a.probes/'io'))
    config={k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_','TOSUB2_','AUDIT_'))}
    for k in ['GOPATH','GOCACHE','GOMODCACHE']:
        config[k]=subprocess.check_output(['go','env',k],cwd=a.after,env=config,text=True).strip()
    with tempfile.TemporaryDirectory() as td, a.out.open('x') as out:
        config.update(HOME=td,XDG_CACHE_HOME=td+'/cache',TMPDIR=td+'/',GOWORK='off',GOPROXY='off',
                      TZ='UTC',GOGC='100',GOMAXPROCS='4',GOFLAGS='-p=3',AUDIT_CASES='http.workflow',
                      AUDIT_SIZE=str(a.size),AUDIT_SAMPLES='10')
        programs={side:build(getattr(a,side),Path(td)/side,a.probes,config) for side in SIDES}
        for turn in range(1,a.rounds+1):
            for side in SIDES[::1 if turn%2 else -1]:
                config['AUDIT_BATCH_READ']=config['TOSUB2_AUDIT_BOUNDARY_EXPECT_OK']='1' if side=='after' else '0'
                exe,sha=programs[side]
                start=time.time()
                p=subprocess.run([str(exe),'-test.run=^TestAuditHTTP$','-test.v','-test.timeout=8m'],cwd=getattr(a,side)/'internal/console',
                                 env=config,text=True,capture_output=True)
                if p.returncode or '--- PASS: TestAuditHTTP' not in p.stdout:
                    print((p.stdout+p.stderr)[-1200:],file=sys.stderr)
                    raise RuntimeError('workflow failed')
                def record(marker):
                    rows=[json.loads(x[len(marker):]) for x in p.stdout.splitlines() if x.startswith(marker)]
                    if len(rows)!=1:raise ValueError('capture '+marker)
                    return rows[0]
                result=record('AUDIT ')
                result.update(steps=record('LOCAL '),turn=turn,variant=side,binary_sha256=sha,start=start,end=time.time())
                print(json.dumps(result,separators=(',',':')),file=out,flush=True)
                print(side,turn,result['size'],'samples',len(result['ns']),'slowest_ms',round(max(result['ns'])/1e6,2),flush=True)

if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for name in ['before','after','out','probes']:p.add_argument('--'+name,type=Path,required=True)
    p.add_argument('--size',type=int,choices=(100,1000),default=100)
    p.add_argument('--rounds',type=int,choices=(1,10),default=10)
    main(p.parse_args())
