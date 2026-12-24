from pathlib import Path
import csv,sys,json,statistics as st,math
text=Path('summary.py').read_text()
exec(text[text.index('def pct('):text.index('v=rows(')])
v=rows('warm.log')
assert len(v)==1920
out=[]
for c in (1,3):
 for sample in ['all']+[str(i) for i in range(1,9)]:
  for side in ('current','slim'):
   x=[r for r in v if r['side']==side and r['concurrent']==c and (sample=='all' or r['pass']==sample)]
   a=agg(x)
   if side=='current':ref=a
   out.append(dict(c=c,turn=sample,side=side,**a,throughput=round(a['groups_s']/ref['groups_s'],4),cpu=round(a['cpu_ms']/ref['cpu_ms'],4)))
   if sample=='all':print(out[-1])
   elif side=='slim':print(c,sample,out[-1]['throughput'],out[-1]['cpu'],round(a['p95']/ref['p95'],4))
output('warm.csv',out)
