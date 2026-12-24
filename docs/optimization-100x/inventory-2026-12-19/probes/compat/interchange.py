#!/usr/bin/env python3
"""Check old/new private snapshots without touching a live store."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile

D = Path(__file__).resolve().parent


def run(args, root):
    env = {k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_', 'AUDIT_', 'REVIEW_', 'INTERCHANGE_'))}
    for key in ['GOPATH','GOMODCACHE','GOCACHE']:
        env[key] = subprocess.check_output(['go','env',key],cwd=args.after,env=env,text=True).strip()
    env.update(HOME=str(root), TMPDIR=str(root)+'/', XDG_CACHE_HOME=str(root/'cache'), GOPROXY='off',
               GOFLAGS='-p=2', GOMAXPROCS='3', GOGC='100', TZ='UTC')
    private = root/'private-audit'
    fixtures = root/'review_evidence'/'old-fixtures'
    private.mkdir()
    fixtures.mkdir(parents=True)
    env.update(REVIEW_TEMP_ONLY=str(fixtures),INTERCHANGE_ROOT=str(private))

    def binary(side, pkg, names, race=False):
        src = getattr(args,side).resolve()
        overlay = root/(side+'-'+pkg+'.json')
        out = overlay.with_suffix('.test')
        overlay.write_text(json.dumps({'Replace':{str(src/'internal'/pkg/('zz_audit_'+n+'_test.go')):str(D/(n+'.gotxt')) for n in names}}))
        subprocess.run(['go','test','-c',*(['-race'] if race else []),'-overlay='+str(overlay),'-o',str(out),'./internal/'+pkg],
                       env=env,cwd=src,check=True)
        return out

    def check(path, pattern, **extra):
        print(path.name, extra, flush=True)
        subprocess.run([str(path),'-test.v','-test.timeout=12m','-test.run='+pattern],cwd=root,env=dict(env,**extra),check=True)

    def hashes():
        return {p.relative_to(private):hashlib.sha256(p.read_bytes()).digest()
                for p in private.rglob('*') if p.is_file()}

    original = binary('before','inventory',['legacy','interrupt'])
    current = binary('after','inventory',['legacy','alias','ambiguity','confirm','times','interrupt'],args.race)
    check(original, '^TestIndependentLegacyFixture$', REVIEW_SEED='1')
    check(current, '^TestIndependent')
    for inv in (original, current):
        check(inv, '^TestAuditProcessRestart$')
    programs = {s:binary(s,'replenish',['observe']) for s in ['before','after']}
    for writer, program in programs.items():
        check(program,'^TestAuditInterchange$',INTERCHANGE_SIDE=writer,INTERCHANGE_WRITER=writer,INTERCHANGE_MODE='write')
        saved = hashes()
        for side, reader in programs.items():
            check(reader,'^TestAuditInterchange$',INTERCHANGE_SIDE=side,INTERCHANGE_WRITER=writer,INTERCHANGE_MODE='read')
            if hashes() != saved:
                raise ValueError('reader changed the archive')
    print('Both directions and unsupported-size rejection verified. Reader runs left every file unchanged.')


if __name__ == '__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--before', type=Path, required=True)
    parser.add_argument('--after', type=Path, required=True)
    parser.add_argument('--race', action='store_true', help='enable race checks for the new inventory reader')
    options = parser.parse_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='inventory-compatibility-') as folder:
        run(options, Path(folder).resolve())
