"""Paired, read-only synthetic List comparison. Run inside the shared test lock."""
import argparse
import csv
import json
import math
import os
from pathlib import Path
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
PARITY = 'TestPublicInventoryListSearchAndPageParity'
BUFFER = 'TestSearchBufferMatchesFullLowercase'
NAMES = [PARITY, BUFFER, PARITY+'Trial', BUFFER+'Trial', BUFFER+'CanonicalTrial', 'TestAuditRead']
SECTIONS = ('read.exact', 'read.broad', 'read.cross', 'read.absent', 'read.id')
ORDER = [('base','trial'), ('trial','base'), ('trial','base'), ('base','trial')]


def once(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f'expected unique source marker {old!r}')
    return text.replace(old, new)


def overlay(pkg, probes, tmp):
    src = (pkg/'list.go').read_text()
    trial = src[src.index('func (r *Repository) List('):src.index('func compareRows(')]
    trial = once(trial, 'Repository) List(', 'Repository) listSearchTrial(')
    trial = once(trial, 'var scratch []byte', 'matchHex := !cross && searchTrialHex(match)\n\tvar scratch []byte')
    trial = once(trial, 'matchesSearch(i, match, cross, &scratch)', 'matchesSearchTrial(i, match, cross, &scratch, true, matchHex)')
    trial = once(trial, 'func matchesSearch(i *Item, match []byte, cross bool, scratch *[]byte)',
                 'func matchesSearchTrial(i *Item, match []byte, cross bool, scratch *[]byte, canonicalID, matchHex bool)')
    marker = '\t\tif !cross {\n\t\t\tbuf = buf[:0]\n'
    trial = once(trial, marker, marker + (HERE/'shortcut.gotxt').read_text())
    tests = (pkg/'list_order_test.go').read_text()
    parity = tests[tests.index('func '+PARITY):tests.index('// Include ascending and descending input')]
    parity = once(once(parity, PARITY, PARITY+'Trial'), 'r.List(ctx, q)', 'r.listSearchTrial(ctx, q)')
    buffer = tests[tests.index('func '+BUFFER):]
    buffer = once(buffer, 'matchesSearch(&item, []byte(term), strings.Contains(term, " "), &scratch)',
                  'matchesSearchTrial(&item, []byte(term), strings.Contains(term, " "), &scratch, validID(item.ID), searchTrialHex([]byte(term)))')
    canonical = once(buffer, ' ID: field(),', ' ID: fmt.Sprintf("%064x", n),')
    canonical = once(canonical, '"k", "absent"', '"k", "absent", item.ID, item.ID[54:], "a", "1", item.ID+"a"')
    shared = once((probes/'shared.gotxt').read_text(), 'package audit', 'package inventory')
    public = (probes/'inventory_read.gotxt').read_text()
    public = once(public[:public.index('\tcheckPage := func(')], '\t"sync"\n', '')
    public = once(public, 'func TestAuditRead(t *testing.T)', 'func runAuditRead(t *testing.T)')
    parts = {
        'list.go': src+'\n'+(HERE/'matcher.gotxt').read_text()+'\n'+trial,
        'list_order_test.go': tests+'\n'+parity+once(buffer, BUFFER, BUFFER+'Trial')+'\n'+once(canonical, BUFFER, BUFFER+'CanonicalTrial'),
        'zz_search_trial_shared_test.go': shared,
        'zz_search_trial_public_test.go': public+(HERE/'series.gotxt').read_text(),
    }
    mapping = {}
    for name, content in parts.items():
        if name.startswith('zz_') and (pkg/name).exists():
            raise ValueError('overlay collision')
        (tmp/name).write_text(content)
        mapping[str(pkg/name)] = str(tmp/name)
    path = tmp/'overlay.json'
    path.write_text(json.dumps({'Replace': mapping}))
    return path


def stats(rows):
    samples = sorted(v for row in rows for v in row['ns'])
    count = len(samples)
    elapsed = sum(row['elapsed_ns'] for row in rows)
    out = {'samples':count}
    for p in (50, 95, 99):
        out[f'p{p}_ms'] = samples[math.ceil(count*p/100)-1]/1e6
    out['wall_ms_op'] = elapsed/count/1e6
    out['ops_s'] = count*1e9/elapsed
    out['cpu_ms_op'] = sum(row['user_ns']+row['system_ns'] for row in rows)/count/1e6
    for key in ('alloc_bytes', 'allocs', 'gc', 'gc_pause_ns'):
        out[key+'_op'] = sum(row[key] for row in rows)/count
    return out


