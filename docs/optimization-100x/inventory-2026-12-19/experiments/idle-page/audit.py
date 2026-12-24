#!/usr/bin/env python3
"""Measure work per real console poll with deterministic synthetic responses."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
COMPONENTS = {'App': 'app.jsx', 'InventoryPage': 'components/inventory/page.jsx',
              'InventoryWarehouse': 'components/inventory/warehouse.jsx'}


def once(text, old, new):
    if text.count(old) != 1:
        raise ValueError('unexpected source shape: ' + old)
    return text.replace(old, new)


def instrument(web):
    # Production React does not expose Profiler timing. A layout effect without
    # dependencies observes just the invocations that reach the commit phase.
    for name, rel in COMPONENTS.items():
        path = web / 'src' / rel
        text = path.read_text()
        matches = re.findall(r'function ' + name + r'\([^\n]*?\) \{', text)
        if len(matches) != 1:
            raise ValueError('expected a single function body for ' + name)
        state = {'InventoryPage': 'target', 'InventoryWarehouse': 'preferredTarget',
                 'App': '{ sub2api, insights, accountTotal, connected, inventoryTarget, '
                        'sms, mail, proxy, cpa, quality, trash }'}[name]
        hook = ('\n  window.__idle.render("' + name + '");'
                '\n  React.useLayoutEffect(() => { window.__idle.commit("' + name + '", ' + state + '); });')
        path.write_text(once(text, matches[0], matches[0] + hook))

    # Control *only* the next scheduled iteration. Initial reads, abort signals,
    # per-request deadlines, response parsing and backoff run normally.
    path = web / 'src/lib/polling.js'
    text = once(path.read_text(), 'env.window.setTimeout(run, delay)',
                'window.__idle.queue(run, delay, intervalMs)')
    path.write_text(once(text, 'env.window.clearTimeout(timer)', 'window.__idle.cancel(timer)'))

    fixture = web / 'test/inventory-browser.jsx'
    template = fixture.read_text()
    marker = 'async function run() {'
    if template.count(marker) != 1:
        raise ValueError('inventory browser fixture entry changed')
    # Keep the original stock items, GET handler, first-list latch and test helpers.
    fixture.write_text(template.split(marker)[0] + '\n' + (HERE / 'idle.js').read_text())


def capture(src, chrome, work, env):
    go = src / 'internal/console/frontend_inventory_browser_test.go'
    web = work / 'web'
    for folder in ('src', 'test', 'vendor'):
        shutil.copytree(src / 'web' / folder, web / folder)
    instrument(web)
    code = once(go.read_text(), 'filepath.Abs("../../web")', 'filepath.Abs(' + json.dumps(str(web)) + ')')
    label = 'case "POST /capture":'
    code = once(code, label, '''case "POST /idle":
            data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32768))
            if err != nil || !json.Valid(data) { unexpected.Add(1) } else { fmt.Printf("IDLE %s\\n", data) }
            w.WriteHeader(http.StatusNoContent)
        ''' + label)
    replacement = work / go.name
    replacement.write_text(code)
    overlay = work / 'overlay.json'
    overlay.write_text(json.dumps({'Replace': {str(go): str(replacement)}}))
    command = ['go', 'test', '-v', '-count=1', '-mod=readonly', '-timeout=3m', '-overlay=' + str(overlay),
               '-run', '^TestFrontendInventoryInBrowser$/^1280$/^light$', './internal/console',
               '-args', '-upload-browser', str(chrome)]
    test = subprocess.run(command, cwd=src, env=env, capture_output=True, text=True, timeout=225)
    rows = [json.loads(line[5:]) for line in test.stdout.splitlines() if line.startswith('IDLE ')]
    if (test.returncode or len(rows) != 1 or 'SKIP' in test.stdout or
            '--- PASS: TestFrontendInventoryInBrowser/1280/light' not in test.stdout):
        # Never print the captured Go/browser logs, source snippets or environment.
        phase = re.search(r'inventory behavior: idle-([a-zA-Z0-9]+)', test.stdout)
        raise ValueError('missing successful browser capture' +
                         (' at ' + phase.group(1) if phase else ''))
    return rows[0]


def validate(data):
    def require(ok):
        if not ok:
            raise ValueError('incomplete measurement or mismatched workload')

    require(set(data) == {'phases', 'total', 'requests', 'assertions', 'consumer'})
    phases = {'startup': 12, 'monitorSame': 12, 'insightsSame': 2, 'monitorChange': 1,
              'insightsChange': 1, 'monitorWarning': 1, 'monitorRecovery': 1,
              'insightsWarning': 1, 'insightsRecovery': 1}
    require(set(data['phases']) == set(phases))
    counts = ['requests', 'storageReads'] + [k + suffix for k in COMPONENTS for suffix in ('Render', 'Commit')]
    for key, n in {**phases, 'total': sum(phases.values())}.items():
        row = data['total'] if key == 'total' else data['phases'][key]
        require(set(row) == set(counts) and all(type(v) is int and v >= 0 for v in row.values()))
        require(row['requests'] == n)
        for name in COMPONENTS:
            require(row[name + 'Render'] >= row[name + 'Commit'])
            if key == 'startup':
                require(row[name + 'Commit'] > 0 and row['storageReads'] > 0)
        if key not in ('startup', 'monitorSame', 'insightsSame', 'total'):
            require(row['AppCommit'] > 0)
    require(all(data['total'][k] == sum(row[k] for row in data['phases'].values()) for k in counts))
    require(data['requests'] == dict(bootstrap=1, summary=1, stock=1, monitor=16, insights=6,
                                    sms=1, mail=1, sub2api=1, proxy=1, cpa=1, quality=1, trash=1))
    require(data['assertions'] == dict(stockRows=25, target='cpa', writes=0, errors=0,
                                       pollsChecked=20, stableStock=True, warningRecovery=True))
    require(data['consumer'] == dict(accountTotal=37, timezone='Asia/Tokyo', intervalMinutes=41,
                                    revision=7, warningCleared=True, uncertainPreserved=True))


def run(args):
    os.umask(0o077)
    src = args.src.resolve(strict=True)
    chrome = args.chrome.resolve(strict=True)
    out = args.output.resolve()
    if out == src or src in out.parents:
        raise ValueError('use a new output directory outside the source tree')
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    env = {k: os.environ[k] for k in ('PATH', 'HOME', 'GOTOOLCHAIN', 'GOROOT', 'GOPATH', 'GOMODCACHE', 'GOCACHE')
           if k in os.environ}
    env.update(GOPROXY='off', GOWORK='off', GOFLAGS='-p=2', GOMAXPROCS='3', TZ='UTC', GOTELEMETRY='off')
    for key in ('GOPATH', 'GOMODCACHE', 'GOCACHE'):
        env[key] = subprocess.check_output(['go', 'env', key], cwd=src, env=env, text=True).strip()
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        env.update(HOME=tmp, TMPDIR=tmp + '/', XDG_CACHE_HOME=tmp + '/cache')
        result = capture(src, chrome, Path(tmp), env)
        validate(result)
    (out / 'result.json').write_text(json.dumps(result, sort_keys=True, indent=2) + '\n')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ('src', 'output', 'chrome'):
        parser.add_argument('--' + option, type=Path, required=True)
    run(parser.parse_args())
