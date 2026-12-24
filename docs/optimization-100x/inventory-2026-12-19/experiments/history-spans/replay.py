"""Check stored measurements without starting a server or rebuilding any Go binary.

Optionally supply a reconstructed stage46 tree to re-apply patches under
a temporary path and compare every edited source to its recorded hash.
"""
import argparse,csv,hashlib,json,re,shutil,subprocess,sys,tempfile
from pathlib import Path
from results import series

ROOT=Path(__file__).resolve().parent
PLANS={'first':['base','stable'],'second':['base','fixed','extra'],
       'third':['base','extra','compact'],'fourth':['base','extra','sparse']}
ADJACENT=['EdgeOrder','EqualTimes','ConcurrentReadersAndReplacement','RechecksSelectionBeforeProjection',
          'FallbackObservesOnePublication','FallbackWaitCancellation','FallbackRejectsContinuousChanges',
          'FallbackRestoredDirectoryTime']
FULL=['RangePages','RangeFootprint','RangeDensityTransitions','RangeMixedDensities','PartialOrderPrepend',
      'PartialOrderQueries','TimeBlockEquivalence','CombinedUsesValidatedTargetOrders','BudgetAndUnretainedGroups',
      'OversizePageTransitions','LargeHeadUsesTraversalPositions','StreamOrder','WorkingSet']


def check(value,label):
    if not value: raise ValueError(label)


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def tests(path,names):
    data=path.read_text()
    check('FAIL' not in data and 'SKIP' not in data and 'DATA RACE' not in data and data.rstrip().endswith('PASS'),path.name)
    passed=re.findall('^--- PASS: TestRunHistory([^ ]+) ',data,re.M)
    check(len(set(passed))==len(passed) and set(names).issubset(passed),(path.name,passed))
    return len(passed)


def rebuild(src,variant,files,work):
    part=Path('internal/replenish')
    dest=work/variant
    (dest/part).mkdir(parents=True)
    for name in files:
        check(name==Path(name).name and name.endswith('.go'),'bad file name')
        if (src/part/name).exists():shutil.copyfile(src/part/name,dest/part/name)
    subprocess.run(['patch','-s','-p1','-i',str(ROOT/(variant+'.patch'))],cwd=dest,check=True)
    check({k.name:sha(k) for k in (dest/part).iterdir()}==files,'source record '+variant)


def verify(root,work,src):
    checked={}
    windows=[]
    args=[]
    test_count=0
    def timed(path,label):
        raw=[json.loads(line) for line in path.read_text().splitlines()]
        rows=list(series(raw,label))
        for row in raw:
            if row['case']=='history.first':windows.append([row['start'],0])
            windows[-1][1]+=row['elapsed_ns']/1e9
        args.extend(['--'+label,str(path)])
        return rows
    allrows=[]
    for n,(label,variants) in enumerate(PLANS.items(),1):
        base=root/('series'+str(n))
        meta=json.loads((base/'manifest.json').read_text())
        check(set(meta)==set(variants),'program set')
        for v in variants:
            check(re.fullmatch('[0-9a-f]{64}',meta[v]['binary_sha256']),'bad program hash')
            files=meta[v]['edited_files']
            check(bool(files)==(v!='base'),'empty patch')
            check(checked.setdefault(v,meta[v])==meta[v],'program changed '+v)
            test_count+=tests(base/(v+'-tests.txt'),FULL)
        allrows+=timed(base/'results.jsonl',label)
    for v,meta in checked.items():
        if v!='base' and src:rebuild(src,v,meta['edited_files'],work)
        if v!='stable':test_count+=tests(root/'adjacent'/(v+'.txt'),ADJACENT)
    for name in ('edges','sparse_edges'):
        rows=timed(root/name/'results.jsonl',name)
        check(len(rows)==4,'edge coverage')
        allrows+=rows
        trace=json.loads((root/name/'programs.json').read_text())
        wanted=['base','extra' if name=='edges' else 'sparse']
        check(trace==[[i,v,checked[v]['binary_sha256']] for i in range(1,5) for v in
                      (wanted if i in (1,4) else list(reversed(wanted)))],'edge binaries or order')
    ordered=sorted(windows)
    check(len(allrows)==128 and len(ordered)==78,'timing coverage')
    for (orig,sec),(next_start,_) in zip(ordered,ordered[1:]):
        check(orig+sec<=next_start,'overlapping measurement windows')
    cmd=[sys.executable,'-B','-O']
    dest=work/'summary.csv'
    subprocess.run(cmd+[str(root/'results.py'),*args,'--output',str(dest)],check=True,stdout=subprocess.DEVNULL)
    check(dest.read_bytes()==(root/'summary.csv').read_bytes(),'timings changed')
    for n,variants in [(3,['base','fixed','extra','compact']),(4,['base','extra','sparse'])]:
        folder=root/('counts'+str(n))
        subprocess.run(cmd+[str(root/'count.py'),'--replay',str(folder)],check=True)
        raw=[json.loads(line) for line in (folder/'counts.jsonl').read_text().splitlines()]
        check([row['variant'] for row in raw]==4*variants,'body workload')
        for row in raw:
            extra={k:v for k,v in row['sources'].items() if k not in ('storage.go','zz_count_shared_test.go','zz_count_history_test.go')}
            check(extra==checked[row['variant']]['edited_files'],'wrong body overlay')
    paths=[root/n/'counts.csv' for n in ('counts3','counts4')]
    a,b=[[line for line in csv.DictReader(path.read_text().splitlines()) if line['variant'] in ('base','extra')] for path in paths]
    check(len(a)==152 and a==b,'common page counters')
    for last in ('780','1'):
        for mode in ('base','stable','fixed6','remainder','distinct','sparse'):
            body=(root/'donor'/last/(mode+'.txt')).read_text()
            check('--- PASS: TestAuditRangeDonorEviction ' in body and '--- FAIL' not in body and 'SKIP' not in body,mode)
            for i in (1,2):
                check(f'after-{i}-candidates g0=0 g1={1017 if mode=="stable" else 0} g2=0' in body,'donor '+mode)
    diagnostic=(root/'diagnostic.txt').read_text()
    for term in ['selected_retried=true','range_retried=true','--- PASS: TestRunHistoryRangePages ']:
        check(diagnostic.count(term)==3,'diagnostic checks')
    print(len(ordered),'programs,',len(allrows),'summary rows,',test_count,'passed top-level test invocations')
    for source,result in [('slots.py','slots.txt'),('check.py','arithmetic.txt'),('simulate.py','simulation.csv'),('distinct_model.py','distinct_model.csv')]:
        check(subprocess.check_output(cmd+[str(root/source)])==(root/result).read_bytes(),source)
    print('models match, donor tests and source digests verified' if src else 'models and donor tests match')


if __name__=='__main__':
    ap=argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--src',type=Path)
    args=ap.parse_args()
    with tempfile.TemporaryDirectory() as tmp: verify(ROOT,Path(tmp),args.src)
