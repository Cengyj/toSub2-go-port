#!/usr/bin/env python3
"""Validate and summarize serial inventory probes from runs/ or raw.jsonl[.gz]."""
import argparse
import csv
import gzip
import hashlib
import json
import math
import os
import re
import statistics
from collections import defaultdict
from pathlib import Path
from matrix import matrix, selected
from measure import TESTS

SIDES = ('before', 'after')
TARGETS = ('cpa', 'sub2api')
ACTIONS = set('mount page input search reset select manualOpen manualClose policy editor edit discard stock'.split())
LIFE = {'life.'+x for x in 'switch import replay duplicate pause activate download remove restore manual cpa unknown restart'.split()}
COMMON = set('group test variant size round split procs start load binary_sha256'.split())
COUNTERS = set('elapsed_ns body_bytes alloc_bytes allocs gc gc_pause_ns heap_before heap_after user_ns system_ns maxrss voluntary_switches involuntary_switches'.split())
MEM = {'rss', 'footprint'}
IO = {'disk_read', 'disk_write'}
RANK_NS = ('p50_ns','p95_ns','p99_ns')
TOTALS = ('cpu_ns_total','alloc_B_total','allocations_total','elapsed_ns_total')


BODY_GROUPS = {"api", "flow", "beyond", "poll", "poll-large", "remote", "recent", "life"}


def csv_digests(folder, names):
    return {name: hashlib.sha256((folder/name).read_bytes()).hexdigest() for name in names}


def has_body(group, case):
    # Every probe returns a counter. Only some actually measure a payload.
    return group in BODY_GROUPS or (group == "bound" and case.endswith(".status"))


def check(ok, message):
    if not ok:
        raise ValueError(message)


def integers(items):
    return all(type(x) is int and x >= 0 for x in items)


def series(values, n):
    return isinstance(values, list) and len(values) == n and integers(values)


