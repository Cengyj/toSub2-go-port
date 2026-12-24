"""Compare the same changed packet using the original test's first span and the forced range path."""
from pathlib import Path
import json,argparse,subprocess,os
root=Path(__file__).resolve().parent
ap=argparse.ArgumentParser()
for arg in ['src','build','out']:ap.add_argument('--'+arg,type=Path,required=True)
args=ap.parse_args()
stage=args.src.resolve()
build=args.build.resolve()
out=args.out.resolve()
out.mkdir(parents=True,exist_ok=False)
k=str(stage/'internal/replenish/run_ranges_test.go')
for variant in ('stable','fixed','extra'):
    mapping=json.loads((build/("test1" if variant=="stable" else "test2")/variant/'replenish.json').read_text())['Replace']
    data=Path(mapping[k]).read_text()
    start=data.index('// Keep the same interior quartile')
    end=data.index('run, err := s.loadRun(',start)
    data=data[:start]+'''if span < 8 || span > 16 {
                continue
            }
            '''+data[end:]
    data=data.replace("run.At = historyRun(50000).At",'''actual := -1
            for n, item := range fullHistory(t,s,"cpa","") {
                if item.OperationID == name.id() { actual = n; break }
            }
            if actual < 0 { t.Fatal("missing original row") }
            run.At = historyRun(50000).At''',1)
    start=data.index('if rank < runHeadSize')
    end=data.index('\n\t\t\treturn',start)
    replace='''_, chosenErr := now.pageKeys(t.Context(), rank, rank+1)
            _, _, internalErr := now.rangeKeys(t.Context(),nil,0,rank,rank+1)
            interior := rank >= runHeadSize && rank < now.walk.total-runHeadSize
            keys, rowErr := now.pageKeys(t.Context(), actual, actual+1)
            if rowErr == nil {
                if len(keys)!=1 || keys[0].name!=name { t.Fatal("wrong selected row") }
                _, _, rowErr = s.loadRunPage(t.Context(), "", keys, now.walk.total)
            }
            if !errors.Is(rowErr, errRunRetry) { t.Fatal("changed selected row was not rejected", rowErr) }
            t.Logf("PROBE actual=%d selected_retried=true", actual)
            t.Logf("PROBE span=%d rank=%d edge_size=%d interior=%t route_retried=%t range_retried=%t",span,rank,runHeadSize,interior,errors.Is(chosenErr,errRunRetry),errors.Is(internalErr,errRunRetry))
            if !errors.Is(internalErr,errRunRetry) || (interior && !errors.Is(chosenErr,errRunRetry)) || (!interior && chosenErr!=nil) {
                t.Fatal("different outcome",chosenErr,internalErr)
            }'''
    source=out/(variant+'_test.go')
    source.write_text(data[:start]+replace+data[end:])
    mapping[k]=str(source)
    spec=out/(variant+'.json')
    spec.write_text(json.dumps(dict(Replace=mapping)))
    print(variant,flush=True)
    subprocess.run(['go','test','-count=1','-mod=readonly','-overlay='+str(spec),'-run','^TestRunHistoryRangePages$','-v','./internal/replenish'],check=True,cwd=stage,env=dict(os.environ,GOPROXY='off',GOWORK='off',GOMAXPROCS='3',GOFLAGS='-p=2'))
