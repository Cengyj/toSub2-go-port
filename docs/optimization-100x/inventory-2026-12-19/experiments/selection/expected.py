from pathlib import Path
import json,sys
def require(cond):
 if not cond: raise ValueError('unexpected selection counts or behavior')
def check(folder):
 a,b,c,d=[json.loads((folder/v/'result.json').read_text()) for v in ['old1','new1','new2','old2']]
 require(a==d and b==c)
 for v in [a,b]:
  require([v[x] for x in ('pages','errors','writes','checks')]==[82,0,0,4])
  require([x['size'] for x in v['samples']]==[0,25,2000])
 for x,y in zip(a['samples'],b['samples']):
  n=x['size']
  require(x['toggle']==y['toggle'])
  for v in [x,y]:
   for key,k in [('edit',12),('toggle',2)]:
    sample=v[key]
    require(sample['render']==sample['commit']==k)
  require(x['edit']['visits']==(12*(n*7+1) if n else 0))
  require(x['edit']['scans']==96)
  require(not y['edit']['visits'] and not y['edit']['scans'])
  print(n,x['edit'],y['edit'],y['toggle'])
if __name__=='__main__':check(Path(sys.argv[1]))