def rank(values, p):
    return sorted(values)[(len(values)*p+99)//100-1]


def display(value):
    if not isinstance(value,float):
        return value
    label = format(value,'.15g')
    if label in ('1','100') and value!=float(label):
        return repr(value)
    return label


def csv_file(path, rows):
    if not rows:
        # Avoid leaving a previous report's results when reusing an output folder.
        if path.is_file():
            path.unlink()
        return
    cols = list(dict.fromkeys(k for row in rows for k in row))
    with path.open('w', encoding='utf-8-sig', newline='') as f:
        w = csv.DictWriter(f, fieldnames=cols)
        w.writeheader()
        for row in rows:
            w.writerow({k:display(v) for k,v in row.items()})


def filename(meta):
    g, _, _, n, _, turn, side = meta
    return f'{g}-{n}-{turn:02}-{side}.jsonl'


def index(rows):
    files = {}
    for meta in rows:
        name = filename(meta)
        check(name not in files, 'duplicate process in matrix')
        files[name] = meta
    return files


PLAN = index(matrix())
TURNS = defaultdict(set)
for g, _, _, n, _, turn, side in PLAN.values():
    TURNS[g,n,side].add(turn)


def select_plan(args):
    plan = index(selected(args))
    check(plan, 'selection has no matching processes')
    for field, col in [('groups',0), ('sizes',3), ('rounds',5)]:
        spec = getattr(args,field)
        if spec:
            requested = spec.split(',')
            check(len(set(requested)) == len(requested) and set(requested) == {str(r[col]) for r in plan.values()},
                  'duplicate or unmatched --'+field)
    return plan


def check_ui(v, n, count):
    check(set(v) == set('failed n samples ready_us frame_us requests policy_options policy_nodes browser_wall_ms children_cpu_ns children_max_rss'.split()), 'browser fields')
    check(integers(x for k,x in v.items() if k not in ('ready_us','frame_us','requests')) and
          (v['failed'],v['n'],v['samples']) == (0,n,count) and v['policy_nodes']>0, 'browser state')
    req = v['requests']
    check(set(req) <= set('bootstrap items target automatic accounts settings insights'.split()) and integers(req.values()) and
          req['bootstrap']==1 and req['items']>=1 and req['target']>=count and req['automatic']>=1, 'browser requests')
    check(set(v['ready_us']) == set(v['frame_us']) == ACTIONS, 'browser actions')
    for name in ACTIONS:
        ready, frame = v['ready_us'][name], v['frame_us'][name]
        times = 1 if name=='mount' else count
        check(series(ready,times) and series(frame,times) and all(x<=y<=30000000 for x,y in zip(ready,frame)), 'browser timing')


def check_life(v, metric, n, count):
    case = v['case']
    check(set(v) == set('case cpa_checks cpa_lists cpa_posts remote_request_bytes remote_requests remote_response_bytes request_bytes requests response_bytes samples sub2_posts'.split()) and
          integers(x for k,x in v.items() if k!='case'), 'lifecycle fields')
    requests = {'life.switch':2,'life.download':2*n,'life.manual':3,'life.cpa':3,'life.unknown':3,'life.restart':n+5}.get(case,1)
    sub = {'life.manual':n,'life.unknown':2 if n>=3 else 1}.get(case,0)
    cpa = int(case=='life.cpa')
    check(v['samples']==count and v['requests']==count*requests and v['response_bytes']==metric['body_bytes'], 'lifecycle local traffic')
    check(v['sub2_posts']==sub*count and v['cpa_checks']==v['cpa_posts']==n*cpa*count and v['cpa_lists']==cpa*count and
          v['remote_requests']==(sub+cpa*(2*n+1))*count, 'lifecycle remote traffic')
    if not v['remote_requests']:
        check(v['remote_request_bytes']==v['remote_response_bytes']==0, 'unexpected remote traffic')


def check_remote(v, metrics, n, count, limited):
    keys = set('case target n samples limit_rows outcome requests list_requests readonly_forwards mutations request_body_bytes response_body_bytes transport dials accepted_connections peak_concurrent peak_by_sample observe_ns'.split())
    dates = {'row_stamp_span_ns','oldest_row_age_at_return_ns'}
    if not limited:
        keys.update(dates)
    numeric = keys - dates - {'case','target','outcome','transport','peak_by_sample','observe_ns'}
    check(set(v)==keys and integers(v[k] for k in numeric) and v['case']=='remote.'+v['target'] and
          v['n']==n and v['samples']==count and v['limit_rows']==100000 and v['transport']=='net.Pipe/http1.1', 'remote fields')
    cpa = v['target']=='cpa' and not limited
    pages = count*(1 if limited else (n+99)//100)
    reads = n*count if cpa else 0
    check(v['mutations']==0 and v['list_requests']==pages and v['readonly_forwards']==reads and
          v['requests']==v['dials']==v['accepted_connections']==pages+reads, 'remote traffic')
    peaks = v['peak_by_sample']
    check(series(peaks,count) and min(peaks)>=1 and max(peaks)==v['peak_concurrent']<=(4 if cpa else 1) and
          series(v['observe_ns'],count), 'remote concurrency or sample count')
    if limited:
        check(v['outcome']=='ErrIncomplete', 'missing limit rejection')
    else:
        metric = metrics[v['case']]
        check(v['outcome']=='complete' and v['response_body_bytes']==metric['body_bytes'] and
              all(series(v[k],count) for k in dates) and all(a<=b for a,b in zip(v['observe_ns'],metric['ns'])), 'remote observation')


def expected_run(meta, seed_limit=False):
    g, _, cases, n, _, _, side = meta
    want = set(cases.split(',')) if cases else set()
    expected = set()
    if g=='guard':
        want = {'guard.hit','guard.miss','guard.refresh'}
    elif g=='life':
        want = LIFE
        expected = {('AUDITHTTP',c) for c in LIFE}
    elif g in ('remote','remote-limit'):
        want = {'remote.'+x for x in TARGETS} if g=='remote' else set()
        expected = {('AUDITHTTP',t) for t in TARGETS}
        if g=='remote-limit':
            expected |= {('AUDITLIMIT',t) for t in TARGETS}
    elif g=='ui':
        expected = {('AUDITBROWSER','')}
    elif g in ('poll','poll-large','recent'):
        want = {'recent.open','recent.stable'} if g=='recent' else {'poll.open','poll.stable'}
        expected = {('AUDITHTTP','')}
    elif g=='bound':
        want = {'boundary.encode','boundary.cpa.encode'}
        if n!=100000 or side!='before':
            want |= {'boundary.status','boundary.cpa.status'}
        expected = {('AUDITLIMIT',t) for t in TARGETS}
    elif g=='restore' and n==100000 and seed_limit:
        want = set()
        expected = {('AUDITLIMIT','jobs.restore')}
    return want,expected


def check_run(rows, meta):
    g, test, cases, n, count, turn, side = meta
    check(rows, 'empty process')
    metrics, receipts = {}, {}
    first = rows[0]
    for r in rows:
        check((r['group'],r['test'],r['size'],r['round'],r['variant'])==(g,test,n,turn,side) and
              r['split'] is (g=='split') and r['procs']=='4' and integers([r['size'],r['round']]), 'process metadata')
        check(re.fullmatch('[0-9a-f]{64}',r['binary_sha256']) and all(r[k]==first[k] for k in COMMON), 'binary or process identity')
        check(isinstance(r['load'],list) and len(r['load'])==3 and all(type(x) in (int,float) and math.isfinite(x) and x>=0 for x in [r['start'],*r['load']]), 'load or start time')
        if 'ns' in r:
            case = r['case']
            check(set(r)==COMMON|COUNTERS|{'case','ns','begin','end'} and case not in metrics, 'duplicate metric or unexpected fields')
            check(integers(r[k] for k in COUNTERS) and series(r['ns'],count) and 0<r['elapsed_ns'] and
                  sum(r['ns'])<=r['elapsed_ns'], 'latency, sample count or counters')
            if not has_body(g, case):
                check(r['body_bytes']==0, 'payload recorded outside the instrumented cases')
            if g in ('flow','beyond'):
                check(min(r['ns'])>0 and r['body_bytes']>0, 'empty HTTP workflow timing or response')
            for tag in ('begin','end'):
                check(set(r[tag]) in (set(),IO,IO|MEM) and integers(r[tag].values()), 'process counters')
            check(not r['begin'] or not r['end'] or r['begin'].keys()==r['end'].keys(), 'inconsistent resource units')
            check(all(r['end'][k]>=r['begin'][k] for k in IO & r['begin'].keys() & r['end'].keys()), 'decreasing disk counters')
            metrics[case] = r
        else:
            check(set(r)==COMMON|{'kind','values'} and isinstance(r['values'],dict), 'unexpected receipt fields')
            v = r['values']
            key = r['kind'], v.get('target',v.get('case',''))
            check(key not in receipts, 'duplicate receipt')
            receipts[key] = v
    want,expected = expected_run(meta,seed_limit=not metrics)
    check(set(metrics)==want and set(receipts)==expected, 'missing or unexpected metric/receipt')
    for (kind,tag),v in receipts.items():
        if g=='ui':
            check_ui(v,n,count)
        elif g=='life':
            check_life(v,metrics[tag],n,count)
        elif g in ('remote','remote-limit'):
            check_remote(v,metrics,n,count,g=='remote-limit')
            if kind=='AUDITLIMIT':
                check(v==receipts['AUDITHTTP',tag], 'remote limit and traffic receipts disagree')
        elif g in ('poll','poll-large','recent'):
            prefix = 'recent.' if g=='recent' else 'poll.'
            check(set(v)=={'initial','changed','observations','requests','status304'} and integers(v.values()) and
                  v['initial']>0 and v['changed']>0 and v['observations']==(0 if g=='recent' else 2) and v['requests']==2*count+2 and
                  v['status304']==(0 if side=='before' else count) and metrics[prefix+'open']['body_bytes']>0 and
                  (metrics[prefix+'stable']['body_bytes']==0)==(side=='after'), 'polling response or traffic')
        elif g=='bound':
            err = side=='before' and n==100000
            prefix = 'boundary.cpa.' if tag=='cpa' else 'boundary.'
            check(set(v)==set('target n limit_bytes plain_bytes stored_bytes status_bytes outcome'.split()) and
                  integers(x for k,x in v.items() if k not in ('target','outcome')) and v['n']==n and
                  v['limit_bytes']==32<<20 and v['plain_bytes']>0 and metrics[prefix+'encode']['body_bytes']==0, 'boundary dimensions')
            if err:
                check(v['outcome']=='ErrWrite' and v['plain_bytes']>v['limit_bytes'] and v['stored_bytes']==v['status_bytes']==0, 'boundary rejection')
            else:
                check(v['outcome']=='saved' and 0<v['stored_bytes']<=v['limit_bytes'] and
                      0<v['status_bytes']*count==metrics[prefix+'status']['body_bytes'], 'boundary persistence or body length')
        elif g=='restore':
            check(integers((v['size'],v['limit_bytes'])) and v==dict(case='jobs.restore',size=n,limit_bytes=256<<20,stage='seed'), 'restore seed boundary')


def unique_keys(pairs):
    result = dict(pairs)
    check(len(result)==len(pairs), 'duplicate JSON key')
    return result


def read_rows(path, partial=False, plan=None):
    # Directory and archive follow the same validation path. --partial permits
    # absent processes, never half a process, missing cases or duplicate samples.
    plan = PLAN if plan is None else plan
    grouped = defaultdict(list)
    def load(f, name=None):
        for line in f:
            try:
                r = json.loads(line, object_pairs_hook=unique_keys)
                key = (r['group'],None,None,r['size'],None,r['round'],r['variant'])
                file = filename(key)
            except (TypeError, ValueError, KeyError, OverflowError):
                raise ValueError('invalid JSON or metadata') from None
            check(file in PLAN and (not name or file==name), 'unknown or misfiled process')
            if file in plan:
                grouped[file].append(r)
    if path.is_file():
        open_file = gzip.open if path.suffix=='.gz' else open
        with open_file(path,'rt',encoding='utf-8') as f:
            load(f)
    else:
        check(path.is_dir(), 'input path unavailable')
        check(all(x.name in PLAN for x in path.glob('*.jsonl')), 'unknown run file')
        for name in plan:
            file = path/name
            if file.is_file():
                with file.open(encoding='utf-8') as f:
                    load(f,name)
                check(name in grouped, 'empty '+name)
    values = []
    for name,meta in plan.items():
        if name not in grouped:
            check(partial, 'missing '+name)
            continue
        try:
            check_run(grouped[name],meta)
        except ValueError as e:
            raise ValueError(name+' '+str(e)) from None
        except (TypeError, KeyError, IndexError, AttributeError, OverflowError):
            raise ValueError(name+' malformed fields') from None
        values.extend(grouped[name])
    check(values, 'no selected records')
    check_processes(coverage(values,plan), allow_subset=True)
    return values


def by_case(row):
    return row['group'],row['case'],row['size']


def key_fields(key):
    return dict(zip(('group','case','size'),key))


def result(g,n,side):
    if g=='remote-limit':
        return 'ErrIncomplete'
    if g=='bound':
        return 'ErrWrite' if n==100000 and side=='before' else 'saved'
    if g=='poll-large':
        return 'after_only'
    return 'measured'


def scope_for(g,n,turns):
    if g in ('poll-large','remote-limit') or (g=='bound' and n==100000):
        return 'capacity_only'
    if not turns.get('before') or turns.get('before')!=turns.get('after'):
        return 'unpaired'
    if any(turns[side]!=TURNS[g,n,side] for side in SIDES):
        return 'incomplete'
    return 'paired'


def pair_meta(a,b,turn):
    order = 'before' if turn%2 else 'after'
    actual = 'before' if a['start']<b['start'] else 'after' if a['start']>b['start'] else 'unknown'
    return dict(planned_first=order,actual_first=actual,order_matches=actual==order,
                start_gap_s=abs(a['start']-b['start']),load_before=a['load'][0],load_after=b['load'][0])


def coverage(rows, plan):
    grouped = defaultdict(list)
    turns = defaultdict(lambda:defaultdict(set))
    for r in rows:
        key = r['group'], r['size']
        # Limit receipts have no timing. Browser actions are timed inside the receipt.
        if 'ns' in r or r.get('kind')=='AUDITBROWSER':
            turns[key][r['variant']].add(r['round'])
        grouped[key,r['round'],r['variant']].append(r)
    output = []
    for name,(g,test,cases,n,count,turn,side) in PLAN.items():
        key = g,n
        observed = grouped[key,turn,side]
        state = 'outside_selection' if name not in plan else 'recorded' if observed else 'missing'
        row = dict(group=g,size=n,round=turn,variant=side,test=test,planned_per_case=count,planned_cases=cases or 'ui.*',
                   state=state,scope=scope_for(g,n,turns[key]) if name in plan else '')
        if observed:
            r = observed[0]
            outcome = result(g,n,side)
            if g=='restore' and 'kind' in r:
                outcome = 'seed_limit'
                row['scope'] = 'capacity_only'
            row.update(outcome=outcome,metrics=sum('ns' in x for x in observed),receipts=sum('kind' in x for x in observed),
                       binary_sha256=r['binary_sha256'],start_unix_s=r['start'],initial_load=r['load'][0])
            a,b = (grouped[key,turn,v] for v in SIDES)
            if a and b:
                row.update(pair_meta(a[0],b[0],turn))
        output.append(row)
    return output


def check_processes(processes, allow_subset=False):
    """A selected subset must use the same builds and AB/BA rules as a full report."""
    builds = defaultdict(set)
    pairs = defaultdict(list)
    count = 0
    for proc in processes:
        if proc['state'] != 'recorded':
            check(allow_subset and proc['state'] in ('missing','outside_selection'), 'incomplete release matrix')
            continue
        count += 1
        builds[proc['variant'], TESTS[proc['test']]].add(proc['binary_sha256'])
        start = float(proc['start_unix_s'])
        check(math.isfinite(start) and start >= 0, 'invalid process start')
        key = proc['group'], int(proc['size']), int(proc['round'])
        pairs[key].append((start, proc['variant']))
    for key, seen in builds.items():
        check(len(seen) == 1, f'mixed test binaries {key}')
    singles = ordered = 0
    for (group, size, turn), runs in pairs.items():
        if group == 'poll-large':
            check(len(runs) == 1 and runs[0][1] == 'after', 'unexpected capacity pair')
            singles += 1
            continue
        if len(runs) == 1 and allow_subset:
            continue
        expected = ['before','after'] if turn % 2 else ['after','before']
        actual = sorted(runs)
        check([side for _, side in actual] == expected and actual[0][0] < actual[1][0],
              f'pair order or start times {group}/{size}/{turn}')
        ordered += 1
    return dict(processes=count, ordered_pairs=ordered, after_only=singles,
                binaries={f'{v}/{p}': next(iter(builds[v,p])) for v,p in sorted(builds)})


def action_rows(rows):
    for r in rows:
        if 'ns' in r:
            yield r
        elif r['kind']=='AUDITBROWSER':
            v = r['values']
            for group in ('ready_us','frame_us'):
                for action,values in v[group].items():
                    yield dict(r,case='ui.'+group[:-3]+'.'+action,ns=[x*1000 for x in values])
        elif r['kind']=='AUDITHTTP' and r['group']=='remote':
            v = r['values']
            yield dict(r,case=v['case']+'.observe',ns=v['observe_ns'])


def maxrss_bytes(row):
    # The existing probes record platform-native Rusage.Maxrss. Darwin's
    # proc_pid_rusage has MEM+IO and bytes, Linux /proc/pid/io has IO and KiB.
    # With no process counters, units cannot be inferred from the archive.
    for phase in ('begin','end'):
        fields = set(row[phase])
        if fields==MEM|IO:
            return row['maxrss']
        if fields==IO:
            return row['maxrss']*1024


def calculate(rows):
    times = sorted(v for r in rows for v in r['ns'])
    count = len(times)
    def accum(key):
        return sum(r[key] for r in rows)
    def avg(key):
        return accum(key)/count
    def ms(key):
        return avg(key)/1e6
    p50,p95,p99 = (times[(count*p+99)//100-1] for p in (50,95,99))
    data = dict(samples=count,rounds=len(rows),p50_ms=p50/1e6,p95_ms=p95/1e6,p99_ms=p99/1e6,
                p50_ns=p50,p95_ns=p95,p99_ns=p99,min_ms=times[0]/1e6,max_ms=times[-1]/1e6,zero_ns=times.count(0),
                p95_rank_is_max=count<20,p99_rank_is_max=count<100,
                binary_count=len({r['binary_sha256'] for r in rows}),
                initial_load_min=min(r['load'][0] for r in rows),initial_load_max=max(r['load'][0] for r in rows))
    if 'elapsed_ns' not in rows[0]:
        # Neither browser actions nor nested adapter observations are load tests.
        data.update(timing='latency_only',sum_latency_s=sum(times)/1e9)
        return data
    elapsed = accum('elapsed_ns')
    cpu = accum('user_ns')+accum('system_ns')
    data.update(timing='timed_loop',elapsed_s=elapsed/1e9,ops_s=count*1e9/elapsed,
        elapsed_ns_total=elapsed,cpu_ns_total=cpu,alloc_B_total=accum('alloc_bytes'),allocations_total=accum('allocs'),
        cpu_ms=cpu/count/1e6,user_ms=ms('user_ns'),system_ms=ms('system_ns'),
        cpu_cores=cpu/elapsed,alloc_B=avg('alloc_bytes'),
        allocations=avg('allocs'),gc_per_op=avg('gc'),gc_pause_us=avg('gc_pause_ns')/1e3,
        heap_before_B=statistics.mean(r['heap_before'] for r in rows),heap_after_GC_B=statistics.mean(r['heap_after'] for r in rows),
        voluntary_switches=avg('voluntary_switches'),involuntary_switches=avg('involuntary_switches'))
    if has_body(rows[0].get('group'), rows[0]['case']):
        data['body_B'] = avg('body_bytes')
    rss = [maxrss_bytes(r) for r in rows]
    if None not in rss:
        data['maxrss_B'] = max(rss)
    # Device deltas need both endpoints. Memory levels are independent
    # observations, so a missed start need not discard a valid end.
    for what in ('rss','footprint'):
        for key in ('begin','end'):
            if all(what in r[key] for r in rows):
                data[what+'_'+key+'_B'] = statistics.mean(r[key][what] for r in rows)
    for what in ('disk_read','disk_write'):
        if all(what in r['begin'] and what in r['end'] for r in rows):
            data[what+'_B'] = sum(r['end'][what]-r['begin'][what] for r in rows)/count
    return data


def aggregate(rows):
    table = defaultdict(lambda:defaultdict(dict))
    for r in action_rows(rows):
        turns = table[by_case(r)][r['variant']]
        check(r['round'] not in turns, 'duplicate action metric')
        turns[r['round']] = r
    totals, compare, pairrows = [], [], []
    for key,versions in sorted(table.items()):
        g,case,n = key
        observed = {side:set(v) for side,v in versions.items()}
        scope = scope_for(g,n,observed)
        base = dict(**key_fields(key),scope=scope)
        item, byside = dict(base), {}
        for side in SIDES:
            item['planned_rounds_'+side] = len(TURNS[g,n,side])
            if not observed.get(side):
                continue
            data = byside[side] = calculate(list(versions[side].values()))
            outcome = result(g,n,side)
            totals.append(dict(**base,variant=side,outcome=outcome,**data))
            item['outcome_'+side] = outcome
            for field in ('samples','rounds','p50_ms','p95_ms','p99_ms','p95_rank_is_max','p99_rank_is_max','binary_count','timing',
                          'ops_s','cpu_ms','alloc_B','allocations','gc_per_op','maxrss_B','heap_after_GC_B','body_B','disk_read_B','disk_write_B'):
                if field in data:
                    item[field+'_'+side] = data[field]
        if scope=='paired':
            left,right = byside['before'],byside['after']
            check(left['samples']==right['samples'], 'paired sample counts differ')
            # Equal sample counts let us use the integer nanoseconds/totals
            # directly, without rounding each side's per-op rate first.
            for field,raw in [('p50_ms','p50_ns'),('p95_ms','p95_ns'),('p99_ms','p99_ns'),
                              ('cpu_ms','cpu_ns_total'),('alloc_B','alloc_B_total'),('body_B','body_B')]:
                if left.get(raw) and right.get(raw):
                    item[field+'_speedup'] = left[raw]/right[raw]
            if left.get('body_B'):
                item['body_saved_B'] = left['body_B']-right['body_B']
                item['body_reduction_pct'] = 100*item['body_saved_B']/left['body_B']
            if 'ops_s' in left:
                item['throughput_speedup'] = left['elapsed_ns_total']/right['elapsed_ns_total']
        ratios = []
        for turn in sorted(observed.get('before',set()) & observed.get('after',set())):
            x,y = (versions[side][turn] for side in SIDES)
            a,b = calculate([x]),calculate([y])
            row = dict(**base,round=turn,samples_per_side=a['samples'],p95_rank_is_max=a['p95_rank_is_max'],p99_rank_is_max=a['p99_rank_is_max'],
                       before_p50_ms=a['p50_ms'],after_p50_ms=b['p50_ms'],before_p95_ms=a['p95_ms'],after_p95_ms=b['p95_ms'],
                       before_p99_ms=a['p99_ms'],after_p99_ms=b['p99_ms'],**pair_meta(x,y,turn))
            for field in ('cpu_ms','alloc_B','allocations',*RANK_NS,*TOTALS):
                if field in a and field in b:
                    row['before_'+field], row['after_'+field] = a[field], b[field]
            if scope=='paired' and 'ops_s' in a:
                row['throughput_speedup'] = a['elapsed_ns_total']/b['elapsed_ns_total']
                ratios.append(row['throughput_speedup'])
            pairrows.append(row)
        if ratios:
            item.update(pair_speedup_min=min(ratios),pair_speedup_median=statistics.median(ratios),pair_speedup_max=max(ratios))
        compare.append(item)
    return totals,compare,pairrows


def extras(rows,out):
    detail = defaultdict(list)
    labels = {'AUDITBROWSER':'browser','AUDITHTTP':'network','AUDITLIMIT':'capacity'}
    for row in rows:
        if 'kind' not in row:
            continue
        props = row['values']
        r = dict(group=row['group'],variant=row['variant'],size=row['size'],round=row['round'])
        if row['group']=='remote-limit' and row['kind']=='AUDITLIMIT':
            # Same event is emitted twice by the Go driver. Traffic belongs in network.csv only.
            props = {k:props[k] for k in ('case','target','n','samples','limit_rows','outcome')}
        for k,v in sorted(props.items()):
            if k in ('frame_us','ready_us'):
                continue
            if isinstance(v,dict):
                for a,b in sorted(v.items()):
                    r[k+'_'+a] = b
            elif isinstance(v,list):
                r[k+'_max'] = max(v)
                r[k+'_p50'] = rank(v,50)
            else:
                r[k] = v
        if row['group']=='restore':
            r['outcome'] = 'seed_limit'
        detail[labels[row['kind']]].append(r)
    for label in labels.values():
        csv_file(out/(label+'.csv'), detail[label])


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('source',type=Path,help='runs/ directory or concatenated JSONL[.gz]')
    parser.add_argument('out',type=Path)
    parser.add_argument('--partial',action='store_true',help='allow missing processes, still reject malformed and partial processes')
    for name in ('groups','sizes','rounds'):
        parser.add_argument('--'+name,help='comma-separated matrix selection')
    parser.add_argument('--side',choices=SIDES)
    parser.add_argument('--expect-sha256',help='SHA256 of selected canonical uncompressed JSONL')
    args = parser.parse_args()
    os.umask(0o077)
    try:
        plan = select_plan(args)
        rows = read_rows(args.source,args.partial,plan)
        data = ''.join(json.dumps(r,separators=(',',':'),sort_keys=True,allow_nan=False)+'\n' for r in rows).encode()
        digest = hashlib.sha256(data).hexdigest()
        check(not args.expect_sha256 or digest==args.expect_sha256, 'raw SHA256 mismatch')
        left,paired,individual = aggregate(rows)
        processes = coverage(rows,plan)
    except (ValueError, EOFError, gzip.BadGzipFile) as e:
        raise SystemExit('report validation failed: '+str(e)) from None
    args.out.mkdir(parents=True,exist_ok=True)
    (args.out/'raw.jsonl.gz').write_bytes(gzip.compress(data,mtime=0))
    (args.out/'raw.jsonl.sha256').write_text(digest+'  raw.jsonl\n')
    csv_file(args.out/'coverage.csv',processes)
    csv_file(args.out/'metrics.csv',left)
    csv_file(args.out/'comparison.csv',paired)
    csv_file(args.out/'paired-rounds.csv',individual)
    extras(rows,args.out)
    print(sum(x['state']=='recorded' for x in processes),'of',len(plan),'selected processes,',len(rows),
          'observations or receipts,',len(paired),'grouped scenarios, raw SHA256',digest)
    for r in paired:
        if r['group'] in ('flow','beyond') and 'throughput_speedup' in r:
            p95 = display(r.get('p95_ms_speedup','n/a'))
            print(r['group'],r['size'],r['samples_before'],r['samples_after'],round(r['p50_ms_before'],4),
                  round(r['p50_ms_after'],4),p95,display(r['throughput_speedup']))


if __name__=='__main__':
    main()
