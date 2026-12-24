#!/usr/bin/env python3
"""Test only history order using the isolated-cold four-stage service fixture."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent
INPUTS = json.loads((HERE / 'inputs.json').read_text())
MODES = {'A': 'stage19-group', 'B': 'stage19-directory'}
STAGES = ('stock', 'history', 'stock-repeat', 'history-repeat')


def require(ok, message):
    if not ok:
        raise ValueError(message)


def verify_files(paths):
    for section, files in INPUTS.items():
        for rel, expected in files.items():
            path = paths[section] / rel
            require(hashlib.sha256(path.read_bytes()).hexdigest() == expected, 'unexpected input ' + str(path))


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def prepare(service, history, src, probes, side, root):
    """Use identical counter instrumentation and the original staged reads. No overlap patch."""
    root.mkdir()
    if side == 'B':
        history.apply_trial(src, root)
    else:
        for rel in history.PATHS:
            dst = root / rel
            dst.parent.mkdir(exist_ok=True, parents=True)
            shutil.copyfile(src / rel, dst)
        history.verify(root, 'stage19')
    once = service.once
    file = Path('internal/privatefile/read_darwin.go')
    data = once((src / file).read_text(), '"syscall"', '"syscall"\n    "sync/atomic"')
    data = once(data, 'return v, nil',
                'AuditColdCount.Add(1)\n\tAuditColdBytes.Add(uint64(v.Size))\n\treturn v, nil')
    (root / file).parent.mkdir()
    (root / file).write_text(data + '\nvar AuditColdCount, AuditColdBytes, AuditExtraReads atomic.Uint64\n')
    seed = once((probes / 'console_http.gotxt').read_text(), 'func TestAuditHTTP(', 'func TestAuditIsolatedCold(')
    seed = once(seed, '"path/filepath"', '"path/filepath"\n    "runtime"\n    "tosub2-go-port/internal/privatefile"')
    fixture = (service.HERE / 'isolated.gotxt').read_text()
    # Label receipts only after the original timing and resource boundaries.
    fixture = once(fixture, 'record:=map[string]any{', 'record:=map[string]any{"order_probe":"' + MODES[side] + '",')
    mark = 'server := httptest.NewServer(s.Handler())'
    seed = once(seed, mark, fixture + mark)
    shared = once((probes / 'shared.gotxt').read_text(), 'package audit', 'package console')
    for name, text in [('stage', seed), ('shared', shared)]:
        rel = Path('internal/console/zz_separate_' + name + '_test.go')
        if (src / rel).exists():
            raise FileExistsError(src / rel)
        (root / rel).parent.mkdir(exist_ok=True)
        (root / rel).write_text(text)
    mapping = {str(src / p.relative_to(root)): str(p) for p in (root / 'internal').rglob('*.go')}
    require(len(mapping) == 6, 'unexpected overlay files')
    overlay = root / 'overlay.json'
    overlay.write_text(json.dumps({'Replace': mapping}))
    return overlay


def validate(raw, order, size):
    """Reject unpaired receipts, unexpected readers, and an unobserved cold path."""
    rows = [json.loads(line) for line in raw.splitlines()]
    require(len(rows) == len(order), 'incomplete sequence')
    hashes, lengths = {}, set()
    for i, (side, row) in enumerate(zip(order, rows), 1):
        require((row['turn'], row['size'], row['variant']) == (i, size, side), 'wrong sequence or size')
        require(hashes.setdefault(side, row['binary_sha256']) == row['binary_sha256'], 'changed binary')
        require([r['stage'] for r in row['reads']] == list(STAGES), 'incomplete stage set')
        for r in row['reads']:
            require(r['order_probe'] == MODES[side] and r['helper_attempts'] == 0, 'wrong candidate')
            require(r['outcome'] in ('ok', 'timeout', 'late'), 'invalid outcome')
            if not r['stage'].startswith('history'):
                continue
            n, length = r['direct_ok'], r['direct_bytes']
            require(0 <= n <= size and bool(n) == bool(length), 'unexpected fallback or retry')
            if r['outcome'] == 'timeout':
                require(r['history_rows'] == 0, 'partial history after timeout')
            else:
                require(r['history_rows'] == 15, 'bad page')
                if r['stage'] == 'history':
                    require(n == size, 'cold read did not exercise the intended path')
                elif row['reads'][1]['outcome'] == 'ok':
                    require(n == 0, 'unexpected cold walk after completed first read')
            if n == size:
                lengths.add(length)
    require(len(set(hashes.values())) == len(hashes), 'identical versions')
    require(len(lengths) <= 1, 'different full-walk logical lengths')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--src', type=Path, required=True, help='unmodified stage19 root')
    parser.add_argument('--probes', type=Path, required=True)
    parser.add_argument('--checks', type=Path, help='default: experiments/isolated-cold')
    parser.add_argument('--history-order', type=Path, help='default: experiments/history-order')
    parser.add_argument('--size', type=int, choices=[100, 1000, 10000, 100000], default=100000)
    parser.add_argument('--order', choices=['AB', 'BA', 'ABBA', 'BAAB'], default='ABBA')
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--check-only', action='store_true', help='check sources, patches and overlays without invoking Go')
    mode.add_argument('--out', type=Path, help='new JSONL outside the stage19 tree')
    mode.add_argument('--verify', type=Path, help='offline receipt validation')
    args = parser.parse_args()
    os.umask(0o077)
    sys.dont_write_bytecode = True
    if args.verify:
        validate(args.verify.read_bytes(), args.order, args.size)
        print('receipt checks passed')
        return
    src, probes = args.src.resolve(), args.probes.resolve()
    experiments = probes.parent / 'experiments'
    paths = dict(src=src, probes=probes, checks=(args.checks or experiments / 'isolated-cold').resolve(),
                 history=(args.history_order or experiments / 'history-order').resolve())
    verify_files(paths)
    history = load('order_source', paths['history'] / 'trial.py')
    service = load('isolated_service', paths['checks'] / 'run.py')
    history.verify_inputs(src, probes)
    require(tuple(service.STAGES) == STAGES, 'unexpected service stages')
    if args.check_only:
        with tempfile.TemporaryDirectory(prefix='directory-overlays-') as name:
            for side in MODES:
                prepare(service, history, src, probes, side, Path(name).resolve() / side)
        print('inputs, directory candidate and both six-file overlays checked')
        return
    if sys.platform != 'darwin':
        parser.error('measurement requires macOS')
    os.environ.update(GOPROXY='off', GOVCS='*:off', GOWORK='off')

    def build(src, probes, side, root, env):
        overlay = prepare(service, history, src, probes, side, root)
        binary = root / 'check.test'
        subprocess.run(['go', 'test', '-mod=readonly', '-overlay=' + str(overlay), '-c', '-o',
                        str(binary), './internal/console'], env=env, cwd=src, check=True)
        return binary, hashlib.sha256(binary.read_bytes()).hexdigest()

    # Reuse its serial process launcher, four-stage IPC, resource counters and output schema.
    service.build = build
    service.run(args)
    verify_files(paths)
    history.verify_inputs(src, probes)
    validate(args.out.read_bytes(), args.order, args.size)


if __name__ == '__main__':
    main()
