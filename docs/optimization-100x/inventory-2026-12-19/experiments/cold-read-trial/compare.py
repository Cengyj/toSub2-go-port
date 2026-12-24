from pathlib import Path
import csv,sys,json,statistics as st,math
text=Path('summary.py').read_text()
exec(text[text.index('def pct('):text.index('v=rows(')])
tag=sys.argv[1]
v=rows(tag+'.log')
table=[]
for c in (1,3):
 for phase in ['all','new-process','repeat']:
  samples=[r for r in v if r['concurrent']==c and r['mode']=='cold' and (phase=='all' or (r['turn']==0)==(phase=='new-process'))]
  for turn in ['all','1','2','3','4','5','6']:
   x=[r for r in samples if turn=='all' or r['pass']==turn]
   for side in ('current','verified','raw','mixed','assist','slim'):
    subset=[r for r in x if r['side']==side]
    if not subset: continue
    a=agg(subset)
    if side=='current':ref=a
    obj=dict(c=c,phase=phase,turn=turn,side=side,**a,throughput=round(a['groups_s']/ref['groups_s'],4),cpu=round(a['cpu_ms']/ref['cpu_ms'],4),size=round(a['alloc_bytes']/ref['alloc_bytes'],4))
    table.append(obj)
    if turn=='all':print(c,phase,side,a,'ratios',obj['throughput'],obj['cpu'],obj['size'])
output(tag+'.csv',table)
