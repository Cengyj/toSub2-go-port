"""Check layouts and pair order, then summarize complete local history runs."""
from pathlib import Path
from collections import defaultdict
import csv,json,argparse,math

def require(value,reason):
    if not value: raise ValueError(reason)

def plan(name):
    if name in ('edges','sparse_edges'):
        trial='extra' if name=='edges' else 'sparse'
        for turn in range(1,5):
            for label in (['base',trial] if turn in (1,4) else [trial,'base']):
                for case in ('history.first','history.last'):
                    yield 200000,False,turn,label,case,10
        return
    modes={'first':['base','stable'],'second':['base','fixed','extra'],
           'third':['base','extra','compact'],'fourth':['base','extra','sparse']}[name]
    sizes=[(100000,False,5),(100000,True,5)]
    cases=['history.first','history.deep','history.append']
    if name!='first':
        sizes.append((200000,False,3))
        cases.insert(1,'history.last')
    for turn in (1,2):
        for n,split,count in sizes:
            for label in modes if turn==1 else reversed(modes):
                for case in cases:yield n,split,turn,label,case,count

def series(lines,name):
    groups=defaultdict(list)
    sizes=list(plan(name))
    require(len(sizes)==len(lines),'incomplete or duplicated measurements')
    last=0
    elapsed=0
    for expected,data in zip(sizes,lines):
        n,split,turn,label,case,count=expected
        sampled=data['ns']
        actual=(data['size'],data['split'],data['round'],data['variant'],data['case'],len(sampled))
        require(expected==actual,(expected,actual))
        require(data['test']=='History' and data['procs']=='4' and data['body_bytes']==0,'wrong test or settings')
        require(all(type(v) is int and v>0 for v in sampled) and data['elapsed_ns']>=sum(sampled),'incomplete wall timing')
        require(all(type(data[k]) is int and data[k]>=0 for k in ('gc','user_ns','system_ns','gc_pause_ns','heap_before','heap_after','allocs','alloc_bytes','maxrss')),'resource counter')
        require(all(data['end'][k]>=data['begin'][k]>=0 for k in ('disk_read','disk_write')),'negative I/O')
        if case=='history.first':
            require(data['start']>=last+elapsed/1e9,'process order')
            last=data['start'];elapsed=0
        require(last==data['start'],'process mismatch')
        elapsed+=data['elapsed_ns']
        groups[n,split,case,label].append(data)
    def metrics(rows):
        ns=sorted(t for a in rows for t in a['ns'])
        k=len(ns)
        ms=[s['elapsed_ns']/1e6 for s in rows]
        # Preserve the original addition order across Python 3.12's sum change.
        elapsed_ms=0.0
        for value in ms:
            elapsed_ms+=value
        def avg(name):
            return sum(s[name] for s in rows)/k
        def dio(name):
            return sum(s['end'][name]-s['begin'][name] for s in rows)/k
        rounds={f'round{i+1}_ms_op':(v/len(rows[i]['ns']) if i<len(rows) else '') for i,v in
                enumerate(ms+[None]*(4-len(ms)))}
        return dict(samples=k,p50_ms=ns[math.ceil(.50*k)-1]/1e6,p95_ms=ns[math.ceil(.95*k)-1]/1e6,
            p99_ms=ns[math.ceil(.99*k)-1]/1e6,wall_ms_op=elapsed_ms/k,ops_s=k*1000/elapsed_ms,
            **rounds,cpu_ms_op=(avg('user_ns')+avg('system_ns'))/1e6,
            allocation_B_op=avg('alloc_bytes'),allocs_op=avg('allocs'),gc_op=avg('gc'),gc_pause_ns_op=avg('gc_pause_ns'),
            heap_after_B=max(s['heap_after'] for s in rows),maxrss_B=max(s['maxrss'] for s in rows),
            disk_read_B_op=dio('disk_read'),disk_write_B_op=dio('disk_write'))
    for (n,split,case,mode),rows in groups.items():
        base=groups[n,split,case,'base']
        vals=metrics(rows)
        wins=sum(a['elapsed_ns']<b['elapsed_ns'] for a,b in zip(rows,base))
        yield dict(series=name,size=n,targets=1+int(split),case=case,variant=mode,
                   **vals,relative_throughput=vals['ops_s']/metrics(base)['ops_s'],faster_rounds=wins)

def main():
    ap=argparse.ArgumentParser(description=__doc__)
    groups=['first','second','third','fourth','edges','sparse_edges']
    for name in groups:ap.add_argument('--'+name,type=Path)
    ap.add_argument('--output',type=Path,required=True)
    args=ap.parse_args()
    rows=[]
    for name in groups:
        path=getattr(args,name)
        if path:rows.extend(series([json.loads(x) for x in path.read_text().splitlines()],name))
    require(rows,'supply one or more series')
    with args.output.open('x',newline='') as f:
        out=csv.DictWriter(f,fieldnames=rows[0])
        out.writeheader()
        out.writerows(rows)
    for row in rows:
        if row['case']=='history.deep' or row['series'].endswith('edges'):
            print('{series} {case} {size} {targets} target(s) {variant} {wall_ms_op:.3f}ms/op {cpu_ms_op:.3f}ms CPU {relative_throughput:.3f}x {faster_rounds} wins'.format(**row))

if __name__=='__main__':main()
