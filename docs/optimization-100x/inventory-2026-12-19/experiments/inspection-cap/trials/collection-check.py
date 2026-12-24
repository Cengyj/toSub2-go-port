from pathlib import Path
import json,sys,tempfile,subprocess,os
home=Path(__file__).resolve().parent
dest=Path(sys.argv[1])
os.umask(0o077);dest.mkdir(exist_ok=False)
env={k:v for k,v in os.environ.items() if not k.startswith('TOSUB2_')}
env.update(GOMAXPROCS='4',GOGC='100',GOFLAGS='-p=3',GOPROXY='off',GOWORK='off',TZ='UTC')
for name in sys.argv[2:]:
 root=Path(name).resolve()
 with tempfile.TemporaryDirectory(prefix="audit-legacy-") as tmp:
  overlay=Path(tmp)/'map.json'
  overlay.write_text(json.dumps({'Replace':{str(root/'internal/authmaterial/zz_legacy_test.go'):str(home/'collection.go.in')}}))
  result=subprocess.run(['go','test','-v','-count=1','-overlay='+str(overlay),'-run','^TestAuditCollectionLegacy$','./internal/authmaterial'],env=env,cwd=root,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True)
  (dest/(root.name+'.log')).write_text(result.stdout)
  print(root.name,result.stdout,flush=True)
  result.check_returncode()
