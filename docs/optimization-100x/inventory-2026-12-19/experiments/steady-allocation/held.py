"""macOS process footprint and Go stack at an in-flight enumeration barrier."""
import argparse, gzip, hashlib, json, os, re, statistics, subprocess, sys, tempfile
from pathlib import Path
from variants import isolated_env, overlay

HERE=Path(__file__).resolve().parent
SIZES=[1,4,16,64]
VARIANTS=['base','s32','s48','s56','stack']
SMALL=['base','s16','s20','s24','s28']
STAGES=['ready','held','released']

def plan(variants):
    for n in SIZES:
        for r in range(1,5):
            for tag in variants[::1 if r%2 else -1]:
                yield n,r,tag

def build(src,folder,tag,env):
    d=folder/tag
    d.mkdir()
    files=overlay(src,tag,d,env)
    target=src/'internal/privatefile/zz_test_held_buffers_test.go'
    if target.exists():raise FileExistsError(target)
    files[str(target)]=str(HERE/'held.gotxt')
    overlayfile=d/'overlay.json'
    overlayfile.write_text(json.dumps({'Replace':files}))
    binary=d/'held.test'
    subprocess.run(['go','test','-mod=readonly','-c','-overlay='+str(overlayfile),'-o',str(binary),'./internal/privatefile'],
        cwd=src,env=env,check=True)
    return binary,hashlib.sha256(binary.read_bytes()).hexdigest()

def measure(a, variants):
    os.umask(0o077)
    if sys.platform!='darwin': raise RuntimeError('macOS only')
    src=a.src.resolve(strict=True)
    if a.output.resolve().is_relative_to(src): raise ValueError('use an external output')
    sys.path.insert(0,str(a.probes.resolve(strict=True)))
    from soak import footprint
    env=isolated_env()
    for k in ['GOPATH','GOCACHE','GOMODCACHE']:
        env[k]=subprocess.check_output(['go','env',k],cwd=src,env=env,text=True).strip()
    with tempfile.TemporaryDirectory() as td, a.output.open('x') as out:
        env.update(HOME=td,TMPDIR=td+'/',GOMAXPROCS='4',GOFLAGS='-p=2',GOWORK='off',GOPROXY='off',GOGC='100',TZ='UTC')
        bins={tag:build(src,Path(td),tag,env) for tag in variants}
        for n,r,tag in plan(variants):
            binary,digest=bins[tag]
            rows=[]
            env['HELD_COUNT']=str(n)
            with subprocess.Popen([str(binary),'-test.v','-test.run=^TestHeldVersionBuffers$','-test.timeout=40s'],
                 cwd=src/'internal/privatefile',env=env,stdin=subprocess.PIPE,stdout=subprocess.PIPE,text=True,bufsize=1) as proc:
                for line in proc.stdout:
                    if line.startswith('HELD '):
                        x=json.loads(line[5:])
                        x.update(footprint(proc.pid))
                        rows.append(x)
                        proc.stdin.write('!')
                        proc.stdin.flush()
                    elif not line.startswith(('=== RUN','--- PASS','PASS')):
                        print(line.strip(),file=sys.stderr)
                if proc.wait() or [x['stage'] for x in rows]!=STAGES:
                    raise ValueError('aborted measurement')
            print(json.dumps(dict(n=n,turn=r,variant=tag,sha256=digest,rows=rows),separators=(',',':')),file=out,flush=True)

def summarize(file, variants=VARIANTS):
    with (gzip.open if file.suffix == '.gz' else open)(file, 'rb') as source:
        records = [json.loads(line) for line in source]
    if [(r['n'],r['turn'],r['variant']) for r in records]!=list(plan(variants)):
        raise ValueError('incomplete sequence')
    binaries={}
    keys=['heap_alloc','stack_in_use','heap_in_use','rss','footprint']
    counters=keys+['heap_sys','stack_sys','released','total_alloc','disk_read','disk_write','goroutines','n','procs']
    groups={}
    for rec in records:
        n,tag=rec['n'],rec['variant']
        rows=rec['rows']
        if binaries.setdefault(tag,rec['sha256'])!=rec['sha256'] or not re.fullmatch('[a-f0-9]{64}',rec['sha256']):
            raise ValueError('mixed binaries')
        if [r['stage'] for r in rows]!=STAGES or any(r['procs']!=4 or r['n']!=n or
             any(type(r[k])!=int or r[k]<0 for k in counters) for r in rows):
            raise ValueError('invalid reading')
        if any(x[k]>y[k] for x,y in zip(rows,rows[1:]) for k in ('total_alloc','disk_read','disk_write')):
            raise ValueError('decreasing cumulative counter')
        if rows[0]['goroutines']!=rows[1]['goroutines'] or rows[1]['goroutines']-rows[2]['goroutines']!=n:
            raise ValueError('concurrency did not match')
        d=[rows[1][k]-rows[0][k] for k in keys]+[rows[2][k]-rows[0][k] for k in ['stack_in_use','footprint']]
        groups.setdefault((n,tag),[]).append(d)
    if len(set(binaries.values()))!=len(variants): raise ValueError('identical variant binaries')
    print('| 同时读取数 | 版本 | 活堆 | 栈在用 | 堆区在用 | RSS | 物理占用 | 释放后栈 | 释放后物理占用 |')
    print('|---:|---|---:|---:|---:|---:|---:|---:|---:|')
    for (n,tag),series in groups.items():
        print('|',n,'|',tag,'|',' | '.join(f'{statistics.median(x)/1024:.1f}' for x in zip(*series)),'|')
    print('\n单位为 KiB。每个进程以工作协程就绪时为零点，分别取首个回调内阻塞和全部返回后的差。各点先 GC。每行四次，列出中间两次观测值的算术平均。堆、栈及物理占用存在重叠，不应相加。')
    print('\n用一个只有一条文件的测试目录固定进入回调后的驻留时刻。此处观察内存变化，不能推断业务延迟或通过量，也不表示捕获了整个请求的峰值。')

if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--src',type=Path)
    p.add_argument('--probes',type=Path)
    p.add_argument('--output',type=Path)
    p.add_argument('--report',type=Path)
    p.add_argument('--small',action='store_true',help='use base, s16, s20, s24, s28')
    a=p.parse_args()
    variants=SMALL if a.small else VARIANTS
    if a.report:summarize(a.report, variants)
    elif a.src and a.probes and a.output:measure(a, variants)
    else:p.error('use --report or --src --probes --output')
