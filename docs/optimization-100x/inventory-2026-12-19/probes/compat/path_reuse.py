#!/usr/bin/env python3
"""Verify temp-name ownership after publication using isolated synthetic files."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
CASES = {
    'TestDurableWriteReleasesTemporaryNameAtReplacement': 'replacement or independently reused path was changed',
    'TestMetadataCommitLeavesReusedTemporaryName': "removed a different writer's file after publication",
    'TestAuditReleasedKeyName': 'removed a reused initialization path',
}


def check(variant, src, finished, work):
    env = {k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_', 'AUDIT_'))}
    for k in ('GOPATH', 'GOMODCACHE', 'GOCACHE'):
        env[k] = subprocess.check_output(['go','env',k], cwd=src, env=env, text=True).strip()
    env.update(HOME=str(work), TMPDIR=str(work)+'/', XDG_CACHE_HOME=str(work/'cache'),
               GOMAXPROCS='3', GOFLAGS='-p=2', GOPROXY='off', TZ='UTC')
    keys = src/'internal/credentials/file_key_unix.go'
    code = keys.read_text()
    hook = 'if err = dir.Sync(); err != nil {'
    if code.count(hook) != 1 or code.index('if err = unix.Unlinkat(') >= code.index(hook):
        raise ValueError('key publication boundary changed')
    # Exclusively create an unrelated file using the now-free name.
    changed = work/'file_key_unix.go'
    changed.write_text(code.replace(hook, '''
        marker, e := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
        if e != nil { return e }
        if _, e = marker.WriteString("independent"); e != nil { marker.Close(); return e }
        if e = marker.Close(); e != nil { return e }
    '''+hook))
    files = {str(keys):str(changed),str(keys.parent/'zz_reused_key_test.go'):str(HERE/'reuse.gotxt')}
    if variant == 'before':
        for name in ('privatefile/durable_test.go','store/durability_test.go'):
            files[str(src/'internal'/name)] = str(finished/'internal'/name)
    overlay = work/'overlay.json'
    overlay.write_text(json.dumps({'Replace':files}))
    cmd = ['go','test','-count=1','-v','-race','-overlay='+str(overlay),'-run=^('+'|'.join(CASES)+')$',
           './internal/privatefile','./internal/store','./internal/credentials']
    run = subprocess.run(cmd,cwd=src,env=env,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
    state = 'FAIL' if variant=='before' else 'PASS'
    hits = re.findall(r'^--- '+state+r': (\w+) ', run.stdout, re.M)
    if (run.returncode != int(variant=='before') or sorted(hits) != sorted(CASES)
            or 'WARNING: DATA RACE' in run.stdout or 'panic:' in run.stdout
            or variant=='before' and not all(reason in run.stdout for reason in CASES.values())):
        raise RuntimeError(variant+': unexpected result, test, compiler or sanitizer failure')
    print(variant, state, 'as expected', *sorted(hits), flush=True)


if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--before',type=Path,required=True)
    p.add_argument('--after',type=Path,required=True)
    args=p.parse_args()
    os.umask(0o077)
    for side in ('before','after'):
        with tempfile.TemporaryDirectory(prefix='local-reuse-') as scratch:
            check(side,getattr(args,side).resolve(),args.after.resolve(),Path(scratch))
