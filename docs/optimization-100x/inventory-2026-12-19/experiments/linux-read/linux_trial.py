"""Execute synthetic static binaries in a temporary, isolated Linux image."""
import argparse, json, os, re, secrets, shutil, subprocess, sys, tarfile, tempfile, time
from pathlib import Path
PROBES={'inventory':('TestAuditRead',['read.first','read.exact','read.cold','read.changed']),
        'replenish':('TestAuditHistory',['history.first','history.deep','history.cold','history.after-write'])}
TESTS={'privatefile':'TestLinuxVersion(LookupParity|RefusesAmbiguousTimestampTicks)',
    'inventory':'Test(PublicInventoryList.*|StateReadRechecksEveryAncestor|LegacyDeniedUploadRechecksReceiptOnWarmReads|InventoryCacheDropsRetiredDirectory)',
    'replenish':'Test(LinuxRunNameOrder|RunHistory(PagesAndOwnership|EqualTimes|RechecksEveryJournal|MalformedRows|WarmIndexRefusesUnsafeSubstitution|AtomicReplacementDuringEnumeration|FallbackRestoredDirectoryTime|CancelBeforeAndDuringScan|ConcurrentReadersAndReplacement|GroupRefresh|CrossProcess|ActiveInterruptedAndFinished|PartialOrderQueries|FallbackRejectsContinuousChanges))'}
REQUIRED={'privatefile':'TestLinuxVersionLookupParity','inventory':'TestPublicInventoryListInvalidationAndFallback','replenish':'TestLinuxRunNameOrder'}
SAMPLES={100:(130,12,60),1000:(75,8,45),10000:(32,3,20)}
def run(work,args):
    docker=shutil.which('docker')
    socket=args.socket.resolve()
    if not docker or not socket.is_socket():raise SystemExit("local Docker Unix socket missing")
    start=time.monotonic()
    deadline=start+202
    env={'PATH':os.environ['PATH'],'HOME':str(work),'DOCKER_CONFIG':str(work/'client')}
    (work/'client').mkdir()
    def engine(*command,**options):
        return subprocess.run([docker,'--host','unix://'+str(socket),*command],env=env,**options)
    if args.verify:
        plan=[(0,'candidate',pkg,0) for pkg in TESTS]
    else:
        plan=[]
        for turn in args.round:
            for size in args.size:
                for pkg in args.package:
                    for side in (['control','candidate'] if turn%2 else ['candidate','control']):
                        plan.append((turn,side,pkg,size))
    binaries=sorted(set(side+'-'+pkg+'.test' for turn,side,pkg,size in plan))
    archive=work/'tests.tar'
    with tarfile.open(archive,'w') as tar:
        for name in ['tmp','tests']:
            m=tarfile.TarInfo(name)
            m.type=tarfile.DIRTYPE; m.mode=0o1777 if name=='tmp' else 0o555
            tar.addfile(m)
        for name in binaries:
            f=args.binaries/name
            m=tarfile.TarInfo('tests/'+name)
            m.mode=0o555; m.size=f.stat().st_size
            with f.open('rb') as fp: tar.addfile(m,fp)
    nonce='inventory-linux-read-'+secrets.token_hex(12)
    platform='linux/arm64'
    with archive.open('rb') as fp:
        image=engine('image','import','--platform='+platform,'--message='+nonce,'-',stdin=fp,
                     stdout=subprocess.PIPE,check=True,timeout=30).stdout.decode().strip()
    if not re.fullmatch('sha256:[0-9a-f]{64}',image):raise RuntimeError('unexpected image import response')
    try:
        for turn,side,pkg,size in plan:
            suffix=f'{args.tag}-{size}-{turn}-{side}-{pkg}'
            logfile=args.out/(suffix+'.log')
            if logfile.exists(): raise ValueError('refusing to replace '+logfile.name)
            print('running',suffix,'stage seconds',round(time.monotonic()-start,2),flush=True)
            cmd=['run','--rm','--name='+nonce,'--pull=never','--platform='+platform,'--network=none','--read-only',
                '--tmpfs=/tmp:rw,nosuid,nodev,noexec,size=768m,mode=1777','--user=65534:65534',
                '--cap-drop=ALL','--security-opt=no-new-privileges','--pids-limit=128','--cpus=3',
                '--memory=1536m','--memory-swap=1536m','--log-driver=none','--workdir=/tmp',
                '--env=HOME=/tmp','--env=TMPDIR=/tmp','--env=TZ=UTC','--env=GOMAXPROCS=3','--env=GOGC=100']
            if args.verify:
                pattern=TESTS[pkg]
            else:
                pattern,cases=PROBES[pkg]
                warm,cold,change=SAMPLES[size]
                for k,v in dict(SIZE=size,SAMPLES=warm,COLD=cold,CHANGED=change,CASES=','.join(cases)).items():
                    cmd+=['--env=AUDIT_'+k+'='+str(v)]
            cmd+=['--entrypoint=/tests/'+side+'-'+pkg+'.test',image,'-test.v','-test.timeout=55s','-test.run=^'+pattern+'$']
            budget=min(65,deadline-time.monotonic())
            if budget<10: raise TimeoutError('stopping this stage before 4 minute lock bound')
            try:
                proc=engine(*cmd,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,timeout=budget)
            except subprocess.TimeoutExpired:
                engine('container','rm','--force',nonce,timeout=8,check=False)
                raise
            text=proc.stdout
            logfile.write_text(text)
            hits=set(re.findall(r'^--- PASS: (\w+) ',text,re.M))
            if proc.returncode or (REQUIRED[pkg] if args.verify else pattern) not in hits:
                print(text[-5000:],flush=True)
                raise RuntimeError('failed '+suffix)
            if args.verify:
                print('PASS',len(hits),'skipped',len(re.findall(r'^--- SKIP:',text,re.M)),flush=True)
            else:
                result={r['case']:r for r in (json.loads(line[6:]) for line in text.splitlines() if line.startswith('AUDIT '))}
                assert sorted(result)==sorted(cases)
                for key,r in result.items():
                    expect=cold if key.endswith('.cold') else change if key.endswith(('changed','after-write')) else warm
                    assert r['size']==size and len(r['ns'])==expect
                print('PASS',suffix,[round(result[k]['elapsed_ns']/1e6/len(result[k]['ns']),3) for k in cases],flush=True)
    finally:
        engine('image','rm',image,stdout=subprocess.DEVNULL,check=True,timeout=15)
        print('temporary test image removed, seconds',round(time.monotonic()-start,2),flush=True)
