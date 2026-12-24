"""Offline checks against a successful paired visit. No Chrome or server needed."""
import copy
import csv
import json
from pathlib import Path
import sys
import tempfile
from summarize import summarize

def test(raw):
    rows = [json.loads(line) for line in raw.read_text().splitlines()]
    with tempfile.TemporaryDirectory() as tmp:
        td = Path(tmp)
        summarize(rows,td)
        for name in ('requests.csv','visits.csv','latency.csv'):
            if (raw.parent/name).read_bytes()!=(td/name).read_bytes():
                raise AssertionError(name+' not reproducible')
        def reject(fn):
            damaged=copy.deepcopy(rows)
            fn(damaged)
            try:
                summarize(damaged,td)
            except ValueError:
                return
            raise AssertionError('false positive')
        reject(lambda values:values.pop())
        reject(lambda values:values.reverse())
        reject(lambda values:values[0]['receipt']['steps'].pop(3))
        reject(lambda values:values[0].update(remote_calls=1))
        reject(lambda values:values[0]['receipt']['steps'][1].update(ready_us=9999999999))
        reject(lambda values:values[1]['hashes'].update(**{'seed.go':'1'*64}))
        reject(lambda values:next(q for q in values[0]['requests'] if q['route']=='detail').update(bytes=1))
        reject(lambda values:values[0]['receipt'].update(outcome='driver_deadline'))
        # Exercise the report boundary even if no real visit happened to time out.
        timeout=copy.deepcopy(rows)
        partial=timeout[0]
        failed=partial['receipt']['steps'][0]
        failed.pop('frame_us')
        failed.pop('ready_us')
        failed.update(failed_us=10004000)
        partial['receipt'].update(outcome='ui_timeout',steps=[failed])
        summarize(timeout,td)
        with (td/'latency.csv').open(encoding='utf-8-sig') as f:
            for row in csv.DictReader(f):
                if int(row['n'])==partial['n'] and (row['complete']!='False' or row.get('p50_speedup')):
                    raise AssertionError('partial visit incorrectly paired')
        print('offline CSV replay, 8 invalid inputs and timeout exclusion passed')

if __name__=='__main__':
    test(Path(sys.argv[1]))
