#!/usr/bin/env python3
"""Measure the owned Chrome target on separate runs. Ignore timing data from instrumented browsers."""
import json
from pathlib import Path
import os
import subprocess
import sys
import tempfile

here=Path(__file__).resolve().parent
root=Path.cwd()
old=Path(sys.argv[1]).resolve()
settled=sys.argv[2:]==["--settled"]
assert (settled or len(sys.argv)==2) and old!=root and 'BROWSER_BIN' in os.environ
env=dict(os.environ,GOPROXY="off",GOWORK="off",GOTELEMETRY="off",GOMAXPROCS="12",
         TOSUB2_APP_WINDOWS="2" if settled else "1",TOSUB2_APP_CHANGES="1",TOSUB2_APP_PAGES="inventory",
         TOSUB2_APP_DRIVER=str(root/"web/test/account-page-scope.jsx"))
with tempfile.TemporaryDirectory(prefix="renderer-counts-") as work:
    tmp=Path(work)
    trees={"old":old,"new":root}
    if settled: env["TOSUB2_RENDER_SETTLE"]="1"
    for side,tree in trees.items():
        pkg=tree/"internal/console"
        path=pkg/"frontend_browser_cdp_test.go"
        body=path.read_text()
        start=body.index("if options.RealTime {\n\t\tselect {")
        end=body.index("} else {",start)
        body=body[:start]+"if options.RealTime {\n runErr=observeRenderer(ctx,client,session,options.Terminal)\n"+body[end:]
        assert body.count("observeRenderer(")==1
        modified=tmp/(side+"-browser.go")
        modified.write_text(body)
        files={str(path):str(modified),str(pkg/"measure_renderer_test.go"):str(here/"renderer.gotxt")}
        if side=="old":
            driver=Path("internal/console/frontend_account_page_scope_browser_test.go")
            assert not (tree/driver).exists()
            files[str(tree/driver)]=str(root/driver)
        manifest=tmp/(side+".json")
        manifest.write_text(json.dumps({"Replace":files}))
        subprocess.run(["go","test","-buildvcs=false","-overlay="+str(manifest),"-c","-o",str(tmp/side),"./internal/console"],
                       env=dict(env,PWD=str(tree)),cwd=tree,check=True)
    for tag,case in [("component","LocalReadTiming"),("app","AccountPageScope")]:
        for index in range(1,10 if settled else 6):
            for side in (("old","new") if index%2 else ("new","old")):
                pkg=trees[side]/"internal/console"
                cmd=[str(tmp/side),"-test.v","-test.count=1","-test.timeout=4m",
                     "-test.run=^TestFrontend"+case+"InBrowser$","-upload-browser",env["BROWSER_BIN"]]
                res=subprocess.run(cmd,cwd=pkg,env=dict(env,PWD=str(pkg)),stdout=subprocess.PIPE,text=True)
                if res.returncode or "\nPASS\n" not in res.stdout or "SKIP" in res.stdout:
                    for line in res.stdout.splitlines():
                        if "FAIL" in line or "renderer" in line or "fixture phase=" in line:
                            print(line,file=sys.stderr)
                    raise SystemExit("incomplete renderer run")
                record,=[json.loads(line.split("renderer-metrics ",1)[1]) for line in res.stdout.splitlines() if "renderer-metrics " in line]
                print(json.dumps(dict(record,side=side,round=index,case=tag),sort_keys=True),flush=True)
