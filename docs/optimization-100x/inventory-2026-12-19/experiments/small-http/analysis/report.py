#!/usr/bin/env python3
"""Offline paired analysis of the small-http/measure.py JSONL traces. Python 3.9+."""
import argparse
import csv
import hashlib
import json
import math
import re
import statistics
from pathlib import Path

SIDES = ('before', 'after')
CALLS = ('first', 'lookup', 'detail', 'status', 'preview', 'receipt', 'history')
INNER = ('create_temp', 'write_payload', 'file_sync', 'close_file', 'rename', 'leaf_sync')
COMMITS = ('write', 'ensure_chain', 'ensure_parent', *INNER)
COUNTERS = ('elapsed_ns', 'body_bytes', 'alloc_bytes', 'allocs', 'gc', 'gc_pause_ns',
            'heap_before', 'heap_after', 'user_ns', 'system_ns', 'maxrss',
            'voluntary_switches', 'involuntary_switches')
FIELDS = set(COUNTERS) | {'case','size','ns','steps','turn','variant','binary_sha256','start','end'}
SAMPLES = 10
PER_REQ = (*CALLS,'between')
COMMIT_PARTS = ('ensure_parent','ancestor_total','chain_other',*INNER,'write_other','preview_other')
BLOCKS = ('six_get','file_sync','directory_sync_only','write_except_sync','preview_other','between')
LABELS = {
    'workflow':'整轮，含业务断言', 'calls':'七次调用合计', 'six_get':'六次 GET 合计',
    'first':'GET 库存首页', 'lookup':'GET 精确搜索', 'detail':'GET 凭证详情',
    'status':'GET CPA 当前状态', 'preview':'POST 预览', 'receipt':'GET 按操作号核对回执',
    'history':'GET 合并历史首页', 'between':'七次调用以外的检查与衔接',
    'ensure_parent':'检查并确保父目录存在', 'ancestor_total':'逐级确认祖先目录，含开关目录',
    'chain_other':'其余路径准备及计时开销', 'create_temp':'创建临时文件',
    'write_payload':'写入临时文件', 'file_sync':'文件 Sync', 'close_file':'关闭临时文件',
    'rename':'原子替换', 'leaf_sync':'确认最终目录，含开关目录',
    'write_other':'写入流程其余处理及计时开销', 'preview_other':'预览内提交以外的时间',
    'directory_sync_only':'目录 Sync，含祖先与最终目录', 'sync_only':'文件与目录 Sync 合计',
    'write_except_sync':'四次提交内除 Sync 外的时间', 'write':'完整私有文件提交',
    'ensure_chain':'完整父目录准备', 'directory_other':'目录打开、关闭及计时等',
    'workflow_except_sync':'整轮除 Sync 外的时间'
}


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def unique(pairs):
    obj = dict(pairs)
    require(len(obj)==len(pairs), 'duplicate JSON field')
    return obj


def number(v, positive=False):
    return type(v) is int and v >= int(positive)


