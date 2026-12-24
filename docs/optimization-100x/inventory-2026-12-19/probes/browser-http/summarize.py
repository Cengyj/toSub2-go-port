#!/usr/bin/env python3
"""Validate both sides of every requested visit and tabulate raw observations."""
import argparse
import csv
import json
import re
from collections import Counter, defaultdict
from pathlib import Path

ACTIONS = 'search detail close runs expand policy stock'.split()
API_ACTIONS = {'navigation':['bootstrap','stock'], 'search':['search'], 'detail':['detail'],
               'runs':['runs'], 'policy':['automatic','policy'], 'stock':['stock']}
COMPARABLE = set('stock search detail runs automatic policy'.split())

def check(ok, message):
    if not ok:
        raise ValueError(message)

def natural(value):
    return type(value) is int and value >= 0

def csv_file(path, rows):
    with path.open('w', encoding='utf-8-sig', newline='') as handle:
        writer=csv.DictWriter(handle, fieldnames=list(dict.fromkeys(k for r in rows for k in r)))
        writer.writeheader()
        writer.writerows(rows)

def quantiles(values):
    values=sorted(values)
    return {f'p{p}_ms':values[(len(values)*p+99)//100-1]/1000 for p in (50,95,99)} if values else {}

def summarize(rows, out):
    check(rows, 'no browser visits')
    first=rows[0]
    plan={k:first[k] for k in ('cycles','rounds','sizes','procs')}
    sizes,cycles,rounds=plan['sizes'],plan['cycles'],plan['rounds']
    check(len(set(sizes))==len(sizes) and set(sizes)<=set([100,1000,10000,100000])
          and 1<=cycles<=20 and 1<=rounds<=50 and plan['procs']==3, 'invalid plan')
    order=[(n,t,s) for n in sizes for t in range(1,rounds+1)
           for s in (('before','after') if t%2 else ('after','before'))]
    check([(r['n'],r['turn'],r['side']) for r in rows]==order, 'missing, repeated or reordered visit')
    signatures={}
    traffic=[]
    visits=[]
    samples=defaultdict(list)
    body_sizes=defaultdict(set)
    pattern=[(-1,'navigation')]+[(i,k) for i in range(cycles) for k in ACTIONS]
    for row in rows:
        check(all(row[k]==v for k,v in plan.items()), 'different requested plan')
        n,side,turn=row['n'],row['side'],row['turn']
        keys=dict(n=n,side=side,turn=turn)
        rec=row['receipt']
        hashes=row['hashes']
        check(all(re.fullmatch('[0-9a-f]{64}',h) for h in hashes.values())
              and all(hashes[k]==first['hashes'][k] for k in ('driver.js','shared.go','seed.go','console_http.gotxt','visit.gotxt','run.py'))
              and hashes==signatures.setdefault(side,hashes),'binary or probe changed during comparison')
        check(rec['n']==n and rec['cycles']==cycles and row['remote_calls']==0,'fixture mismatch')
        stats={k:row[k] for k in ['browser_wall_ms','go_cpu_ns','go_alloc_bytes','go_allocations',
               'go_gc','go_maxrss_bytes','children_cpu_ns','children_maxrss_bytes']}
        check(all(natural(v) for v in stats.values()),'invalid process counters')
        steps=rec['steps']
        success=rec['outcome']=='ok'
        check(success or rec['outcome']=='ui_timeout','driver failure or no verified application timeout')
        check(steps and [(s['cycle'],s['name']) for s in steps]==pattern[:len(steps)]
              and (not success or len(steps)==len(pattern)), 'action order')
        need=Counter()
        totals=Counter()
        responses=Counter()
        groups=defaultdict(Counter)
        for event in row['requests']:
            name=event['route']
            check(natural(event['bytes']) and natural(event['handler_ns'])
                  and type(event['api']) is bool and type(event['canceled']) is bool,'bad request')
            check(event['api']==(name not in {'html','app_js','app_css','driver','favicon'}),'invalid scope')
            stat=groups[name]
            stat['requests']+=1
            stat['body_B']+=event['bytes']
            stat['handler_ns']+=event['handler_ns']
            stat['canceled']+=event['canceled']
            stat['not_modified']+=event['status']==304
            if event['canceled']:
                continue
            if event['status']==304:
                check(event['bytes']==0 and event['api'],'bad conditional response')
            elif name=='favicon':
                check(event['status']==204,'bad icon status')
            else:
                check(event['status']==200 and event['bytes']>0,'incomplete response')
                responses[name]+=1
                if name in COMPARABLE:
                    body_sizes[n,name].add(event['bytes'])
        check(all(responses[k]==1 for k in ('html','driver','app_js','app_css')) and responses['bootstrap']>=1,
              'incomplete browser startup')
        prev=0
        for i,step in enumerate(steps):
            cycle,name=step['cycle'],step['name']
            phase='cold' if cycle<0 else ('first' if cycle==0 else 'warm')
            check(all(natural(step[k]) for k in ('start_us','api_requests','api_bytes'))
                  and step['start_us']+1>=prev and (i or step['start_us']==0),'clock or browser traffic')
            totals['client_api_requests']+=step['api_requests']
            totals['client_api_B']+=step['api_bytes']
            if not success and i==len(steps)-1:
                check(natural(step['failed_us']) and 'ready_us' not in step and 'frame_us' not in step,
                      'failed action must not be a completed latency')
                break
            check(all(natural(step[k]) for k in ('ready_us','frame_us'))
                  and step['ready_us']<=step['frame_us'] and 'failed_us' not in step,'bad action latency')
            prev=step['start_us']+step['frame_us']
            need.update(API_ACTIONS.get(name,[]))
            for clock in ('ready_us','frame_us'):
                samples[n,side,phase,name,clock].append(step[clock])
                if name=='stock':
                    start=steps[i-len(ACTIONS)+1]['start_us']
                    end=step['start_us']+step[clock]
                    samples[n,side,phase,'sequence',clock].append(end-start)
                    if cycle==0:
                        samples[n,side,'cold','visit',clock].append(end)
        check(all(responses[k]>=v for k,v in need.items()), 'missing authenticated 200 response for successful action')
        for name,counts in sorted(groups.items()):
            traffic.append(dict(**keys,route=name,**counts))
        api=[event for event in row['requests'] if event['api']]
        visits.append(dict(**keys,started=row['started'],outcome=rec['outcome'],
                 failed_action='' if success else steps[-1]['name'],failed_ms='' if success else steps[-1]['failed_us']/1000,
                 completed_cycles=sum(s['name']=='stock' and 'ready_us' in s for s in steps),
                 server_api_requests=len(api),server_api_B=sum(e['bytes'] for e in api),
                 canceled_requests=sum(e['canceled'] for e in api),**totals,**stats))
    check(all(len(values)==1 for values in body_sizes.values()),'different full JSON body size for a fixed synthetic route')
    metrics=[]
    for n in sizes:
        for phase,names,repeats in [('cold',['navigation','visit'],1),('first',ACTIONS+['sequence'],1),
                                    ('warm',ACTIONS+['sequence'],cycles-1)]:
            if not repeats:
                continue
            for name in names:
                for clock in ('ready_us','frame_us'):
                    item=dict(n=n,phase=phase,action=name,clock=clock,expected_per_side=rounds*repeats)
                    complete=True
                    for side in ('before','after'):
                        times=samples[n,side,phase,name,clock]
                        item['count_'+side]=len(times)
                        complete=complete and len(times)==rounds*repeats
                        item.update({k+'_'+side:v for k,v in quantiles(times).items()})
                    item['complete']=complete
                    if complete and item['p50_ms_after']:
                        item['p50_speedup']=item['p50_ms_before']/item['p50_ms_after']
                    metrics.append(item)
    csv_file(out/'latency.csv',metrics)
    csv_file(out/'requests.csv',traffic)
    csv_file(out/'visits.csv',visits)

if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('source',type=Path)
    parser.add_argument('out',type=Path)
    args=parser.parse_args()
    args.out.mkdir(parents=True,exist_ok=True)
    summarize([json.loads(line) for line in args.source.read_text().splitlines()],args.out)
