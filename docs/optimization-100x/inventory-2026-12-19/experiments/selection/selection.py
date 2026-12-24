#!/usr/bin/env python3
"""Run the counted stock interactions using the adjacent idle-page loopback harness."""
import argparse
import importlib.util
from pathlib import Path
import re
import sys

HERE = Path(__file__).resolve().parent
sys.dont_write_bytecode = True


def run(args):
    source = args.src.resolve()
    folder = Path('docs/optimization-100x/inventory-2026-12-19/experiments/idle-page')
    runner = args.runner or (HERE.parent / 'idle-page/audit.py')
    if not runner.is_file():
        runner = source / folder / 'audit.py'
    spec = importlib.util.spec_from_file_location('idle_probe', runner)
    idle = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(idle)

    def instrument(web):
        path = web / 'src/components/inventory/warehouse.jsx'
        code = (args.warehouse or path).read_text()
        # One increment for each predicate invocation, including native short-circuiting.
        # Avoid wrapping Array or Map prototypes or accessor properties on every row.
        pattern = r'\b' + re.escape(args.array) + r'\.(every|find|some)\(item => '
        code, count = re.subn(pattern, lambda m: 'window.__sel.scan(' + args.array +
                             ', "' + m[1] + '", item => ', code)
        if count != 9:
            raise ValueError('expected 9 selection predicates, got ' + str(count))
        marker = '  const visibleResults = unverified?.results || results;'
        code = idle.once(code, marker, '''  window.__sel.render();
  useLayoutEffect(() => { window.__sel.commit(selected.size, draft.q, pendingReason, selectionPending); });
''' + marker)
        path.write_text(code)
        polling = web / 'src/lib/polling.js'
        polling.write_text(idle.once(polling.read_text(), 'env.window.setTimeout(run, delay)',
                                    'undefined /* no automatic repeat in this event-count probe */'))
        template = (web / 'test/inventory-batch-read.jsx').read_text()
        delimiter = 'const idToItem = '
        if template.count(delimiter) != 1:
            raise ValueError('batch fixture changed')
        (web / 'test/inventory-browser.jsx').write_text(
            template.split(delimiter)[0] + (HERE / 'selection.js').read_text())

    def validate(data):
        if (set(data) != {'samples', 'pages', 'errors', 'writes', 'checks'} or data['errors'] or
                data['writes'] or data['pages'] != 82 or data['checks'] != 4 or
                [row['size'] for row in data['samples']] != [0, 25, 2000]):
            raise ValueError('unexpected sample or browser failure')
        for row in data['samples']:
            for key, events in [('edit', 12), ('toggle', 2)]:
                phase = row[key]
                if (set(phase) != {'render', 'commit', 'visits', 'scans'} or
                        not all(type(v) is int and v >= 0 for v in phase.values()) or
                        not phase['render'] >= phase['commit'] >= events or
                        key == 'toggle' and phase['visits'] < max(1, row['size'])):
                    raise ValueError('missing or incomplete interaction counts')

    idle.instrument, idle.validate = instrument, validate
    idle.run(args)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ('src', 'chrome', 'output'):
        parser.add_argument('--' + name, type=Path, required=True)
    parser.add_argument('--warehouse', type=Path)
    parser.add_argument('--runner', type=Path)
    parser.add_argument('--array', default='selectedItems')
    run(parser.parse_args())
