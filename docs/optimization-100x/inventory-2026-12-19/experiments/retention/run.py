#!/usr/bin/env python3
"""Check cache lifetime across public directory replacements and job format compatibility."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile

D = Path(__file__).resolve().parent
P = D.parent.parent / 'probes'


def measure(src, output, side, test):
    pkg = 'jobs' if test == 'budget' else 'inventory'
    main = src / 'internal' / pkg
    files = {}
    env = {k:v for k,v in os.environ.items() if not k.startswith(('TOSUB2_', 'AUDIT_'))}
    for key in ('GOPATH', 'GOMODCACHE', 'GOCACHE'):
        env[key] = subprocess.check_output(['go','env',key],cwd=src,text=True,env=env).strip()
    with tempfile.TemporaryDirectory(prefix='retain-') as tmp:
        work = Path(tmp).resolve()
        env.update(HOME=tmp,TMPDIR=tmp+'/',XDG_CACHE_HOME=tmp+'/cache',GOPROXY='off',
                   GOFLAGS='-p=2',GOMAXPROCS='3',GOGC='100',TZ='UTC')
        def put(name, data, existing=False):
            original = main / name
            if original.exists() != existing:
                raise ValueError(name)
            dest = work / name
            dest.write_text(data)
            files[str(original)] = str(dest)
        if test == 'budget':
            name = 'metadata.go'
            src_text = (main/name).read_text()
            key = 'const MetadataJSONLimit int64 = 256 << 20'
            if src_text.count(key) != 1:
                raise ValueError('unexpected production size limit')
            put(name, src_text.replace(key, key.replace('256 << 20','160 << 10')), existing=True)
            put('zz_capacity_trial_test.go', (D/'jobs.gotxt').read_text())
            pattern = '^Test(MetadataCommitMatchesFormattedV2|MetadataBlockBudgetAndCorruption|CapacityArithmetic|CapacityOldReaderRewrite)$'
        else:
            put('zz_churn_shared_test.go', (P/'shared.gotxt').read_text().replace('package audit','package inventory',1))
            put('zz_churn_read_test.go', (P/'inventory_read.gotxt').read_text())
            probe = (D/'churn.gotxt').read_text()
            if side == 'before':
                # Same metric with the former sync.Map, counted outside the timed regions.
                probe = probe.replace('len(r.cache)', 'countChurn(r)') + '''
func countChurn(r *Repository) int {
    count := 0
    r.cache.Range(func(_, _ any) bool { count++; return true })
    return count
}
'''
            put('zz_churn_test.go',probe)
            pattern='^TestInventoryRootChurn$'
        overlay=work/'overlay.json'
        overlay.write_text(json.dumps({'Replace': files}))
        proc = subprocess.run(['go','test','-count=1','-v','-overlay='+str(overlay),
                               '-run='+pattern,'-timeout=20m','./internal/'+pkg],
                              cwd=src,env=env,stdout=subprocess.PIPE,text=True)
        if proc.returncode or 'PASS' not in proc.stdout:
            raise RuntimeError(proc.stdout)
        stem = output / (test+'-'+side)
        if test == 'budget':
            if proc.stdout.count('--- PASS: TestCapacityOldReaderRewrite/') != 3:
                raise ValueError('missing rewrite checks')
            stem.with_suffix('.txt').write_text(proc.stdout)
        else:
            rows=[json.loads(x[6:]) for x in proc.stdout.splitlines() if x.startswith('PRUNE ')]
            if len(rows)!=25 or any(r['round']!=i or r['size']!=(1000 if i<24 else 0) for i,r in enumerate(rows)):
                raise ValueError('invalid replacement count')
            if side=='after' and any(r['retained']!=r['size'] for r in rows):
                raise ValueError('cache kept removed directory entries')
            stem.with_suffix('.jsonl').write_text(''.join(json.dumps(r,sort_keys=True)+'\n' for r in rows))
            print(side, rows[-1], flush=True)


if __name__=='__main__':
    cli = argparse.ArgumentParser(description=__doc__)
    for key in ('before','after','out'):
        cli.add_argument('--'+key, type=Path, required=True)
    a = cli.parse_args()
    os.umask(0o077)
    a.out.mkdir(parents=True, exist_ok=False)
    for test in ('churn','budget'):
        for side in ('before','after'):
            measure(getattr(a,side).resolve(),a.out.resolve(),side,test)
