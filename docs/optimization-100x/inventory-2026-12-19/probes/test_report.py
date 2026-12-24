"""Synthetic report-only checks, independent of source trees, binaries or credentials."""
from contextlib import redirect_stdout
import csv
from io import StringIO
import gzip
import json
import tempfile
import unittest
from unittest.mock import patch
from pathlib import Path
from types import SimpleNamespace
import report as audit


def meta(group, size=100, side='before', turn=1):
    return audit.PLAN[f'{group}-{size}-{turn:02}-{side}.jsonl']


def record(m, name=None, body=None, kind=None, **values):
    group,test,_,n,count,turn,side = m
    row = dict(group=group,test=test,size=n,round=turn,variant=side,procs='4',binary_sha256='a'*64,
               load=[1,1,1],start=100*turn+((side=='after')==bool(turn%2)),split=group=='split')
    if kind:
        return dict(row,kind=kind,values=values)
    if body is None:
        body = count if group in ('flow','beyond') else 0
    row.update({k:0 for k in audit.COUNTERS})
    return dict(row,case=name,ns=[10]*count,elapsed_ns=12*count,body_bytes=body,begin={},end={})


def remote(m, target):
    n,count = m[3:5]
    limit = n>100000
    pages = count*(1 if limit else (n+99)//100)
    reads = count*n if target=='cpa' and not limit else 0
    fields = dict(case='remote.'+target,target=target,n=n,samples=count,limit_rows=100000,requests=pages+reads,mutations=0,
                  dials=pages+reads,accepted_connections=pages+reads,request_body_bytes=42,response_body_bytes=100,
                  transport='net.Pipe/http1.1',list_requests=pages,readonly_forwards=reads,peak_concurrent=1,
                  peak_by_sample=[1]*count,observe_ns=[7]*count)
    if limit:
        return [record(m,kind=k,outcome='ErrIncomplete',**fields) for k in ('AUDITLIMIT','AUDITHTTP')]
    return [record(m,'remote.'+target,100),
            record(m,kind='AUDITHTTP',outcome='complete',row_stamp_span_ns=[0]*count,oldest_row_age_at_return_ns=[0]*count,**fields)]


class Report(unittest.TestCase):
    def test_nearest_rank_and_throughput(self):
        self.assertEqual([audit.rank(list(range(1,101)),p) for p in (50,95,99)],[50,95,99])
        row = record(meta('flow'),'http.workflow')
        row.update(maxrss=4,begin={'disk_read':0,'disk_write':0},end={'disk_read':20,'disk_write':0})
        stats = audit.calculate([row])
        self.assertEqual(stats['ops_s'],1e9/12)
        self.assertEqual(stats['maxrss_B'],4096)
        self.assertEqual(stats['disk_read_B'],2)
        self.assertTrue(stats['p95_rank_is_max'])
        self.assertFalse(audit.calculate([row]*10)['p99_rank_is_max'])

    def test_selected_scope(self):
        def run(side=None, rounds=None):
            plan = audit.select_plan(SimpleNamespace(groups='flow',sizes='100',side=side,rounds=rounds))
            rows = [record(m,'http.workflow') for m in plan.values()]
            return audit.aggregate(rows)[1][0]
        self.assertEqual(run()['throughput_speedup'],1)
        for item,scope in ((run('after'),'unpaired'),(run(rounds='1'),'incomplete')):
            self.assertEqual(item['scope'],scope)
            self.assertFalse(any(k.endswith('speedup') for k in item))

    def test_round_resource_counters_are_per_operation(self):
        rows = []
        for scale, side in enumerate(audit.SIDES, 1):
            row = record(meta('flow',side=side), 'http.workflow')
            n = len(row['ns'])
            row.update(user_ns=2_000_000*n*scale,system_ns=3_000_000*n*scale,
                       alloc_bytes=8000*n*scale,allocs=70*n*scale)
            rows.append(row)
        pair = audit.aggregate(rows)[2][0]
        for scale, side in enumerate(audit.SIDES, 1):
            self.assertEqual(pair[side+'_cpu_ms'],5*scale)
            self.assertEqual(pair[side+'_alloc_B'],8000*scale)
            self.assertEqual(pair[side+'_allocations'],70*scale)
            self.assertEqual(pair[side+'_cpu_ns_total'],5_000_000*n*scale)
            self.assertEqual(pair[side+'_alloc_B_total'],8000*n*scale)
            self.assertEqual(pair[side+'_allocations_total'],70*n*scale)
            self.assertEqual(pair[side+'_elapsed_ns_total'],12*n)
            self.assertEqual([pair[side+'_'+k] for k in audit.RANK_NS],[10,10,10])
        self.assertNotIn('throughput_speedup', pair)

    def test_near_100_is_not_rounded_up_by_console_or_csv(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp)/'rows.jsonl'
            with path.open('w') as f:
                for m in audit.PLAN.values():
                    if m[0]=='flow' and m[3]==100:
                        ns = 99_996_000 if m[-1]=='before' else 1_000_000
                        row = record(m,'http.workflow')
                        row.update(ns=[ns]*m[4],elapsed_ns=ns*m[4])
                        f.write(json.dumps(row)+'\n')
            output = StringIO()
            with patch('sys.argv',['report.py',str(path),tmp,'--groups','flow','--sizes','100']),redirect_stdout(output):
                audit.main()
            self.assertEqual(output.getvalue().split()[-2:],['99.996','99.996'])
            with (Path(tmp)/'comparison.csv').open(encoding='utf-8-sig') as f:
                result = next(csv.DictReader(f))
            self.assertEqual((result['p95_ms_speedup'],result['throughput_speedup']),('99.996','99.996'))

    def test_empty_workflow_and_inconsistent_rss_units(self):
        m = meta('flow')
        row = record(m,'http.workflow')
        io = dict.fromkeys(audit.IO,0)
        darwin = dict.fromkeys(audit.IO|audit.MEM,0)
        for patch_data in [dict(body_bytes=0),dict(ns=[0]*m[4]),dict(begin=io,end=darwin),dict(begin=darwin,end=io)]:
            with self.assertRaises(ValueError):
                audit.check_run([dict(row,**patch_data)],m)
        # A missing counter snapshot is different from mixing OS units.
        audit.check_run([dict(row,begin={},end=darwin)],m)
        idle = meta('idle')
        audit.check_run([dict(record(idle,'policy.idle'),ns=[0]*idle[4])],idle)

    def test_independent_memory_levels_still_require_complete_device_deltas(self):
        row = record(meta('flow'),'http.workflow')
        snapshot = dict(rss=400,footprint=320,disk_read=20,disk_write=10)
        both = dict(row,begin=snapshot,end=snapshot)
        for observed,missing in [('begin','end'),('end','begin')]:
            partial = dict(both, **{missing:{}})
            result = audit.calculate([both,partial])
            for counter in ('rss','footprint'):
                self.assertEqual(result[counter+'_'+observed+'_B'],snapshot[counter])
                self.assertNotIn(counter+'_'+missing+'_B',result)
            self.assertNotIn('disk_read_B',result)
            self.assertNotIn('disk_write_B',result)

    def test_seed_limit_is_not_a_timed_round(self):
        plan = audit.select_plan(SimpleNamespace(groups='restore',sizes='100000',rounds=None,side=None))
        rows = []
        for m in plan.values():
            r = (record(m,kind='AUDITLIMIT',case='jobs.restore',size=m[3],limit_bytes=256<<20,stage='seed')
                 if m[-1]=='before' else record(m,'jobs.restore'))
            audit.check_run([r],m)
            rows.append(r)
        coverage = {(r['variant'],r['scope']) for r in audit.coverage(rows,plan) if r['state']=='recorded'}
        self.assertEqual(coverage,{('before','capacity_only'),('after','unpaired')})
        _,comparison,pairs = audit.aggregate(rows)
        self.assertEqual(comparison[0]['scope'],'unpaired')
        self.assertNotIn('throughput_speedup',comparison[0])
        self.assertFalse(pairs)

    def test_malformed_archive_and_directory(self):
        m = meta('flow')
        name = audit.filename(m)
        row = record(m,'http.workflow')
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp)
            archive = folder/'raw.jsonl.gz'
            line = json.dumps(row)
            for payload in [line+'\n'+line, line.replace('"test":','"test":"HTTP","test":'),
                            json.dumps(dict(row,ns=[0])),json.dumps(dict(row,case='foreign.case')),
                            json.dumps(dict(row,split=True)),json.dumps(dict(row,unexpected_field='reject'))]:
                (folder/name).write_text(payload)
                archive.write_bytes(gzip.compress(payload.encode()))
                for src in (folder,archive):
                    with self.assertRaises(ValueError):
                        audit.read_rows(src,partial=True)
            archive.write_bytes(gzip.compress(line.encode()))
            with self.assertRaises(ValueError):
                audit.read_rows(archive)
            self.assertEqual(audit.read_rows(archive,partial=True),[row])

    def test_subset_rejects_mixed_builds_and_reversed_timestamps(self):
        rows = [record(meta('flow',side=side,turn=turn),'http.workflow')
                for turn in (1,2) for side in audit.SIDES]
        with tempfile.TemporaryDirectory() as tmp:
            archive = Path(tmp)/'subset.jsonl'
            def read(last):
                archive.write_text(''.join(json.dumps(r)+'\n' for r in rows[:-1]+[last]))
                return audit.read_rows(archive,partial=True)
            self.assertEqual(len(read(rows[-1])),4)
            for edit in (dict(binary_sha256='b'*64),dict(start=202),dict(start=201)):
                with self.assertRaises(ValueError):
                    read(dict(rows[-1],**edit))

    def test_ui_once_and_zero_latency(self):
        m = meta('ui')
        count = m[4]
        times = {name:[0]*(1 if name=='mount' else count) for name in audit.ACTIONS}
        row = record(m,kind='AUDITBROWSER',failed=0,n=m[3],samples=count,ready_us=times,frame_us=dict(times),
                     requests=dict(bootstrap=1,items=1,target=count,automatic=1),policy_options=0,policy_nodes=1,
                     browser_wall_ms=1,children_cpu_ns=1,children_max_rss=1)
        audit.check_run([row],m)
        stats = {r['case']:r for r in audit.aggregate([row])[0]}
        self.assertEqual(len(stats),26)
        self.assertEqual(stats['ui.frame.mount']['samples'],1)
        self.assertEqual(stats['ui.ready.edit']['samples'],count)
        self.assertTrue(all('ops_s' not in r for r in stats.values()))
        row['values']['frame_us']['mount'] = [1]*count
        with self.assertRaises(ValueError):
            audit.check_run([row],m)

    def test_remote_limit_is_one_network_event_per_target(self):
        m = meta('remote-limit',100001)
        rows = remote(m,'sub2api')+remote(m,'cpa')
        audit.check_run(rows,m)
        self.assertEqual(audit.aggregate(rows),([],[],[]))
        with tempfile.TemporaryDirectory() as tmp:
            audit.extras(rows,Path(tmp))
            with (Path(tmp)/'network.csv').open(encoding='utf-8-sig') as f:
                self.assertEqual(sum(int(r['requests']) for r in csv.DictReader(f)),2)
            with (Path(tmp)/'capacity.csv').open(encoding='utf-8-sig') as f:
                self.assertNotIn('requests',csv.DictReader(f).fieldnames)
        rows[0]['values']['request_body_bytes'] += 1
        with self.assertRaises(ValueError):
            audit.check_run(rows,m)

    def test_remote_observe_is_nested(self):
        m = meta('remote')
        rows = remote(m,'sub2api')+remote(m,'cpa')
        audit.check_run(rows,m)
        for r in audit.aggregate(rows)[0]:
            self.assertEqual('ops_s' in r,not r['case'].endswith('.observe'))
        rows[1]['values']['observe_ns'][0] = 11
        with self.assertRaises(ValueError):
            audit.check_run(rows,m)

    def test_boundary_capacity_and_profile(self):
        rows = []
        for side in audit.SIDES:
            m = meta('bound',100000,side)
            process = []
            for target in audit.TARGETS:
                prefix = 'boundary.cpa.' if target=='cpa' else 'boundary.'
                ok = side=='after'
                process.append(record(m,prefix+'encode'))
                if ok:
                    process.append(record(m,prefix+'status',100*m[4]))
                process.append(record(m,kind='AUDITLIMIT',target=target,n=m[3],limit_bytes=32<<20,
                               plain_bytes=40<<20,stored_bytes=100 if ok else 0,status_bytes=100 if ok else 0,
                               outcome='saved' if ok else 'ErrWrite'))
            audit.check_run(process,m)
            rows.extend(process)
        for item in audit.aggregate(rows)[1]:
            self.assertEqual(item['scope'],'capacity_only')
            self.assertNotIn('throughput_speedup',item)
        process[-1]['values']['status_bytes'] += 1
        with self.assertRaises(ValueError):
            audit.check_run(process,m)

    def test_restore_rejection_and_separate_body_cases(self):
        m = meta('restore',100000)
        rows = [record(m,kind='AUDITLIMIT',case='jobs.restore',size=100000,stage='seed',limit_bytes=256<<20)]
        audit.check_run(rows,m)
        self.assertFalse(audit.aggregate(rows)[1])
        m = meta('body')
        rows = [record(m,name) for name in ('journal.finish','journal.latest','journal.one')]
        audit.check_run(rows,m)
        rows[0]['binary_sha256'] = 'b'*64
        with self.assertRaises(ValueError):
            audit.check_run(rows,m)

    def test_uninstrumented_body_is_absent(self):
        m = meta('idle')
        row = record(m, 'policy.idle')
        audit.check_run([row], m)
        self.assertNotIn('body_B', audit.calculate([row]))
        self.assertNotIn('body_B_before', audit.aggregate([row])[1][0])
        with self.assertRaises(ValueError):
            audit.check_run([dict(row, body_bytes=1)], m)
        self.assertTrue(audit.has_body('bound', 'boundary.cpa.status'))
        self.assertFalse(audit.has_body('bound', 'boundary.encode'))
        self.assertEqual(audit.calculate([record(meta('recent'), 'recent.stable')])['body_B'], 0)

    def test_stable_body_zero_is_savings(self):
        rows = []
        for m in audit.PLAN.values():
            if m[0]!='poll' or m[3]!=100:
                continue
            count,after = m[4],m[-1]=='after'
            process = [record(m,'poll.open',count*42),record(m,'poll.stable',0 if after else count*42),
                       record(m,kind='AUDITHTTP',initial=42,changed=42,observations=2,requests=2*count+2,
                              status304=count if after else 0)]
            audit.check_run(process,m)
            rows.extend(process)
        data = next(x for x in audit.aggregate(rows)[1] if x['case']=='poll.stable')
        self.assertEqual(data['body_reduction_pct'],100)
        self.assertNotIn('body_B_speedup',data)


if __name__=='__main__':
    unittest.main()
