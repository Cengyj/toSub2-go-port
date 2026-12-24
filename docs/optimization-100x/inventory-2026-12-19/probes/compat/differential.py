#!/usr/bin/env python3
"""Compare request-local calculations with the frozen pre-refactor rules."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile

D = Path(__file__).resolve().parent


def check(src, work, race):
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(('SUB2API_', 'TOSUB2_', 'AUDIT_', 'REVIEW_', 'INTERCHANGE_'))}
    for key in ('GOPATH', 'GOMODCACHE', 'GOCACHE'):
        env[key] = subprocess.check_output(['go', 'env', key], cwd=src,
                                           env=env, text=True).strip()
    env.update(HOME=str(work), TMPDIR=str(work)+'/', XDG_CACHE_HOME=str(work/'cache'),
               GOFLAGS='-p=2', GOPROXY='off', GOMAXPROCS='3', GOGC='100', TZ='UTC')
    files = {}
    for pkg, prefix in [('inventory', 'fields'), ('replenish', 'policy')]:
        for name in ('reference', 'compare'):
            stem = prefix + '_' + name
            path = src/'internal'/pkg/('zz_compare_'+stem+'_test.go')
            if path.exists():
                raise ValueError('overlay destination already in use')
            files[str(path)] = str(D/(stem+'.gotxt'))
    overlay = work/'overlay.json'
    overlay.write_text(json.dumps({'Replace': files}))
    checks = ('AuditFieldReview|ImportFieldsCheckEveryAliasAndReference|SummaryReview.*|'
              'Sub2ProjectScopeChecksHiddenMarkersAcrossWholeListing|'
              'Sub2ProjectScopeSeparatesManualAndInventoryEvidence|'
              'ProjectScopeConflictingLocalBindingFailsOnlyForRelevantRows')
    cmd = ['go', 'test', '-overlay='+str(overlay), '-count=1', '-v', '-timeout=10m',
           '-run=^Test('+checks+')$']
    if race:
        cmd.append('-race')
    cmd.extend(['./internal/inventory', './internal/replenish'])
    subprocess.run(cmd, cwd=src, env=env, check=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--src', type=Path, required=True)
    parser.add_argument('--race', action='store_true')
    args = parser.parse_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='inventory-calculations-') as folder:
        check(args.src.resolve(), Path(folder).resolve(), args.race)
