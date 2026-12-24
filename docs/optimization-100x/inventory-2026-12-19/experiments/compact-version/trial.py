"""Mirrored pairs on public metadata only. One process per variant per scale."""
import argparse,hashlib,json,os,shutil,subprocess,tempfile,time
from pathlib import Path
ROOT=Path(__file__).resolve().parent
def digest(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def execute(cmd,env,cwd):
    p=subprocess.run(cmd,env=env,cwd=cwd,text=True,capture_output=True)
    if p.returncode:
        raise SystemExit(p.stdout[-2800:]+p.stderr[-1400:])
    return p.stdout
def main(a):
    os.umask(0o077)
    src=a.src.resolve()
    out=a.out.resolve()
    if out==src or src in out.parents:raise ValueError("use a fresh directory outside the source tree")
    out.mkdir(parents=True,exist_ok=False)
    clean={k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_', 'AUDIT_', 'PROJECTION_'))}
    for k in ('GOCACHE','GOPATH','GOMODCACHE'):
        clean[k]=subprocess.check_output(['go','env',k],cwd=src,env=clean,text=True).strip()
    with tempfile.TemporaryDirectory(dir=out) as folder:
        d=Path(folder)
        clean.update(HOME=folder,TMPDIR=folder+'/',XDG_CACHE_HOME=folder+'/cache',TZ='UTC',GOMAXPROCS='4',GOGC='100',GOFLAGS='-p=2',GOPROXY='off',GOWORK='off')
        # Only patch a disposable copy of the two affected source files.
        rel=Path('internal/inventory')
        (d/rel).mkdir(parents=True)
        shutil.copyfile(src/rel/'repository.go',d/rel/'repository.go')
        for name in ('candidate.patch','tests.patch'):
            execute(['git','apply','--whitespace=error-all',str(ROOT/name)],clean,d)
        programs={}
        for side in ('A','B'):
            spec={str(src/rel/'projection_cache_probe_darwin_test.go'):str(ROOT/'probe.gotxt')}
            if side=='B':
                for name in ('repository.go','cache_version_test.go'):spec[str(src/rel/name)]=str(d/rel/name)
            overlay=d/(side+'.json')
            overlay.write_text(json.dumps(dict(Replace=spec)))
            flags=['-overlay='+str(overlay),'-mod=readonly']
            if side=='B':
                result=execute(['go','test',*flags,'-race','-count=1','-v','-run','^Test(ProjectionVersion|PublicInventory|ListIntegrity|DarwinInventory|CachedProjection|InventoryList)','./internal/inventory'],clean,src)
                if result.count('--- PASS: TestProjectionVersion')!=3:raise RuntimeError('missing unit tests')
                (out/'checks.txt').write_text(result)
            programs[side]=d/(side+'.test')
            execute(['go','test',*flags,'-c','-o',str(programs[side]),'./internal/inventory'],clean,src)
        for size in a.sizes:
            for pair in range(1,a.pairs+1):
                for side in 'AB' if pair%2 else 'BA':
                    samples={100:120,1000:80,10000:40,100000:10}[size]
                    env=dict(clean,PROJECTION_TRIAL='yes',PROJECTION_ROWS=str(size),PROJECTION_ROUNDS=str(samples))
                    started=time.time_ns()
                    text=execute([str(programs[side]),'-test.v','-test.count=1','-test.timeout=30m','-test.run=^TestProjectionCacheTrial$'],env,src/rel)
                    finished=time.time_ns()
                    rows=[json.loads(line[11:]) for line in text.splitlines() if line.startswith('PROJECTION ')]
                    if len(rows)!=1 or '--- PASS: TestProjectionCacheTrial' not in text:raise RuntimeError('incomplete trial')
                    row=rows[0]
                    row.update(side=side,pair=pair,begin=started,end=finished,sha=digest(programs[side]))
                    with (out/'raw.jsonl').open('a') as dst:dst.write(json.dumps(row,separators=(',',':'))+'\n')
                    print(size,pair,side,row['slot_bytes'],row['retained']['HeapBytes']-row['released']['HeapBytes'],round(sum(row['home_ns'])/samples/1e6,4),flush=True)
        for turn in range(4):
            for side in ('AB' if turn%2==0 else 'BA'):
                t=execute([str(programs[side]),'-test.run=^$','-test.bench=^BenchmarkProjectionVersionComparison$','-test.benchtime=300ms','-test.benchmem'],clean,src/rel)
                with (out/'compare.txt').open('a') as f:f.write('round '+str(turn+1)+' '+side+'\n'+t)
if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--src',required=True,type=Path)
    p.add_argument('--out',required=True,type=Path)
    p.add_argument('--sizes',nargs='+',type=int,choices=(100,1000,10000,100000),default=[100,1000,10000])
    p.add_argument('--pairs',type=int,choices=range(1,9),default=2)
    main(p.parse_args())
