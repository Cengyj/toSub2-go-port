import csv,json,sys
from pathlib import Path
d=Path(sys.argv[1])
rows=[]
for stage in ('before','after','downgrade'):
 for line in (d/(stage+'.jsonl')).read_text().splitlines():
  data=json.loads(line)
  row={k: v for k,v in data.items() if not isinstance(v,dict)}
  for phase,x in data.items():
   if isinstance(x,dict):
    for k,v in x.items():
     row[phase+'_'+k]=v
  rows.append(row)
col=['stage','target','case','n','scheduled','outcome','encoded_bytes','stored_bytes','previous_bytes','count_read']
col.extend(k for k in rows[0] if k not in col)
with (d/'results.csv').open('w',newline='') as f:
 out=csv.DictWriter(f,fieldnames=col)
 out.writeheader()
 out.writerows(rows)
for row in rows:
 print(*(row.get(k,'-') for k in ('stage','target','case','n','outcome','encoded_bytes','stored_bytes','count_read')),*[round(row.get(k,0)/1e6,2) for k in ('write_elapsed_ns','write_cpu_ns','write_alloc_bytes','cold_read_elapsed_ns','cold_read_cpu_ns','cold_read_alloc_bytes')])