if __name__=='__main__':
    parser=argparse.ArgumentParser()
    parser.add_argument('--tag',required=True)
    parser.add_argument('--verify',action='store_true')
    parser.add_argument('--short',action='store_true')
    parser.add_argument('--tail',action='store_true')
    parser.add_argument('--socket',type=Path,required=True)
    parser.add_argument('--binaries',type=Path,required=True)
    parser.add_argument('--out',type=Path,required=True)
    parser.add_argument('--size',nargs='+',type=int,choices=SAMPLES,default=[100,1000,10000])
    parser.add_argument('--package',nargs='+',choices=PROBES,default=list(PROBES))
    parser.add_argument('--round',nargs='+',type=int,default=[1])
    args=parser.parse_args()
    if args.short:
        PROBES['replenish']=('TestAuditHistory',['history.first'])
        SAMPLES[100]=(1000,12,60)
        args.round=list(range(1,7))
        args.size=[100]
        args.package=['replenish']
    if args.tail:
        PROBES['inventory']=('TestAuditRead',['read.first','read.exact'])
        SAMPLES[10000]=(200,3,20)
        args.round=list(range(1,5))
        args.size=[10000]
        args.package=['inventory']
    if not re.fullmatch('[a-z0-9-]+',args.tag):raise ValueError(args.tag)
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='linux-public-trial-') as tmp:
        run(Path(tmp),args)
