import csv,json,math
from pathlib import Path
D=Path(__file__).resolve().parent
text=(D/'observations.txt').read_text()
assert '--- PASS: TestHTTPListOverlap' in text
raw=[json.loads(s[7:]) for s in text.splitlines() if s.startswith('RESULT ')]
assert len(raw)==96
def pct(a,q):return round(sorted(a)[math.ceil(len(a)*q/100)-1]/1e6,5) if a else ''
def summarize(group):
    arrays={k:sum((s[k] for s in group),[]) for k in ('groups','responses','gaps','scans')}
    totals={k:sum(s[k] for s in group) for k in ('wall','cpu','body','bytes','allocs','gc')}
    n=len(arrays['responses'])
    g=len(arrays['groups'])
    k=group[0]
    expected=1 if k['us']==-1 else 3
    assert n==g*expected
    assert len(arrays['gaps'])==g*(expected-1)
    assert (totals['body']==0)==k['prior']
    if not k['candidate']:assert sum(arrays['scans'])==n
    result=dict(response=304 if k['prior'] else 200,us=k['us'],candidate=int(k['candidate']),run='all' if len(group)>1 else k['pass'],
        waves=g,calls=n,scans=sum(arrays['scans']),full_shares=arrays['scans'].count(1) if expected==3 else 0,partial_shares=arrays['scans'].count(2),
        calls_s=round(n*1e9/totals['wall'],5),wall_ms=round(totals['wall']/1e6,5),cpu_ms=round(totals['cpu']/1e6,5),
        cpu_ms_call=round(totals['cpu']/1e6/n,5),alloc_bytes=totals['bytes'],bytes_call=round(totals['bytes']/n,2),allocs=totals['allocs'],allocs_call=round(totals['allocs']/n,3),
        body=totals['body'],gc=totals['gc'])
    for k in ('responses','groups','gaps'):
        for q in (50,95,99):result[f'{k}_p{q}_ms']=pct(arrays[k],q)
    return result
table=[]
for prior in (False,True):
    for gap in (-1,0,200,2000,5000,15000):
        points=[]
        for candidate in (False,True):
            samples=[d for d in raw if d['us']==gap and d['candidate']==candidate and d['prior']==prior]
            assert len(samples)==4
            results=[summarize(samples)]+[summarize([s]) for s in samples]
            table.extend(results)
            points.append(results)
        old,new=points[0][0],points[1][0]
        assert old['body']==new['body']
        print('status',304 if prior else 200,'us',gap,'ratios',','.join('%.3f'%(b['calls_s']/a['calls_s']) for a,b in zip(*points)))
        for k in ('calls_s','scans','responses_p50_ms','responses_p95_ms','responses_p99_ms','gaps_p50_ms','cpu_ms_call','bytes_call','allocs_call'):
            print('  ',k,old[k],'->',new[k])
with (D/'summary.csv').open('w') as fp:
    w=csv.DictWriter(fp,fieldnames=list(table[0]))
    w.writeheader()
    w.writerows(table)
