from pathlib import Path
import json,sys,shutil,subprocess
D=Path(__file__).resolve().parent
root=Path(sys.argv[1]).resolve()
work=Path(sys.argv[2]).resolve()
base=root/'internal/inventory'
out=work/'internal/inventory'
out.mkdir(parents=True,exist_ok=True)
for file in ['list.go','scan.go','repository.go']:
    shutil.copyfile(base/file,out/file)
subprocess.run(['git','apply','--no-index',str(D/'candidate.patch')],cwd=work,check=True)
original=(base/'list.go').read_text()
original=original[original.index('func (r *Repository) List('):original.index('// Reuse one request-local buffer')].replace(') List(',') controlList(').replace('r.scanRecords(ctx)','r.controlScanRecords(ctx)')
scan=(base/'scan.go').read_text()
scan=scan[scan.index('func (r *Repository) scanRecords('):scan.index('// Normal removals')].replace(') scanRecords(',') controlScanRecords(')
(out/'list.go').write_text((out/'list.go').read_text().replace(') List(',') candidateList('))
(out/'zz_compare.go').write_text('''package inventory
import ("bytes"; "context"; "path/filepath"; "strings"; "sync/atomic"; "time")
var TrialCandidate atomic.Bool
var TrialScans, TrialCalls atomic.Int64
var TrialAt [3]atomic.Int64
var trialEpoch=time.Now()
func (r *Repository) List(ctx context.Context, q Query) (Page,error) {
    at:=time.Since(trialEpoch).Nanoseconds()
    if i:=TrialCalls.Add(1)-1; i<3 { TrialAt[i].Store(at) }
    if TrialCandidate.Load() { return r.candidateList(ctx,q) }
    return r.controlList(ctx,q)
}
'''+original+scan)
source=(base/'scan_darwin.go').read_text()
sig='func (r *Repository) scanDirectory(ctx context.Context, dir string) ([]*record, error) {'
assert source.count(sig)==1
(out/'scan_darwin.go').write_text(source.replace(sig,sig+'\n\tTrialScans.Add(1)'))
overlay={str(base/f.name):str(f) for f in out.glob('*.go') if not f.name.endswith('_test.go')}
overlay[str(root/'internal/console/zz_overlap_test.go')]=str(D/'probe.gotxt')
(work/'overlay.json').write_text(json.dumps({'Replace':overlay}))
