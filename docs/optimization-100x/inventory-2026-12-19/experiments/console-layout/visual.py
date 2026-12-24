"""Capture sample states from a fresh, loopback-only instance of the project test."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile

HERE=Path(__file__).resolve().parent
POINTS = {
    'stock':'const search = checkStockToolbar();',
    'import':'check(calls.length===readsBeforeDrop,"preview issued an inventory request before saving");',
    'detail':'detailBody.scrollWidth <= detailBody.clientWidth + 1, "long detail overflowed or moved the footer");',
    'mapping':'check(mutations.length === writesBeforeManual, "reviewing upload target performed a mutation");',
    'receipt':'"manual outcomes not presented per selected identity");',
    'policy':'check(one(".inventory-page").textContent.includes("110%"),"capacity incorrectly clamped");',
    'history':'check(!selectedEntry() && !historyDetail(),"history expanded a record without an explicit selection");',
}
JS="""
async function sampleFixture(name) {
  check(!document.body.innerText.includes(secret), "synthetic material visible");
  const f=window.frameElement, r=f.getBoundingClientRect();
  const headings = name==="stock" ? [...stock().querySelectorAll("thead th")].slice(1).filter(n=>n.getClientRects().length) : [];
  const boxes = headings.map(n=>{const range=document.createRange();range.selectNodeContents(n);return range.getBoundingClientRect();});
  const gaps = boxes.slice(1).map((b,i)=>Math.floor(b.left-boxes[i].right));
  await new Promise(resume=>{
    parent.resumeFixtureView=()=>{
      delete parent.fixtureViewport;
      delete parent.resumeFixtureView;
      resume();
    };
    parent.fixtureViewport={Name:name, X:Math.round(r.x+f.clientLeft),Y:Math.round(r.y+f.clientTop),
      Width:innerWidth, Height:innerHeight, HeaderGaps:gaps, Overflow:document.documentElement.scrollWidth-innerWidth};
  });
}
"""
def once(src, old, new):
    if src.count(old)!=1: raise ValueError("changed checkpoint: "+old[:72])
    return src.replace(old,new)


def run(a):
    os.umask(0o077)
    src=a.src.resolve()
    console=src/'internal/console'
    out=a.output.resolve()
    if src==out or src in out.parents or len(set(a.widths))!=len(a.widths):
        raise ValueError("use a fresh external output directory and distinct widths")
    out.mkdir(mode=0o700,parents=True,exist_ok=False)
    env={k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_','AUDIT_'))}
    for key in ('GOPATH','GOCACHE','GOMODCACHE'):
        env[key]=subprocess.check_output(['go','env',key],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory(dir=out) as tmp:
        d=Path(tmp)
        for name in ('src','vendor','test'):
            shutil.copytree(src/'web'/name,d/'web'/name)
        f=d/'web/test/inventory-browser.jsx'
        js=f.read_text()
        for name,marker in POINTS.items():
            js=once(js,marker,marker+'\n  await sampleFixture('+json.dumps(name)+');')
        f.write_text(js+JS)
        assets=console/'frontend_inventory_browser_test.go'
        worker=console/'frontend_browser_cdp_test.go'
        (d/assets.name).write_text(once(assets.read_text(),'filepath.Abs("../../web")',
                                          'filepath.Abs('+json.dumps(str(d/'web'))+')'))
        text=worker.read_text()
        real_start=text.index("if options.RealTime {",text.index("clock := frontendBrowserVirtualClock{budgetMS: options.VirtualBudgetMS}"))
        real_end=text.index("} else {",real_start)
        real_loop="""if options.RealTime {
           runErr = scanInventoryView(ctx,client,session,options.Terminal)
        """
        text=text[:real_start]+real_loop+text[real_end:]
        (d/worker.name).write_text(text)
        temp=d/assets.name
        temp.write_text(once(temp.read_text(),'frontendBrowserPacedOptions{Executable:', 'frontendBrowserPacedOptions{RealTime:true,Executable:'))
        added=console/'zz_inventory_visual_test.go'
        if added.exists(): raise FileExistsError(added)
        files={str(f):str(d/f.name) for f in (assets,worker)}
        files[str(added)]=str(HERE/'checkpoints.gotxt')
        (d/'overlay.json').write_text(json.dumps({'Replace':files}))
        env.update(HOME=tmp,TMPDIR=tmp+'/',XDG_CACHE_HOME=tmp+'/cache',GOMAXPROCS='3',GOFLAGS='-p=2',
                   TZ='UTC',GOPROXY='off',GOWORK='off',AUDIT_SHOTS=str(out))
        pattern='^TestFrontendInventoryInBrowser$/^('+'|'.join(str(n) for n in a.widths)+')$'
        subprocess.run(['go','test','-v','-count=1','-mod=readonly','-timeout=10m',
                        '-overlay='+str(d/'overlay.json'),'-run',pattern,'./internal/console',
                        '-args','-upload-browser',str(a.chrome.resolve(strict=True))],env=env,cwd=src,check=True)
    if {x.name for x in out.iterdir()}!={f'{n}-{name}.png' for name in POINTS for n in a.widths}:
        raise RuntimeError('missing or extra synthetic view')


if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    for arg in ('src','chrome','output'): p.add_argument('--'+arg,type=Path,required=True)
    p.add_argument('--widths',type=int,nargs='+',choices=(320,390,1280,1440),default=[320,1280])
    run(p.parse_args())
