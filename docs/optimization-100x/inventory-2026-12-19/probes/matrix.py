#!/usr/bin/env python3
"""Run isolated Go/test overlays serially. One atomic result per process."""
import argparse, fcntl, hashlib, itertools, json, os, subprocess, sys
from pathlib import Path
from measure import TESTS, D
SCALES = [100, 1000, 10000, 100000]

def matrix():
    # Group, source package driver, metrics, fixture size, samples per round,
    # rounds. The main workload takes 100 independent latency observations.
    def emit(name, test, cases, sizes, samples, rounds):
        for n,count in zip(sizes,samples):
            for turn in range(1,rounds+1):
                for side in (('before','after') if turn % 2 else ('after','before')):
                    yield name,test,cases,n,count,turn,side
    yield from emit('flow','HTTP','http.workflow',SCALES,[10,10,10,10],10)
    yield from emit('beyond','HTTP','http.workflow',[200000],[3],2)
    yield from emit('life','Lifecycle','life.*',[3,10,100],[8,3,1],10)
    yield from emit('api','HTTP','http.first,http.lookup,http.history,http.manual,http.target,http.read,http.recheck',SCALES,[30,30,15,5],4)
    yield from emit('stock','Read','read.first,read.last,read.exact,read.broad,read.multi,read.cross,read.get,read.snapshot,read.owned,read.concurrent,read.changed',SCALES,[25,25,15,6],4)
    yield from emit('contest','Read','read.mixed,read.interleaved',SCALES,[25,25,10,5],4)
    yield from emit('cold','Read','read.cold',SCALES,[25,8,3,2],2)
    yield from emit('runs','History','history.first,history.last,history.deep,history.direct,history.miss,history.child,history.after-write,history.append,history.status',SCALES,[25,25,10,5],4)
    yield from emit('split','History','history.first,history.last,history.deep,history.child,history.direct,history.miss,history.append',SCALES,[10,10,6,4],2)
    yield from emit('recent','Recent','recent.*',SCALES,[20,10,6,3],4)
    yield from emit('body','HistoryBody','journal.finish,journal.latest,journal.one',SCALES,[20,10,6,3],4)
    yield from emit('init','History','history.cold',SCALES,[25,8,3,2],2)
    yield from emit('policy','Policy','policy.observe,policy.preview',SCALES,[25,25,10,3],2)
    yield from emit('calc','Policy','policy.candidates,policy.evaluate,policy.sub2evaluate,policy.advance',SCALES,[50,50,15,4],2)
    yield from emit('idle','Policy','policy.idle',[100],[2000],4)
    yield from emit('ticks','Policy','policy.idle100',[100],[100],4)
    yield from emit('guard','Guard','guard.*',SCALES,[50,50,30,15],4)
    yield from emit('restore','Restore','jobs.restore',SCALES,[10,5,2,1],4)
    yield from emit('bound','Boundary','boundary.*',SCALES,[25,25,10,4],2)
    yield from emit('parse','Write','write.parse',SCALES,[30,15,6,3],2)
    yield from emit('repeat','Write','write.replay',[100,1000,2000],[50,30,20],4)
    yield from emit('stored','Write','write.replay_real,write.duplicate,write.download,write.current',[10,100,1000],[20,10,3],2)
    yield from emit('commit','Write','write.fresh,write.pause,write.activate,write.remove,write.reimport',[1,10,100],[10,5,2],4)
    yield from emit('bulk','Write','write.fresh',[1000,2000],[1,1],2)
    yield from emit('poll','Polling','poll.*',SCALES[:3],[30,30,10],4)
    # A baseline full observation at this size exceeds the existing 32 MiB
    # ceiling. Measure UI protocol capacity, without inventing an A/B ratio.
    for row in emit('poll-large','Polling','poll.*',[100000],[4],2):
        if row[-1]=='after': yield row
    yield from emit('remote','Remote','remote.*',SCALES,[10,5,2,1],4)
    yield from emit('remote-limit','Remote','remote.*',[100001],[1],1)
    yield from emit('ui','Browser','',SCALES,[10,10,10,10],10)
    yield from emit('larger','Read','read.first,read.last,read.exact,read.changed',[200000],[4],2)
    yield from emit('journal','History','history.first,history.last,history.deep,history.child,history.append',[200000],[3],2)

