#!/usr/bin/env python3
"""Collect matching logical file counters independently of latency measurements."""
import argparse
import fcntl
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

import io_counts

D = Path(__file__).resolve().parent
SECTIONS = {
    'common': '--size 1000 --writes 10',
    'more': '--tests Lifecycle,Policy --writes 3 --size 1000',
    'extra': '--tests Read,Policy --cases read.broad,read.multi,read.cross,policy.idle100 --size 1000',
    'poll': '--tests Polling --size 10000',
    'body': '--tests HistoryBody,Recent --size 100000',
    'large': ('--tests Read,History,HTTP --size 100000 --cases '
              'read.first,read.exact,read.changed,read.last,read.get,history.first,history.deep,'
              'history.last,history.direct,history.status,history.append,http.workflow,http.manual,http.recheck'),
    'stages': '--tests Write --cases write.fresh,write.pause --writes 10 --size 1000 --timings',
    'fallback': '',
}


def check_fallback(src, side, output):
    with tempfile.TemporaryDirectory(prefix='inventory-fallback-') as td:
        work = Path(td).resolve()
        env = {k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_', 'AUDIT_'))}
        for k in ('GOPATH', 'GOMODCACHE', 'GOCACHE'):
            env[k] = subprocess.check_output(['go','env',k],cwd=src,env=env,text=True).strip()
        env.update(HOME=str(work),TMPDIR=str(work)+'/',XDG_CACHE_HOME=str(work/'cache'),
                   GOMAXPROCS='4',GOGC='100',GOFLAGS='-p=3',GOPROXY='off',TZ='UTC')
        spec, _ = io_counts.overlay(src,work,D.parent,['History'],side)
        data = json.loads(spec.read_text())
        pkg = src/'internal/replenish'
        check = (D/'fallback.gotxt').read_text()
        # The conditional response path can also request a private digest.
        # This diagnostic exercises the ordinary read without requesting one.
        if 'running bool, digest ' in (pkg/'run_recent.go').read_text():
            check = check.replace('s.recentRun(ctx, r.Target, false)', 's.recentRun(ctx, r.Target, false, nil)')
        f = work/'fallback.go'
        f.write_text(check)
        data['Replace'][str(pkg/'zz_io_fallback_test.go')] = str(f)
        spec.write_text(json.dumps(data))
        result = subprocess.run(['go','test','-v','-count=1','-overlay='+str(spec),
                                 '-run=^TestAuditFallback$','./internal/replenish'],
                                env=env,cwd=src,stdout=subprocess.PIPE,text=True,check=True)
        if result.stdout.count('--- PASS: TestAuditFallback/') != 7:
            raise ValueError('incomplete counter checks')
        output.write_text(result.stdout)


def collect(a):
    tasks = a.sections.split(',') if a.sections else list(SECTIONS)
    if len(set(tasks)) != len(tasks) or not set(tasks) <= SECTIONS.keys():
        raise ValueError('invalid sections')
    a.out.mkdir(parents=True,exist_ok=True)
    py = [sys.executable,'-B']
    for name in tasks:
        with (a.lock or a.out/'io.lock').open('a') as lock:
            fcntl.flock(lock,fcntl.LOCK_EX)
            for side in ('before','after'):
                tree = getattr(a,side).resolve()
                stem = a.out/(name+'-'+side)
                if name == 'fallback':
                    check_fallback(tree,side,stem.with_suffix('.txt'))
                    continue
                path = stem.with_suffix('.jsonl')
                if not path.exists():
                    print('collect', name, side, flush=True)
                    cmd = py+[str(D/'io_counts.py'),'--src',str(tree),'--variant',side,
                              '--probes',str(D.parent),'--out',str(path)]
                    subprocess.run(cmd+SECTIONS[name].split(),check=True)
                if name == 'stages':
                    with stem.with_suffix('.md').open('w') as fp:
                        subprocess.run(py+[str(D/'io_stage_report.py'),str(path)],stdout=fp,check=True)
            if name in ('stages','fallback'):
                continue
            cmd = py+[str(D/'io_report.py'),str(a.out/(name+'-before.jsonl')),str(a.out/(name+'-after.jsonl'))]
            with (a.out/(name+'.md')).open('w') as fp:
                subprocess.run(cmd+['--fields','body_bytes,content_reads,file_read_calls,read_bytes,file_writes,write_bytes,file_sync,dir_sync,renames,lstat,fstat,openat,bulk_calls,bulk_entries'],stdout=fp,check=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    for k in ('before','after','out'):
        parser.add_argument('--'+k,type=Path,required=True)
    parser.add_argument('--lock',type=Path)
    parser.add_argument('--sections',help='comma-separated subset of '+','.join(SECTIONS))
    os.umask(0o077)
    collect(parser.parse_args())
