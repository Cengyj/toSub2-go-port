from pathlib import Path
import csv,sys,json,statistics as st,math
def pct(v,p):return sorted(v)[math.ceil(len(v)*p/100)-1]
def rows(filename):
    return [json.loads(s[6:]) for s in Path(filename).read_text().splitlines() if s.startswith('POINT ')]
def agg(v):
    def ms(x):return round(x/1e6,3)
    walls=[r['ns'] for r in v]
    return dict(samples=len(v),groups_s=round(len(v)*1e9/sum(walls),3),mean_ms=ms(st.mean(walls)),p50=ms(pct(walls,50)),p95=ms(pct(walls,95)),p99=ms(pct(walls,99)),
      cpu_ms=ms(st.mean(r['user']+r['sys'] for r in v)),sys_ms=ms(st.mean(r['sys'] for r in v)),alloc_bytes=round(st.mean(r['bytes'] for r in v)),allocs=round(st.mean(r['allocs'] for r in v),1),gc=round(st.mean(r['gc'] for r in v),2))
def output(path,table):
    with open(path,'w') as fp:
        w=csv.DictWriter(fp,fieldnames=list(table[0]));w.writeheader();w.writerows(table)
v=rows('base.log')
assert len(v)==22
base=[]
for who in ['old','current','profile']:
 for position in [0,1]:
    series=[r for r in v if r['side']==who and min(r['turn'],1)==position]
    info=agg(series)
    print(who,position,info)
    base.append(dict(side=who,first_in_process=int(position==0),**info))
    if who=='profile':
        for j,label in enumerate(['Openat','NewFile','Stat1','Verify','ReadSized','DecodeInventoryMetadata','Stat2','project','Close']):
            tt=sum(r['stage'][j] for r in series)
            print(label,round(tt/len(series)/1e6,3),round(100*tt/sum(r['ns'] for r in series),2))
        assert all(r['stage'][10]==10000 and r['stage'][11]==0 for r in series)
output('base.csv',base)
if len(sys.argv)<2:quit()
fn=sys.argv[1]
new=sys.argv[2] if len(sys.argv)>2 else 'overlap'
v=rows(fn)
result=[]
for mode in ['cold','warm']:
 for c in [1,3]:
    keys=[str(i) for i in range(1,7 if mode=='cold' else 5)]
    for i in ['all']+keys:
        vals=[]
        for who in ['current',new]:
            x=[r for r in v if r['side']==who and r['concurrent']==c and r['mode']==mode and (i=='all' or r['pass']==i)]
            if not x: continue
            a=agg(x)
            result.append(dict(mode=mode,concurrent=c,side=who,iteration=i,**a));vals.append(a)
        if len(vals)==2:
            old,newrow=vals
            print(mode,c,i,*(f'{k}={newrow[k]/old[k]:.3f}' for k in ['groups_s','cpu_ms','alloc_bytes','allocs','p95']))
output('slim-all.csv' if new=='slim' else Path(fn).with_suffix('.csv'),result)