def selected(a):
    for row in matrix():
        name,test,cases,n,count,turn,side=row
        if a.groups and name not in a.groups.split(','): continue
        if a.sizes and str(n) not in a.sizes.split(','): continue
        if a.rounds and str(turn) not in a.rounds.split(','): continue
        if a.side and side!=a.side: continue
        yield row

def main():
    p=argparse.ArgumentParser()
    p.add_argument('--before',type=Path,required=True)
    p.add_argument('--after',type=Path,default=Path.cwd())
    p.add_argument('--out',type=Path,required=True)
    p.add_argument('--build-dir',type=Path,help='Isolate binaries from another source snapshot')
    p.add_argument('--lock',type=Path,help='Optional common POSIX lock file for other tests on this host')
    p.add_argument('--chrome',default='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome')
    p.add_argument('--groups')
    p.add_argument('--sizes')
    p.add_argument('--rounds')
    p.add_argument('--side',choices=('before','after'))
    p.add_argument('--list',action='store_true')
    p.add_argument('--rebuild',action='store_true',help='Recompile once per selected package and variant')
    a=p.parse_args()
    os.umask(0o077)
    base=a.out.resolve()
    runs=base/'runs'
    runs.mkdir(exist_ok=True,parents=True)
    lock=a.lock or base/'tests.lock'
    compiled = set()
    # Hold the common lock from the first paired preparation through the end
    # of the second process. No other benchmark or compilation can interleave.
    for _, rows in itertools.groupby(selected(a), key=lambda row: row[:-1]):
        pair = list(rows)
        if a.list:
            for name,test,cases,n,count,turn,side in pair:
                print(f'{name}-{n}-{turn:02}-{side}.jsonl',test,count,cases or '-')
            continue
        with lock.open('a') as fp:
            fcntl.flock(fp.fileno(),fcntl.LOCK_EX)
            todo = []
            for name,test,cases,n,count,turn,side in pair:
                path = runs/f'{name}-{n}-{turn:02}-{side}.jsonl'
                if path.exists():
                    continue
                env = dict(os.environ,TOSUB2_AUDIT_HISTORY_SPLIT='1' if name=='split' else '0')
                src = getattr(a,side).resolve()
                build = (a.build_dir or base).resolve()/side
                cmd = [sys.executable,'-B',str(D/'measure.py'),'--src',str(src),'--build',str(build),
                       '--test',test,'--variant',side,'--round',str(turn),'--size',str(n),
                       '--samples',str(count),'--cases',cases,'--chrome',a.chrome]
                if side == 'after':
                    cmd += ['--batch-read','--large-observation']
                binary = build/(TESTS[test]+'.test')
                if not binary.exists() or a.rebuild and binary not in compiled:
                    subprocess.run(cmd+['--compile'],env=env,check=True)
                    compiled.add(binary)
                todo.append((path,binary,cmd,env))
            for path,binary,cmd,env in todo:
                tmp = path.with_suffix('.partial')
                if tmp.exists():
                    tmp.unlink()
                print('---',path.name,flush=True)
                subprocess.run(cmd+['--output',str(tmp)],env=env,check=True)
                values = [json.loads(line) for line in tmp.read_text().splitlines()]
                if not values or any('ns' in v and len(v['ns'])!=count for v in values):
                    raise SystemExit('missing samples')
                digest = hashlib.sha256(binary.read_bytes()).hexdigest()
                with tmp.open('w') as f:
                    for v in values:
                        v.update(group=name,binary_sha256=digest)
                        f.write(json.dumps(v,separators=(',',':'))+'\n')
                tmp.replace(path)


if __name__=='__main__':
    main()
