"""Recompute the two independent matched List series. Timings stay separate."""
from pathlib import Path
import argparse,csv,io
from measure import summarize

def check(path):
    rows=list(summarize((path/'raw.txt').read_text(),[(100,80),(1000,25),(10000,8),(100000,2)]))
    buf=io.StringIO(newline='')
    writer=csv.DictWriter(buf,fieldnames=rows[0])
    writer.writeheader()
    writer.writerows(rows)
    if buf.getvalue().encode()!=(path/'summary.csv').read_bytes():
        raise ValueError('inconsistent summary')
    return rows

if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('inputs',nargs='+',type=Path)
    for source in parser.parse_args().inputs:
        rows=check(source)
        print(source.name,len(rows),'cases',sum(row['trial_samples'] for row in rows),'requests per side')
        for row in rows:
            if row['size']==100000:
                print('{case} {base_wall_ms_op:.3f} -> {trial_wall_ms_op:.3f} ms/op, {throughput_ratio:.3f}x, {trial_wins} wins'.format(**row))
