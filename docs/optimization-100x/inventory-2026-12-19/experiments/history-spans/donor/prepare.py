"""Generate one test-only overlay for an existing range experiment or unmodified stage."""
import argparse
import json
from pathlib import Path

here = Path(__file__).resolve().parent
parser = argparse.ArgumentParser()
parser.add_argument('--src', type=Path, required=True)
parser.add_argument('--out', type=Path, required=True)
parser.add_argument('--variant', choices=('base', 'fixed6', 'stable', 'remainder', 'distinct', 'sparse'), required=True)
parser.add_argument('--overlay', type=Path)
parser.add_argument('--last', type=int, choices=(1,780), default=780)
args = parser.parse_args()
src = args.src.resolve(strict=True) / 'internal/replenish'
out = args.out.resolve()
if bool(args.overlay) != (args.variant != 'base'):
    parser.error('supply --overlay only for a modified source')
mapping = {}
if args.overlay:
    original = json.loads(args.overlay.read_text())['Replace']
    for a,b in original.items():
        if Path(a).parent != src:
            parser.error('overlay belongs to another snapshot')
        if Path(a).name.startswith('zz_audit_'):
            continue
        if Path(a).name not in ('run_append.go', 'run_order.go', 'run_ranges.go', 'run_ranges_test.go', 'run_scope_test.go', 'zz_range_quota_test.go'):
            parser.error('unexpected overlay entry '+Path(a).name)
        mapping[a] = str(Path(b).resolve(strict=True))
    if str(src/'run_ranges.go') not in mapping:
        parser.error('overlay must replace run_ranges.go')
origin = src/'storage.go'
storage = origin.read_text()
signature = 'func (s *Service) readJournal(target, id string, r *Run) ([]byte, os.FileInfo, error) {'
start = storage.index(signature)
end = storage.index('\n}', start)
fragment = storage[start:end]
anchor = 'return data, info, nil'
if fragment.count(anchor)!=1 or 'auditRangeRead' in storage:
    parser.error('unexpected storage.go shape')
fragment = fragment.replace(anchor,'''if auditRangeRead != nil {
		auditRangeRead(s, target, id)
	}
	return data, info, nil''')
storage = storage[:start]+fragment+storage[end:]+'\nvar auditRangeRead func(*Service, string, string)\n'
test = (here/'eviction.gotxt').read_text().replace('__DONOR_VARIANT__DONOR_',args.variant).replace('__DONOR_LAST__DONOR_',str(args.last)).replace('__DONOR_READS__DONOR_','1017' if args.variant=='stable' else '0')
testname = 'zz_donor_eviction_test.go'
if (src/testname).exists():
    parser.error('test collision')
out.mkdir(parents=True,exist_ok=False)
for name,data in [('storage.go',storage),(testname,test)]:
    (out/name).write_text(data)
    mapping[str(src/name)] = str(out/name)
(out/'overlay.json').write_text(json.dumps({'Replace':mapping},indent=2)+'\n')
