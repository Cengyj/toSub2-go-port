#!/usr/bin/env python3
"""Build Go test overlays without changing either measured source tree."""
import argparse, ctypes, json, os, subprocess, sys, tempfile, time
from pathlib import Path
D=Path(__file__).resolve().parent
TESTS={'Read':'inventory','Write':'inventory','History':'replenish','HistoryBody':'replenish','Policy':'replenish','Boundary':'replenish','Guard':'jobs','Restore':'jobs','HTTP':'console','Polling':'console','Recent':'console','Browser':'console','Lifecycle':'console','Remote':'inventoryremote'}
def usage(pid):
    if sys.platform=='darwin':
        data=(ctypes.c_uint64*20)()
        if ctypes.CDLL('/usr/lib/libproc.dylib').proc_pid_rusage(pid,2,ctypes.byref(data))==0:
            return dict(rss=data[8], footprint=data[9],disk_read=data[18],disk_write=data[19])
    elif sys.platform.startswith('linux'):
        io=dict(l.strip().split(': ') for l in Path('/proc/%d/io'%pid).read_text().splitlines())
        return dict(disk_read=int(io['read_bytes']),disk_write=int(io['write_bytes']))
    return {}
def compile_probe(src,build,pkg,env):
    build.mkdir(exist_ok=True,parents=True)
    common=build/(pkg+'_shared.go')
    common.write_text((D/'shared.gotxt').read_text().replace('package audit','package '+pkg,1))
    files={x.stem:x for x in sorted(D.glob(pkg+'_*.gotxt'))}
    if pkg=='replenish':
        from probe_compat import policy_source
        policy=build/'replenish_policy.go'
        policy.write_text(policy_source(src, files[policy.stem]))
        files[policy.stem]=policy
    files[common.stem]=common
    overlay=build/(pkg+'.json')
    overlay.write_text(json.dumps({'Replace':{str(src/'internal'/pkg/('zz_audit_'+k+'_test.go')):str(v) for k,v in files.items()}}))
    subprocess.run(['go','test','-c','-overlay='+str(overlay),'-o',str(build/(pkg+'.test')),'./internal/'+pkg],cwd=src,env=env,check=True)
def run(args,env,build,pkg,src):
    cmd=[str(build/(pkg+'.test')),'-test.run=^TestAudit'+args.test+'$','-test.v','-test.timeout=8h']
    if args.test=='Browser':
        cmd+=['-upload-browser',args.chrome]
    if args.focus:
        env.update(AUDIT_FOCUS=args.focus,AUDIT_PROFILE=str(Path(args.profile).resolve()))
    elif args.profile:
        cmd+=['-test.cpuprofile='+str(Path(args.profile).resolve())]
    env.update(AUDIT_BATCH_READ='1' if args.batch_read else '0',TOSUB2_AUDIT_BOUNDARY_EXPECT_OK='1' if args.large_observation else '0',AUDIT_IPC='1',AUDIT_SAMPLES=str(args.samples),AUDIT_SIZE=str(args.size),AUDIT_CASES=args.cases)
    result=[]; extras=[]; before={};after={}
    md=dict(variant=args.variant,round=args.round,test=args.test,split=env.get('TOSUB2_AUDIT_HISTORY_SPLIT')=='1',procs=env['GOMAXPROCS'],start=time.time(),load=os.getloadavg())
    with subprocess.Popen(cmd,cwd=src/'internal'/pkg,env=env,stdout=subprocess.PIPE,stdin=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,bufsize=1) as proc:
        for line in proc.stdout:
            if line.startswith('AUDITPOINT '):
                _,name,start=line.split()
                (before if start=='true' else after)[name]=usage(proc.pid)
                proc.stdin.write('!')
                proc.stdin.flush()
            elif line.startswith('AUDIT '):
                r=json.loads(line[6:]);key=r['case']
                r.update(md,begin=before[key],end=after[key])
                result.append(r)
                s=sorted(r['ns']);print(args.variant,args.round,key,r['size'],len(s),*[round(s[(len(s)*p+99)//100-1]/1e6,4) for p in (50,95,99)],round(r['alloc_bytes']/len(s)),round((r['user_ns']+r['system_ns'])/len(s)/1e6,4),flush=True)
            elif line.startswith(('AUDITLIMIT ','AUDITBROWSER ','AUDITHTTP ')):
                kind,data=line.split(' ',1); extras.append(dict(md,kind=kind,size=args.size,values=json.loads(data)))
                print(kind,len(data),flush=True)
            else:
                print(line.rstrip(),file=sys.stderr,flush=True)
        if proc.wait()!=0 or not result and not extras:
            raise SystemExit('measurement failed or selected no samples')
    with open(args.output,'a',encoding='utf-8') as f:
        for r in result+extras:
            f.write(json.dumps(r,separators=(',',':'))+'\n')
def main():
    a=argparse.ArgumentParser()
    a.add_argument('--src',type=Path,default=Path.cwd())
    a.add_argument('--build',type=Path,required=True)
    a.add_argument('--compile',action='store_true')
    a.add_argument('--test',choices=TESTS,required=True)
    a.add_argument('--cases',default='')
    a.add_argument('--size',type=int,default=100)
    a.add_argument('--samples',type=int,default=1)
    a.add_argument('--variant',default='trial')
    a.add_argument('--round',type=int,default=1)
    a.add_argument('--profile')
    a.add_argument('--focus')
    a.add_argument('--batch-read',action='store_true')
    a.add_argument('--large-observation',action='store_true')
    a.add_argument('--output',default='results.jsonl')
    a.add_argument('--chrome',default='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome')
    args=a.parse_args();pkg=TESTS[args.test]
    if not 0<args.size<=1000000 or not 0<args.samples<=100000: a.error('invalid size or samples')
    src,build=args.src.resolve(),args.build.resolve()
    with tempfile.TemporaryDirectory(prefix='isolated-inventory-') as path:
        env={k:v for k,v in os.environ.items() if not k.startswith(('SUB2API_', 'TOSUB2_','AUDIT_')) or k=='TOSUB2_AUDIT_HISTORY_SPLIT'}
        for k in ['GOPATH','GOMODCACHE','GOCACHE']:
            env[k]=subprocess.check_output(['go','env',k],cwd=src,text=True).strip()
        env.update(HOME=path,XDG_CACHE_HOME=path+'/cache',TMPDIR=path+'/',GOMAXPROCS='4',GOGC='100',TZ='UTC',GOFLAGS='-p=3')
        os.umask(0o077)
        if args.compile:compile_probe(src,build,pkg,env)
        else:run(args,env,build,pkg,src)
if __name__=='__main__': main()
