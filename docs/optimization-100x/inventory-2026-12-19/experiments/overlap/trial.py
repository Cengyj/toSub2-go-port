#!/usr/bin/env python3
"""Run inside the shared test lock on a Darwin host with a local module cache."""
import argparse,hashlib,json,os,platform,subprocess,tempfile
from pathlib import Path
D=Path(__file__).resolve().parent
NAMES=['serial64','serial32','overlap32','profile64','profile32']
def generate(src,probes,work,env):
    paths={}
    def add(package,name,s):
        go=work/(package+'_'+name)
        go.write_bytes(subprocess.check_output(['gofmt'],input=s.encode(),env=env))
        paths[str(src/'internal'/package/name)]=str(go)
    base=(src/'internal/privatefile/bulk_darwin.go').read_text()
    start,end=base.index('func WalkVersions('),base.index('func bulkFile(')
    fn=base[start:end]
    assert fn.count('64<<10')==1 and fn.count('syscall.Syscall6(')==1 and fn.count('if errno != 0 {')==1
    generated=[base[:start].replace('"syscall"','"syscall"\n\t"sync/atomic"'),(D/'overlap.gotxt').read_text()]
    for name in ['Serial64','Serial32','Profile64','Profile32']:
        body=fn.replace('func WalkVersions(','func trial'+name+'(')
        if name.endswith('32'): body=body.replace('64<<10','32<<10')
        if name.startswith('Profile'):
            body=body.replace('count, _, errno := syscall.Syscall6(','started:=time.Now()\n count, _, errno := syscall.Syscall6(')
            body=body.replace('if errno != 0 {','trialKernel.Add(time.Since(started).Nanoseconds())\ntrialBlocks.Add(1)\nif errno==0 { trialEntries.Add(int64(count)) }\nif errno != 0 {')
        generated.append(body)
    generated.append(base[end:])
    add('privatefile','bulk_darwin.go','\n'.join(generated))
    add('privatefile','zz_overlap_darwin_test.go',(D/'checks.gotxt').read_text())
    shared=(probes/'shared.gotxt').read_text()
    assert shared.count('func auditMeasure(')==1
    shared=shared.replace('func auditMeasure(','func auditOne(').replace('"testing"','"testing"\n\t"tosub2-go-port/internal/privatefile"')
    for pkg,kind in [('inventory','read'),('replenish','history')]:
        add(pkg,'zz_overlap_shared_test.go',shared.replace('package audit','package '+pkg,1)+'\n'+(D/'harness.gotxt').read_text())
        add(pkg,'zz_overlap_case_test.go',(probes/(pkg+'_'+kind+'.gotxt')).read_text())
    spec=work/'overlay.json'
    spec.write_text(json.dumps({'Replace':paths}))
    return spec
def run():
    p=argparse.ArgumentParser()
    p.add_argument('--src',type=Path,required=True)
    p.add_argument('--probes',type=Path,required=True)
    p.add_argument('--out',type=Path,required=True)
    p.add_argument('--scales',default='1000,10000,100000')
    p.add_argument('--check-only',action='store_true')
    a=p.parse_args()
    if platform.system()!='Darwin':raise SystemExit('Darwin required')
    if a.out.exists(): raise SystemExit('supply a new output directory')
    src=a.src.resolve()
    os.umask(0o077)
    out=a.out.resolve()
    out.mkdir(parents=True)
    env={k:v for k,v in os.environ.items() if not k.startswith(('TOSUB2_', 'AUDIT_'))}
    for key in ['GOCACHE','GOMODCACHE','GOPATH']:
        env[key]=subprocess.check_output(['go','env',key],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory(prefix='overlap-',dir=out) as temp:
        work=Path(temp)
        env.update(HOME=temp,TMPDIR=temp+'/',XDG_CACHE_HOME=temp+'/cache',GOMAXPROCS='4',GOGC='100',GOFLAGS='-p=3',GOPROXY='off',TZ='UTC')
        overlay=generate(src,a.probes.resolve(),work,env)
        hashes={str(path.relative_to(src)):hashlib.sha256(path.read_bytes()).hexdigest() for path in
                [src/'internal/privatefile/bulk_darwin.go',src/'internal/replenish/run_version_darwin.go',src/'internal/inventory/scan_darwin.go']}
        for path in [a.probes/'shared.gotxt',a.probes/'inventory_read.gotxt',a.probes/'replenish_history.gotxt',*D.glob('*.gotxt'),D/'trial.py']:
            hashes[path.name]=hashlib.sha256(path.read_bytes()).hexdigest()
        (out/'inputs.json').write_text(json.dumps(hashes,sort_keys=True,indent=2)+'\n')
        go=['go','test','-overlay='+str(overlay)]
        with (out/'race.log').open('x') as log:
            subprocess.run(go+['-race','-count=1','-v','-timeout=2m','-run=^(TestOverlapTrial|TestDarwin.*|TestDirectoryItemNeedsMatchingPrivateFile|TestRunHistoryDarwinFileVersions|TestAuditRead|TestAuditHistory)$','./internal/privatefile','./internal/inventory','./internal/replenish'],cwd=src,env=dict(env,AUDIT_CASES='read.first,read.concurrent,history.first',AUDIT_SAMPLES='1',AUDIT_SIZE='1000'),stdout=log,stderr=subprocess.STDOUT,check=True)
        print('race and functional checks passed',flush=True)
        if a.check_only:return
        programs={}
        for pkg in ['inventory','replenish']:
            exe=work/(pkg+'.test')
            subprocess.run(go+['-c','-o',str(exe),'./internal/'+pkg],cwd=src,env=env,check=True)
            programs[pkg]=(exe,hashlib.sha256(exe.read_bytes()).hexdigest())
        with (out/'samples.jsonl').open('x') as samples,(out/'profile.jsonl').open('x') as diagnostic:
            for n in map(int,a.scales.split(',')):
                count={1000:6,10000:5,100000:4}[n]
                for pkg,kind,cases in [('inventory','Read','read.first,read.concurrent'),('replenish','History','history.first')]:
                    exe,digest=programs[pkg]
                    local=dict(env,AUDIT_SIZE=str(n),AUDIT_SAMPLES=str(count),AUDIT_CASES=cases)
                    print('starting',n,kind,flush=True)
                    proc=subprocess.run([str(exe),'-test.v','-test.timeout=15m','-test.run=^TestAudit'+kind+'$'],cwd=src/'internal'/pkg,env=local,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
                    (out/f'{n}-{kind}.log').write_text(proc.stdout)
                    proc.check_returncode()
                    collected=set()
                    mark=None
                    for line in proc.stdout.splitlines():
                        if line.startswith('MODE '):
                            assert mark is None
                            mark=tuple(map(int,line.split()[1:]))
                        elif line.startswith('PROFILE '):
                            row=json.loads(line[8:])
                            row['variant']=NAMES[row['mode']]
                            diagnostic.write(json.dumps(row)+'\n')
                        elif line.startswith('AUDIT '):
                            row=json.loads(line[6:])
                            mode,roundno,slot=mark
                            key=(row['case'],mode,roundno)
                            assert key not in collected and len(row['ns'])==count and row['size']==n
                            collected.add(key)
                            row.update(round=roundno,slot=slot,variant=NAMES[mode],procs=4,gogc=100,binary_sha256=digest)
                            samples.write(json.dumps(row)+'\n')
                            mark=None
                    assert collected=={(case,m,r) for case in cases.split(',') for m in range(3) for r in range(6)}
                    samples.flush()
                    diagnostic.flush()
                    print('completed',n,kind,len(collected),'blocks',flush=True)
if __name__=='__main__':run()