def profile(step, elapsed):
    """Return nanoseconds for a single complete workflow. No percentiles are subtracted."""
    require(type(step) is dict and set(step)=={'calls_ns','stages'}, 'step fields')
    calls, stages = step['calls_ns'], step['stages']
    require(type(calls) is list and len(calls)==7 and all(number(x,True) for x in calls), 'seven positive request timings required')
    require(sum(calls)<=elapsed, 'overlapping or incomplete call timings')
    require(type(stages) is dict, 'stage map missing')
    depth = len(stages)-len(COMMITS)-1
    levels = ['ancestor.%02d'%i for i in range(depth)]
    require(depth>=2 and set(stages)==set(COMMITS)|set(levels)|{'directory_sync_only'}, 'unexpected stages or ancestor gap')
    for name, entry in stages.items():
        require(type(entry) is dict and set(entry)=={'calls','ns','errors'} and
                all(number(x) for x in entry.values()) and entry['calls']>0 and entry['errors']==0,
                'failed or invalid stage '+name)
    counts = {k:v['calls'] for k,v in stages.items()}
    require(all(counts[k]==4 for k in COMMITS), 'expected four complete commits')
    # Two entries under cpa/runs and two under cpa. Ancestor depth depends
    # on TMPDIR. Only the two journals traverse the additional last level.
    require([counts[k] for k in levels]==[4]*(depth-1)+[2], 'unexpected ancestor calls')
    counts['ancestor_total'] = sum(counts[k] for k in levels)
    require(counts['directory_sync_only']==counts['ancestor_total']+counts['leaf_sync'], 'unpaired directory sync')
    counts['sync_only'] = counts['file_sync']+counts['directory_sync_only']
    counts.update(dict.fromkeys(CALLS,1))
    counts.update(workflow=1,calls=len(CALLS),six_get=len(CALLS)-1)
    d = {k:v['ns'] for k,v in stages.items()}
    d.update(zip(CALLS,calls))
    d.update(workflow=elapsed,calls=sum(calls),between=elapsed-sum(calls),
             six_get=sum(calls)-d['preview'],ancestor_total=sum(d[k] for k in levels))
    d['chain_other'] = d['ensure_chain']-d['ensure_parent']-d['ancestor_total']
    d['write_other'] = d['write']-d['ensure_chain']-sum(d[k] for k in INNER)
    d['preview_other'] = d['preview']-d['write']
    d['directory_other'] = d['ancestor_total']+d['leaf_sync']-d['directory_sync_only']
    d['sync_only'] = d['directory_sync_only']+d['file_sync']
    d['write_except_sync'] = d['write']-d['sync_only']
    d['workflow_except_sync'] = elapsed-d['sync_only']
    require(min(d.values())>=0, 'timing escaped enclosing stage')
    for parts, total in [(PER_REQ,'workflow'),(COMMIT_PARTS,'preview'),(BLOCKS,'workflow')]:
        require(sum(d[k] for k in parts)==d[total], 'unbalanced '+total)
    return d,counts


def parse_file(path, smoke):
    raw = path.read_bytes()
    count = 1 if smoke else 10
    lines = raw.decode('utf-8').splitlines()
    require(len(lines)==2*count, 'expected %d complete processes in %s'%(2*count,path.name))
    size,depth,prev = None,None,0
    binaries, processes, samples = {},[],[]
    for i,line in enumerate(lines):
        turn = i//2+1
        side = SIDES[(i%2) ^ int(turn%2==0)]
        where = '%s:%s (%s %s)'%(path.name,i+1,turn,side)
        try:
            r = json.loads(line, object_pairs_hook=unique)
            require(type(r) is dict and set(r)==FIELDS, 'unexpected process schema')
            if not size:
                size = r['size']
            require(r['case']=='http.workflow' and number(r['size']) and r['size']==size and size in (100,1000)
                    and number(r['turn']) and r['turn']==turn and r['variant']==side, 'size, round or AB/BA order')
            require(all(number(r[k]) for k in COUNTERS) and r['maxrss']>0 and r['body_bytes']>0, 'missing or invalid counters')
            require(all(type(r[k]) in (float,int) and math.isfinite(r[k]) for k in ('start','end'))
                    and 0<r['start']<r['end'] and prev<=r['start'], 'overlapping or reversed processes')
            # Wall stamps surround process startup and teardown. A major clock
            # discontinuity makes the AB/BA audit unreliable.
            require(r['elapsed_ns']/1e9 <= r['end']-r['start']+.001, 'loop exceeds process wall time')
            prev = r['end']
            binary = r['binary_sha256']
            require(type(binary) is str and re.fullmatch('[0-9a-f]{64}',binary) and binaries.setdefault(side,binary)==binary,
                    'missing or changed executable identity')
            require(type(r['ns']) is list and type(r['steps']) is list and len(r['steps'])==len(r['ns'])==SAMPLES
                    and all(number(v,True) for v in r['ns']) and sum(r['ns'])<=r['elapsed_ns'], 'sample count or elapsed time')
            for j,(step,ns) in enumerate(zip(r['steps'],r['ns']),1):
                values,calls = profile(step,ns)
                if depth is None:
                    depth=calls
                require(depth==calls, 'different directory depth or write counts within comparison')
                samples.append(dict(size=size,variant=side,turn=turn,position=j,times=values))
            processes.append(r)
        except (ValueError, TypeError, OverflowError) as exc:
            raise ValueError(where+' '+str(exc)) from exc
    require(binaries['before']!=binaries['after'], 'both sides use the same executable')
    return dict(size=size,rounds=count,sha256=hashlib.sha256(raw).hexdigest(),
                counts=depth,binaries=binaries,processes=processes,samples=samples)


