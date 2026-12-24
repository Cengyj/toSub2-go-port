#!/usr/bin/env python3
"""Paired production React + authenticated Go console visits in fresh Chrome."""
import argparse
import hashlib
import json
import os
from pathlib import Path
from summarize import summarize
import shutil
import subprocess
import tempfile
import time

HERE = Path(__file__).resolve().parent
CHROME = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome'

def check(ok, message):
    if not ok:
        raise ValueError(message)

def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()

def build(src, work, probes, env):
    # Run the original build command with a private web source tree. Never
    # install assets into the source snapshots or rely on a pre-built dist.
    web = work/'web'
    web.mkdir(parents=True)
    for name in ('src', 'vendor'):
        shutil.copytree(src/'web'/name, web/name)
    shutil.copyfile(src/'web/index.html', web/'index.html')
    subprocess.run(['go','run','./cmd/build-web','-root',str(work)],
                   check=True, cwd=src, env=env, stdout=subprocess.DEVNULL)
    dist = web/'dist'
    shared = (probes/'shared.gotxt').read_text().replace('package audit','package console',1)
    seed = (probes/'console_http.gotxt').read_text()
    anchor = 'server := httptest.NewServer(s.Handler())'
    check(seed.count(anchor)==1 and seed.count('func TestAuditHTTP(')==1, 'unexpected HTTP fixture')
    seed = seed.replace('func TestAuditHTTP(', 'func TestAuditBrowserHTTP(',1)
    # Branch after the exact fixture setup and before the first warm call.
    seed = seed.replace(anchor, 'if t.Name() == "TestAuditBrowserHTTP" { runVisit(t,s,a,n,id,email,p); return }\n' + anchor)
    (work/'shared.go').write_text(shared)
    (work/'seed.go').write_text(seed)
    pkg = src/'internal/console'
    overlay = work/'overlay.json'
    overlay.write_text(json.dumps({'Replace':{
        str(pkg/'zz_visit_shared_test.go'):str(work/'shared.go'),
        str(pkg/'zz_visit_seed_test.go'):str(work/'seed.go'),
        str(pkg/'zz_visit_browser_test.go'):str(HERE/'visit.gotxt')}}))
    binary = work/'console.test'
    subprocess.run(['go','test','-c','-overlay='+str(overlay),'-o',str(binary),'./internal/console'],
                   check=True, cwd=src, env=env)
    hashes = {p.name:digest(p) for p in [binary, work/'shared.go', work/'seed.go',
        probes/'console_http.gotxt', HERE/'visit.gotxt', HERE/'driver.js', HERE/'run.py',
        dist/'index.html',*sorted((dist/'assets').iterdir())]}
    return (binary,pkg,dist,hashes)

def measure(build_info, out, side, size, turn, args, env):
    binary,pkg,dist,hashes = build_info
    label = f'{size}-{turn:02d}-{side}'
    print('visit',label,flush=True)
    runtime = dict(env, AUDIT_CASES='http.workflow', AUDIT_SIZE=str(size),
                   AUDIT_SAMPLES=str(args.cycles), VISIT_DIST=str(dist), VISIT_DRIVER=str(HERE/'driver.js'))
    cmd = [str(binary),'-test.run=^TestAuditBrowserHTTP$','-test.v',
           '-test.timeout=90m','-upload-browser',str(args.chrome)]
    started = time.time()
    proc = subprocess.run(cmd, cwd=pkg, env=runtime, capture_output=True, text=True)
    text = proc.stdout+proc.stderr
    (out/(label+'.log')).write_text(text)
    values = [json.loads(line[6:]) for line in text.splitlines() if line.startswith('VISIT ')]
    check(proc.returncode==0 and len(values)==1,'invalid test completion, see '+label+'.log')
    data = dict(values[0], side=side, n=size, turn=turn, started=started, cycles=args.cycles,
                procs=int(env['GOMAXPROCS']), hashes=hashes, sizes=args.sizes, rounds=args.rounds)
    receipt = data['receipt']
    (out/(label+'.json')).write_text(json.dumps(data,sort_keys=True)+'\n')
    print(label,receipt['outcome'],receipt['steps'][-1]['name'],len(data['requests']),flush=True)
    return data

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ['before','after','out']:
        parser.add_argument('--'+name,required=True,type=Path)
    parser.add_argument('--chrome',type=Path,default=Path(CHROME))
    parser.add_argument('--probes',type=Path,default=HERE.parent)
    parser.add_argument('--sizes',type=int,nargs='+',default=[100],choices=[100,1000,10000,100000])
    parser.add_argument('--rounds',type=int,default=1)
    parser.add_argument('--cycles',type=int,default=2,help='first visit plus subsequent cycles per browser')
    args = parser.parse_args()
    os.umask(0o077)
    args.chrome = args.chrome.resolve(strict=True)
    out = args.out.resolve()
    check(1<=args.rounds<=50 and 1<=args.cycles<=20 and len(set(args.sizes))==len(args.sizes),
          'invalid repeats or duplicate sizes')
    check(args.before.resolve()!=args.after.resolve(),'distinct snapshots required')
    out.mkdir(parents=True,exist_ok=False)
    names = 'PATH LANG LC_ALL GOPATH GOMODCACHE GOCACHE GOTOOLCHAIN GOEXPERIMENT'
    env = {k:os.environ[k] for k in names.split() if os.environ.get(k)}
    for key in ['GOPATH','GOMODCACHE','GOCACHE']:
        if key not in env:
            env[key]=subprocess.check_output(['go','env',key],text=True,cwd=args.before).strip()
    rows=[]
    with tempfile.TemporaryDirectory(prefix='v-',dir=out) as tmp:
        env.update(HOME=tmp,TMPDIR=tmp+'/',XDG_CACHE_HOME=tmp+'/cache',TZ='UTC',GOPROXY='off',
                   GOMAXPROCS='3',GOFLAGS='-p=2',GOGC='100')
        builds={s:build(getattr(args,s).resolve(),Path(tmp)/s,args.probes.resolve(),env)
                for s in ('before','after')}
        for size in args.sizes:
            for turn in range(1,args.rounds+1):
                for side in (('before','after') if turn%2 else ('after','before')):
                    rows.append(measure(builds[side],out,side,size,turn,args,env))
    (out/'raw.jsonl').write_text(''.join(json.dumps(row,sort_keys=True)+'\n' for row in rows))
    summarize(rows,out)

if __name__=='__main__':
    main()
