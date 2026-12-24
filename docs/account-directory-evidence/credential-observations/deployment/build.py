#!/usr/bin/env python3
import os, json, hashlib, subprocess, datetime
from pathlib import Path
ROOT=Path('/Users/ceng/Downloads/toSub2-go-port-2026.11.17')
BASE=Path(__file__).resolve().parent

def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()
def sources():
    found={}
    for folder in ['cmd','internal','web/src','web/vendor']:
        for p in (ROOT/folder).rglob('*'):
            if not p.is_file() or 'dist' in p.parts or p.name.endswith('_test.go'):
                continue
            if folder in ['cmd','internal'] and p.suffix not in ('.go','.js'):
                continue
            found[str(p.relative_to(ROOT))]=sha(p)
    for name in ['go.mod','go.sum','web/index.html','docs/pure-go-runtime/THIRD_PARTY_NOTICES.txt','scripts/build-frontend.sh']:
        found[name]=sha(ROOT/name)
    return dict(sorted(found.items()))
def run(args,name,env):
    with (BASE/name).open('wb') as log:
        code=subprocess.run(args,cwd=ROOT,env=env,stdout=log,stderr=subprocess.STDOUT).returncode
    if code:
        raise RuntimeError(name+' failed: '+str(code))
    return code

env=dict(os.environ,GOMAXPROCS='2')
start=sources()
metadata={'sourceRoot':str(ROOT),'startTimeUTC':datetime.datetime.now(datetime.timezone.utc).isoformat(),'sourceFileCount':len(start),'target':'linux/arm64','GOMAXPROCS':2}
manifest=BASE/'build-source-manifest.tsv'
manifest.write_text(''.join(h+'\t'+p+'\n' for p,h in start.items()))
metadata['sourceManifestSHA256']=sha(manifest)
metadata['goVersion']=subprocess.check_output(['go','version'],cwd=ROOT,env=env,text=True).strip()
run(['go','build','-o',str(BASE/'build-web'),'./cmd/build-web'],'build-tool.log',env)
metadata['buildToolSHA256']=sha(BASE/'build-web')
metadata['frontendBuildExitCode']=run([str(BASE/'build-web')],'frontend-build.log',env)
metadata['resourceCheckExitCode']=run([str(BASE/'build-web'),'-check'],'resource-check.log',env)
metadata['linuxArm64BuildExitCode']=run([str(BASE/'build-web'),'-check','-build-go','-build-dir',str(BASE)],'compile.log',dict(env,CGO_ENABLED='0',GOOS='linux',GOARCH='arm64'))
metadata['keyInitBuildExitCode']=run(['go','build','-trimpath','-ldflags=-s -w','-o',str(BASE/'tosub2-key-init'),'./cmd/credential-key'],'key-init-build.log',dict(env,CGO_ENABLED='0',GOOS='linux',GOARCH='arm64'))
metadata['sourcesUnchangedDuringBuild']=start==sources()
if not metadata['sourcesUnchangedDuringBuild']:
    raise RuntimeError('Source changed during build; candidate cannot be published')
metadata['artifacts']={name:{'sha256':sha(BASE/name),'bytes':(BASE/name).stat().st_size} for name in ['tosub2','tosub2-key-init','AUTH_RUNTIME_THIRD_PARTY_NOTICES.txt']}
metadata['frontendAssets']={str(p.relative_to(ROOT)):sha(p) for folder in ['web/dist','cmd/tosub2/web/dist'] for p in sorted((ROOT/folder).rglob('*')) if p.is_file()}
metadata['finishedTimeUTC']=datetime.datetime.now(datetime.timezone.utc).isoformat()
(BASE/'build-metadata.json').write_text(json.dumps(metadata,ensure_ascii=False,indent=2)+'\n')
print(json.dumps({'build':'passed','binarySHA256':metadata['artifacts']['tosub2']['sha256'],'sourceFileCount':len(start)}))
