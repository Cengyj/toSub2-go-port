#!/usr/bin/env python3
"""Collect rendered text bounds and read-retry behavior on a loopback fixture."""
import argparse
import csv
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
WIDTHS = [320,350,360,375,390,400,414,460,480,520,560,599,600,620,640,650,680,700,720,750,768,780,800,815,827,
          839,850,859,860,861,880,900,915,930,960,980,1000,1024,1040,1060,1080,1100,1120,1140,1152,1160,1175,
          1190,1200,1210,1220,1240,1260,1280,1300,1320,1350,1366,1400,1440,1500,1536]
STATES = ['default','selected','filtered','filtered-selected']
FIELDS = ('state viewport table visible_text_columns page_overflow header_height min_text_gap min_cell_end_gutter '
          'max_time_spill search_space placeholder_width toolbar_height toolbar_spill toolbar_overlap').split()
RETRY = dict(busy=True,update=True,locked=True,assertedStale=True,unchanged=True,freshRequests=2,repeated=0,
             recovered=True,writes=0)

def once(src,old,new):
    if src.count(old)!=1:
        raise ValueError('changed source marker: '+old)
    return src.replace(old,new)

def capture(template, mode, env, d, src, chrome, layout):
    go = src/'internal/console/frontend_inventory_browser_test.go'
    fixture = d/'web/test/inventory-browser.jsx'
    if mode=='geometry':
        marker = 'const search = checkStockToolbar();'
        script = once(template,marker,marker+'\n  return sampleStockControls('+json.dumps(layout)+');')
        script += '\n'+(HERE/'states.js').read_text()
    else:
        marker = '"late history reply replaced selected target or its detail");'
        script = once(template,marker,marker+'\n'+(HERE/'retry.js').read_text())
    fixture.write_text(script)
    overlay = d/'overlay.json'
    code = once(go.read_text(),'filepath.Abs("../../web")','filepath.Abs('+json.dumps(str(d/'web'))+')')
    label = 'case "POST /capture":'
    code = once(code,label,'''case "POST /layout":
        data, err:=io.ReadAll(http.MaxBytesReader(w,r.Body,65536))
        if err != nil || !json.Valid(data) {unexpected.Add(1)} else {fmt.Printf("VIEWS %s\\n",data)}
        w.WriteHeader(http.StatusNoContent)
    '''+label)
    (d/go.name).write_text(code)
    overlay.write_text(json.dumps({'Replace':{str(go):str(d/go.name)}}))
    cmd = ['go','test','-v','-count=1','-mod=readonly','-timeout=3m','-overlay='+str(overlay),
           '-run','^TestFrontendInventoryInBrowser$/^1280$/^light$','./internal/console','-args',
           '-upload-browser',str(chrome.resolve(strict=True))]
    p = subprocess.run(cmd,cwd=src,env=env,text=True,capture_output=True)
    if p.returncode:
        print(p.stdout[-1800:],p.stderr[-1500:])
        raise SystemExit(p.returncode)
    lines = [json.loads(k[6:]) for k in p.stdout.splitlines() if k.startswith('VIEWS ')]
    if len(lines)!=1 or '--- PASS: TestFrontendInventoryInBrowser' not in p.stdout or 'SKIP' in p.stdout:
        raise ValueError('missing or repeated '+mode+' capture')
    return lines[0]

def check_geometry(rows):
    if [r[:2] for r in rows]!=[[s,w] for s in STATES for w in WIDTHS]:
        raise ValueError('missing or unordered state/width')
    for r in rows:
        if len(r)!=len(FIELDS) or any(type(n)!=int for i,n in enumerate(r) if i and not (i==6 and n is None)):
            raise ValueError('bad layout fields')
        if not (r[2]>0 and r[3] in (1,7) and r[4]>=0 and r[5]>0 and (r[3]==1)==(r[6] is None)
                and r[10]>0 and r[11]>0 and r[13] in (0,1)):
            raise ValueError('bad layout dimensions')

def check_retry(item):
    if (set(item)!=set(RETRY) or any(type(item[k])!=type(v) for k,v in RETRY.items())
            or item['freshRequests']!=2 or item['writes'] or not item['recovered'] or item['repeated'] not in (0,1)):
        raise ValueError('incomplete failed retry or unexpected mutation')

def run(a):
    os.umask(0o077)
    src,out = a.src.resolve(),a.output.resolve()
    if out==src or src in out.parents:
        raise ValueError('use a new external output directory')
    out.mkdir(mode=0o700,parents=True,exist_ok=False)
    env = {k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_','AUDIT_'))}
    for key in ('GOPATH','GOCACHE','GOMODCACHE'):
        env[key] = subprocess.check_output(['go','env',key],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory(dir=out) as temp:
        d=Path(temp)
        for name in ('src','test','vendor'):
            shutil.copytree(src/'web'/name,d/'web'/name)
        env.update(HOME=temp,TMPDIR=temp+'/',XDG_CACHE_HOME=temp+'/cache',GOMAXPROCS='3',
                   GOFLAGS='-p=2',TZ='UTC',GOPROXY='off',GOWORK='off')
        template = (d/'web/test/inventory-browser.jsx').read_text()
        rows = capture(template,'geometry',env,d,src,a.chrome,a.layout)
        check_geometry(rows)
        item = capture(template,'retry',env,d,src,a.chrome,a.layout)
        check_retry(item)
        if a.layout != "regular":
            (out/'layout.txt').write_text(a.layout+'\n')
        with (out/'widths.csv').open('x',newline='') as f:
            w=csv.writer(f,lineterminator='\n')
            w.writerow(FIELDS)
            w.writerows(rows)
        (out/'result.json').write_text(json.dumps(item,indent=2,sort_keys=True)+'\n')

if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    for k in ('src','output','chrome'):
        parser.add_argument('--'+k,required=True,type=Path)
    parser.add_argument('--layout', choices=('regular','settled','wide'), default='regular')
    run(parser.parse_args())
