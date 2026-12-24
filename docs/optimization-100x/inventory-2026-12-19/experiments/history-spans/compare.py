"""Rebuild history test binaries using local patches. Use an uncontended measurement window."""
import argparse,hashlib,json,os,shutil,subprocess,sys,time
from pathlib import Path
ROOT=Path(__file__).resolve().parent
TESTS='^TestRunHistory(Range|PartialOrder|BudgetAnd|OversizePage|CombinedUses|WorkingSet|TimeBlock|LargeHead|StreamOrder)'
def sha(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def prepare(src,probes,out,mode):
    folder=out/mode
    folder.mkdir()
    pkg=src/'internal/replenish'
    sub=folder/'internal/replenish'
    sub.mkdir(parents=True)
    overlay={str(pkg/'zz_audit_replenish_shared_test.go'):str(out/'shared.go'),
             str(pkg/'zz_audit_replenish_history_test.go'):str(probes/'replenish_history.gotxt')}
    if any(Path(dest).exists() for dest in overlay): raise ValueError('probe collision')
    if mode!='base':
        patch=ROOT/(mode+'.patch')
        changed=[]
        for l in patch.read_text().splitlines():
            if l.startswith('+++ '):
                f=l[4:]
                name=Path(f).name
                if f!='b/internal/replenish/'+name or not name.endswith('.go') or name in changed:
                    raise ValueError('unexpected file')
                changed.append(name)
        if not changed: raise ValueError('empty patch')
        for name in changed:
            if (pkg/name).exists():shutil.copyfile(pkg/name,sub/name)
        # Plain patch runs in an empty private working area, never in the source checkout.
        subprocess.run(['patch','-s','-p1','-i',str(patch)],cwd=folder,check=True)
        if {p.name for p in sub.iterdir()}!=set(changed):raise ValueError('patch file coverage')
        overlay.update({str(pkg/name):str(sub/name) for name in changed})
    spec=folder/'replenish.json'
    spec.write_text(json.dumps(dict(Replace=overlay),indent=2))
    binary=folder/'replenish.test'
    subprocess.run(['go','test','-mod=readonly','-c','-overlay='+str(spec),'-o',str(binary),'./internal/replenish'],cwd=src,check=True)
    result=subprocess.run([str(binary),'-test.run='+TESTS,'-test.v'],cwd=src,capture_output=True,text=True)
    report=result.stdout+result.stderr
    (out/(mode+'-tests.txt')).write_text(report)
    if result.returncode or '--- PASS: TestRunHistoryRangeFootprint ' not in report or 'SKIP:' in report or '--- FAIL:' in report:
        raise ValueError(mode+' failed, see test results')
    return {'binary_sha256':sha(binary),'edited_files':{f.name:sha(f) for f in sub.iterdir()}}
def main():
    ap=argparse.ArgumentParser(description=__doc__)
    for name in ['src','probes','out']: ap.add_argument('--'+name,type=Path,required=True)
    ap.add_argument('--series',choices=['first','second','third','fourth'],required=True)
    a=ap.parse_args()
    os.umask(0o077)
    src,p,out=[path.resolve() for path in (a.src,a.probes,a.out)]
    os.environ.update(TOSUB2_HISTORY_CAPACITY='1',GOPROXY='off',GOFLAGS='-p=2',GOMAXPROCS='3',GOGC='100',TZ='UTC',GOWORK='off')
    variants={
        'first':['base','stable'],
        'second':['base','fixed','extra'],
        'third':['base','extra','compact'],
        'fourth':['base','extra','sparse'],
    }[a.series]
    cases=[(100000,0,5),(100000,1,5)]
    if a.series!='first':cases.append((200000,0,3))
    out.mkdir(exist_ok=False)
    shared=(p/'shared.gotxt').read_text()
    if shared.count('package audit')!=1:raise ValueError('shared package changed')
    (out/'shared.go').write_text(shared.replace('package audit','package replenish',1))
    manifest={v:prepare(src,p,out,v) for v in variants}
    (out/'manifest.json').write_text(json.dumps(manifest,indent=1))
    if a.series=='first': workload='history.first,history.deep,history.append'
    else: workload='history.first,history.last,history.deep,history.append'
    for turn in (1,2):
        for n,split,count in cases:
            for v in (variants if turn==1 else variants[::-1]):
                print(time.strftime('%FT%TZ',time.gmtime()),a.series,v,n,split,turn,flush=True)
                subprocess.run([sys.executable,'-B',str(p/'measure.py'),'--src',str(src),'--build',str(out/v),'--test','History','--cases',workload,'--size',str(n),'--samples',str(count),'--variant',v,'--round',str(turn),'--output',str(out/'results.jsonl')],env=dict(os.environ,TOSUB2_AUDIT_HISTORY_SPLIT=str(split)),cwd=src,check=True)
if __name__=='__main__':main()