def summarize(log, sizes):
    for name in NAMES:
        if log.count('--- PASS: '+name+' (') != 1:
            raise ValueError(f'missing or repeated PASS for {name}')
    if '--- SKIP:' in log or '--- FAIL:' in log:
        raise ValueError('unexpected skip or failure')
    raw = [json.loads(l[6:]) for l in log.splitlines() if l.startswith('AUDIT ')]
    expected = [(size, f'{case}.{j}.{side}', count)
                for size,count in sizes for case in SECTIONS for j,pair in enumerate(ORDER,1) for side in pair]
    if [(r['size'],r['case'],len(r['ns'])) for r in raw] != expected:
        raise ValueError('incorrect scenario, order or sample count')
    for r in raw:
        if min(r['ns']) <= 0 or r['elapsed_ns'] < sum(r['ns']):
            raise ValueError('invalid timing')
    index = {(r['size'],r['case']):r for r in raw}
    for size, _ in sizes:
        for case in SECTIONS:
            blocks = {s:[index[size,f'{case}.{j}.{s}'] for j in range(1,5)] for s in ORDER[0]}
            summary = {'size':size,'case':case}
            for side, series in blocks.items():
                summary.update({side+'_'+k:v for k,v in stats(series).items()})
            summary['throughput_ratio'] = summary['trial_ops_s']/summary['base_ops_s']
            summary['trial_wins'] = sum(b['elapsed_ns'] < a['elapsed_ns'] for a,b in zip(blocks['base'],blocks['trial']))
            yield summary


def main():
    ap = argparse.ArgumentParser()
    for option in ('src','probes','out'):
        ap.add_argument('--'+option, type=Path, required=True)
    ap.add_argument('--large', action='store_true')
    args = ap.parse_args()
    os.umask(0o077)
    src = args.src.resolve(strict=True)
    probes = args.probes.resolve(strict=True)
    out = args.out.resolve()
    if HERE not in out.parents:
        raise ValueError('results must stay inside the isolated experiment directory')
    out.mkdir(exist_ok=False)
    sizes = [(100,80), (1000,25), (10000,8)]
    if args.large:
        sizes.append((100000,2))
    with tempfile.TemporaryDirectory(dir=out) as d:
        tmp = Path(d)
        env = {k:v for k,v in os.environ.items()
               if k in ('PATH','GOPATH','GOMODCACHE','GOCACHE','GOTOOLCHAIN','GOFLAGS','LANG','LC_ALL','DEVELOPER_DIR','SDKROOT')}
        env.update(HOME=d, TMPDIR=d+'/', XDG_CACHE_HOME=d, GOWORK='off', GOPROXY='off',
                   GOMAXPROCS='4', GOGC='100', TZ='UTC', GOENV='off')
        path = overlay(src/'internal/inventory',probes,tmp)
        tail = ['','func TestAuditRead(t *testing.T) {']
        for size,count in sizes:
            tail.extend([f'\tt.Run("{size}", func(t *testing.T) {{',
                         f'\t\tt.Setenv("AUDIT_SIZE","{size}")',f'\t\tt.Setenv("AUDIT_SAMPLES","{count}")',
                         '\t\trunAuditRead(t)', '\t})'])
        with (tmp/'zz_search_trial_public_test.go').open('a') as f:
            print(*tail,'}',sep='\n',file=f)
        cmd = ['go','test','-overlay='+str(path),'-mod=readonly','-count=1','-timeout=20m',
               '-run','^('+'|'.join(NAMES)+')$','-v','./internal/inventory']
        with (out/'raw.log').open('x') as f:
            code = subprocess.run(cmd,cwd=src,env=env,stdout=f,stderr=subprocess.STDOUT).returncode
        if code:
            raise SystemExit(f'Go tests failed ({code}), see {out}/raw.log')
    rows = list(summarize((out/'raw.log').read_text(), sizes))
    with (out/'summary.csv').open('x',newline='') as f:
        writer = csv.DictWriter(f,fieldnames=rows[0].keys())
        writer.writeheader()
        writer.writerows(rows)
    for r in rows:
        print("{size:6} {case:12} base {base_wall_ms_op:8.3f} ms trial {trial_wall_ms_op:8.3f} ms "
              "ratio {throughput_ratio:.3f} wins {trial_wins}/4".format(**r))


if __name__ == '__main__':
    main()