def rank(ns, p):
    return sorted(ns)[(len(ns)*p+99)//100-1]


def stats(ns):
    return dict(total_ns=sum(ns),mean_ms=statistics.mean(ns)/1e6,
                **{'p%d_ms'%p:rank(ns,p)/1e6 for p in (50,95,99)})


def resources(rows):
    count = sum(len(r['ns']) for r in rows)
    total = {k:sum(r[k] for r in rows) for k in COUNTERS}
    cpu = total['user_ns']+total['system_ns']
    elapsed = total['elapsed_ns']
    values = dict(samples=count,elapsed_ns=elapsed,ops_s=count*1e9/elapsed,
                  loop_ms_op=elapsed/count/1e6,loop_extra_ms_op=(elapsed-sum(sum(r['ns']) for r in rows))/count/1e6,
                  cpu_ms_op=cpu/count/1e6,cpu_cores=cpu/elapsed,user_ms_op=total['user_ns']/count/1e6,
                  system_ms_op=total['system_ns']/count/1e6,alloc_B_op=total['alloc_bytes']/count,
                  allocations_op=total['allocs']/count,gc_total=total['gc'],gc_pause_us_op=total['gc_pause_ns']/count/1e3,
                  heap_before_B=total['heap_before']/len(rows),heap_after_GC_B=total['heap_after']/len(rows),
                  peak_rss_B=max(r['maxrss'] for r in rows),response_body_B_op=total['body_bytes']/count,
                  voluntary_switches_op=total['voluntary_switches']/count,involuntary_switches_op=total['involuntary_switches']/count)
    return values


def by_side(rows, side):
    return [r for r in rows if r['variant']==side]


def parts(samples, counts, cohort):
    selected = {}
    for side in SIDES:
        seq = by_side(samples,side)
        if cohort!='all':
            seq = [s for s in seq if (s['tail_rank']>0)==(cohort=='slowest_5pct')]
        selected[side]=seq
    require(len(selected['before'])==len(selected['after'])>0,'unbalanced cohort')
    # Only rows inside one disjoint family may be added. The nested family
    # records useful inclusive timings, including exact Sync calls.
    nested = ('workflow','calls','write','ensure_chain','sync_only','workflow_except_sync','directory_other',
              *sorted(k for k in counts if k.startswith('ancestor.')))
    for family,base,names in [('requests','workflow',PER_REQ),('preview','preview',COMMIT_PARTS),
                               ('sync','workflow',BLOCKS),('nested','workflow',nested)]:
        for name in names:
            record = dict(size=samples[0]['size'],cohort=cohort,family=family,denominator=base,
                          stage=name,calls_per_workflow=counts.get(name,''),samples_per_side=len(selected['before']))
            for side,seq in selected.items():
                values = [s['times'][name] for s in seq]
                denom = sum(s['times'][base] for s in seq)
                numbers = stats(values)
                numbers['share_pct'] = sum(values)*100/denom
                record.update({side+'_'+k:v for k,v in numbers.items()})
            record['delta_mean_ms']=record['after_mean_ms']-record['before_mean_ms']
            yield record


def summarize(data):
    size,items,raw = data['size'],data['samples'],data['processes']
    smoke = data['rounds']==1
    out = {k:[] for k in ('parts','resources','processes','samples','paired')}
    for side in SIDES:
        samples = by_side(items,side)
        ordered = sorted(samples,key=lambda s:(-s['times']['workflow'],s['turn'],s['position']))
        for index,s in enumerate(ordered,1):
            s['tail_rank']=index if not smoke and index<=len(samples)//20 else 0
        out['resources'].append(dict(size=size,variant=side,**resources(by_side(raw,side))))
    for item in items:
        record = {k:v for k,v in item.items() if k!='times'}
        record.update({k+'_ns':v for k,v in item['times'].items()})
        out['samples'].append(record)
    for r in raw:
        row = {k:r[k] for k in ('size','variant','turn','start','end','binary_sha256')}
        row['first_in_pair'] = (r['variant']=='before')==(r['turn']%2==1)
        row.update(resources([r]))
        row.update(stats(r['ns']))
        out['processes'].append(row)
    for turn in range(1,data['rounds']+1):
        pair = {r['variant']:r for r in out['processes'] if r['turn']==turn}
        rec = dict(size=size,turn=turn,first='before' if turn%2 else 'after')
        for side,r in pair.items():
            rec.update({side+'_'+k:r[k] for k in ('p50_ms','p95_ms','p99_ms','ops_s','cpu_ms_op','alloc_B_op')})
        rec['throughput_ratio']=pair['after']['ops_s']/pair['before']['ops_s']
        rec['p95_delta_ms']=pair['after']['p95_ms']-pair['before']['p95_ms']
        out['paired'].append(rec)
    for cohort in (['all'] if smoke else ['all','slowest_5pct','rest_95pct']):
        out['parts'].extend(parts(items,data['counts'],cohort))
    return out


def table(headers, rows):
    return ['| '+' | '.join(headers)+' |','|'+'|'.join(['---']+['---:']*(len(headers)-1))+'|',
            *['| '+' | '.join(map(str,row))+' |' for row in rows], '']


def triple(row, side):
    return ' / '.join('%.4f'%row[side+'_p%d_ms'%p] for p in (50,95,99))


def markdown(data, out):
    n,rounds = data['size'],data['rounds']
    stage = {(r['cohort'],r['family'],r['stage']):r for r in out['parts']}
    def part(cohort,family,name):
        return stage[cohort,family,name]
    b,a = out['resources']
    lines = [f'## {n:,} 条库存及 {n:,} 条初始历史','',
             f'每版 {rounds} 个独立进程，每个进程 {SAMPLES} 次连续工作流。每次工作流提交 4 个文件，'
             f'调用 {data["counts"]["file_sync"]} 次文件 Sync、{data["counts"]["directory_sync_only"]} 次目录 Sync。','']
    focus = [('nested','workflow'),('nested','calls'),('sync','six_get'),('requests','preview'),
             ('nested','write'),('nested','sync_only'),('nested','workflow_except_sync')]
    rows = []
    for family,name in focus:
        row=part('all',family,name)
        rows.append((LABELS[name],triple(row,'before'),triple(row,'after'),
                     '%.4f'%row['before_mean_ms'],'%.4f'%row['after_mean_ms'],'%+.4f'%row['delta_mean_ms']))
    lines.extend(table(['重叠视角，单位 ms','开工 P50 / P95 / P99','新版 P50 / P95 / P99','开工均值','新版均值','均值差'],rows))
    lines+=['### 顺序调用与预览提交','']
    for family,title in [('requests','七次顺序请求与衔接，占整轮'),('preview','预览内互斥阶段，占 POST'),
                         ('sync','按 Sync 拆分整轮，各项互斥')]:
        rows=[]
        for r in out['parts']:
            if r['cohort']!='all' or r['family']!=family:
                continue
            rows.append((LABELS[r['stage']],triple(r,'before'),triple(r,'after'),
                         '%.2f%%'%r['before_share_pct'],'%.2f%%'%r['after_share_pct'],'%+.4f'%r['delta_mean_ms']))
        lines.extend(table([title,'开工 P50 / P95 / P99 ms','新版 P50 / P95 / P99 ms','开工占比','新版占比','均值差 ms'],rows))
    if rounds>1:
        lines+=['### 最慢 5% 的耗时分解','',
                '分别以每版整轮耗时从高到低取 5 条。下表每列为同一组样本的算术均值，前六项互斥。'
                '“多耗”按最慢 5 条均值减其余 95 条均值计算。每版独立选取，不能把两组视作配对样本。','']
        rows=[]
        for name in (*BLOCKS,'workflow'):
            family='nested' if name=='workflow' else 'sync'
            tail=part('slowest_5pct',family,name)
            rest=part('rest_95pct',family,name)
            row=[LABELS[name]]
            for side in SIDES:
                v = tail[side+'_mean_ms']
                row.extend(['%.4f'%v,'%.2f%%'%tail[side+'_share_pct'],'%+.4f'%(v-rest[side+'_mean_ms'])])
            rows.append(row)
        lines.extend(table(['互斥组成，单位 ms','开工最慢','开工占比','开工多耗','新版最慢','新版占比','新版多耗'],rows))
        rows=[]
        for side in SIDES:
            worst=sorted((r for r in by_side(out['samples'],side) if r['tail_rank']),key=lambda r:r['tail_rank'])
            for r in worst:
                rows.append((side,r['tail_rank'],r['turn'],r['position'],*['%.4f'%(r[k+'_ns']/1e6)
                            for k in ('workflow','six_get','preview','file_sync','directory_sync_only','workflow_except_sync')]))
        lines.extend(table(['原始样本','慢序','轮号','轮内序号','整轮 ms','六次 GET','预览','文件 Sync','目录 Sync','整轮除 Sync 外'],rows))
    lines+=['### 进程资源与吞吐','']
    keys = [('ops_s','工作流/秒'),('loop_ms_op','循环 ms/次'),('loop_extra_ms_op','样本外循环开销 ms/次'),
            ('cpu_ms_op','CPU ms/次'),('cpu_cores','进程 CPU 时间 / 循环墙钟'),
            ('alloc_B_op','分配 B/次'),('allocations_op','分配次数/次'),('gc_total','GC 总数'),
            ('gc_pause_us_op','GC 暂停 µs/次'),('heap_before_B','GC 后起始堆均值 B'),
            ('heap_after_GC_B','GC 后结束堆均值 B'),('peak_rss_B','进程峰值 RSS 最大值 B'),
            ('response_body_B_op','响应正文 B/次'),('voluntary_switches_op','主动切换/次'),
            ('involuntary_switches_op','被动切换/次')]
    lines.extend(table(['指标','开工','新版','新版减开工'],
                       [(label,format(b[k],'.8g'),format(a[k],'.8g'),format(a[k]-b[k],'+.8g')) for k,label in keys]))
    if rounds>1:
        lines += ['### 轮次顺序对照','',
                  '每轮 10 次，轮内 P95 和 P99 都是最大值。整轮吞吐比为新版除以开工版。分组结果不代替汇总。','']
        rows=[]
        for first in ['both','before','after']:
            pairs=[r for r in out['paired'] if r['first']==first or first=='both']
            rates=[r['throughput_ratio'] for r in pairs]
            deltas=[r['p95_delta_ms'] for r in pairs]
            rows.append(({'both':'全部','before':'开工先测','after':'新版先测'}[first],len(pairs),
                         sum(x<1 for x in rates),'%.4f'%statistics.median(rates),sum(x>0 for x in deltas),
                         '%+.4f'%statistics.median(deltas)))
        lines.extend(table(['启动顺序','轮数','新版吞吐较低轮数','吞吐比中位数','新版 P95 较高轮数','P95 差中位数 ms'],rows))
        lines+=['所有样本合并后的吞吐比为 %.4f×。'%(a['ops_s']/b['ops_s']),'']
    lines+=['原始 JSONL 的 SHA-256 为 `'+data['sha256']+'`。','']
    return lines


def save_csv(path, rows):
    with path.open('w',encoding='utf-8-sig',newline='') as f:
        writer = csv.DictWriter(f,fieldnames=list(dict.fromkeys(k for row in rows for k in row)))
        writer.writeheader()
        writer.writerows(rows)


def build(paths, dest, smoke=False):
    datasets = [parse_file(path,smoke) for path in paths]
    require(1<=len(datasets)<=(1 if smoke else 2) and len(datasets)==len({d['size'] for d in datasets}),
            'one file per distinct size required')
    spans=sorted((r['start'],r['end']) for d in datasets for r in d['processes'])
    require(all(a[1]<=b[0] for a,b in zip(spans,spans[1:])), 'overlap between input files')
    lines=['# 小库存 HTTP 同步时延诊断'+('，仅单轮自检' if smoke else ''),'',
           '插桩独立实验。六次 GET 与一次 POST 均为带认证的本机回环请求，预览调用一次只读模拟观察。'
           '每个进程计时前预热首页和历史。整轮包含客户端编解码、往返、服务处理、业务断言与计时开销。'
           '各组仅比较相同规模与相同探针，不与未插桩矩阵拼接。','',
           '最近秩在同一规模、同一版本的原始样本上计算。占比为对应项目累计纳秒除以同一批样本的分母累计纳秒。'
           '同一个互斥分解内可逐样本累加、累加总量或均值。各项 P50、P95、P99 不可相加或相减。','',
           '固定夹具仅预览写入开始日志、观察、完成日志及最近记录四份文件。时间探针覆盖整轮，按该调用链与四次提交校验归入 POST。'
           '目录 Sync 已包含在祖先与最终目录的计时中。文件与目录 Sync 之和是嵌套实测时间，不能当作可消除的等待或物理磁盘吞吐。','',
           'CPU、分配与 GC 为计时循环级统计，含测量开销，无法分配给某个请求或最慢样本。峰值 RSS 包含准备与预热。'
           '没有采集设备读写字节、请求头、外网耗时或独立服务进程用量。','']
    if smoke:
        lines+=['单轮检查每侧仅 10 次。P95、P99 均取最大值，不发布 5% 尾组或十轮结论。','']
    else:
        lines+=['每版合并 100 次，P95 为第 95 小，P99 为第 99 小。最慢 5 条为升序第 96–100 条，'
                '同耗时按轮号和轮内序号从小到大入选，仅做描述性对照。','']
    datasets.sort(key=lambda d:d['size'])
    outputs=[]
    for data in datasets:
        out=summarize(data)
        outputs.append(out)
        lines.extend(markdown(data,out))
    dest.mkdir(mode=0o700,parents=True,exist_ok=False)
    for name in outputs[0]:
        save_csv(dest/(name+'.csv'),[r for output in outputs for r in output[name]])
    (dest/'report.md').write_text('\n'.join(lines),encoding='utf-8')
    return outputs


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('inputs',nargs='+',type=Path,help='one complete JSONL file per size')
    p.add_argument('--out',required=True,type=Path,help='new output directory')
    p.add_argument('--smoke',action='store_true',help='validate one AB smoke pair only')
    args=p.parse_args()
    try:
        outputs=build(args.inputs,args.out,args.smoke)
    except (OSError,ValueError) as exc:
        raise SystemExit('invalid input or output: '+str(exc)) from None
    for output in outputs:
        b,a=output['resources']
        print(b['size'],'rows,',b['samples'],'workflows per side,',len(output['paired']),'pairs,',args.out/'report.md')


if __name__=='__main__':
    main()
