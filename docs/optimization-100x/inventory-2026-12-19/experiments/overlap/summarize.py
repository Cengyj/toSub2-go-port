#!/usr/bin/env python3
"""Aggregate balanced, paired blocks. Every table is generated solely from JSONL."""
import argparse,itertools,json,math,statistics
from pathlib import Path
MODES=['serial64','serial32','overlap32']
def q(xs,p):
    return sorted(xs)[math.ceil(len(xs)*p/100)-1]
def stats(rows):
    raw=[x for r in rows for x in r['ns']]
    n=len(raw)
    def per(k):
        return sum(r[k] for r in rows)/n
    return [n,q(raw,50)/1e6,q(raw,95)/1e6,q(raw,99)/1e6,1e9/per('elapsed_ns'),(per('user_ns')+per('system_ns'))/1e6,per('system_ns')/1e6,per('alloc_bytes'),per('allocs'),per('involuntary_switches')]
def main():
    p=argparse.ArgumentParser()
    p.add_argument('folder',type=Path)
    args=p.parse_args()
    def get(file):
        return [json.loads(s) for s in (args.folder/file).read_text().splitlines()]
    raw,profile=get('samples.jsonl'),get('profile.jsonl')
    groups={}
    for r in raw:
        key=(r['case'],r['size'])
        groups.setdefault(key,{}).setdefault(r['variant'],[]).append(r)
    print('# Darwin 目录枚举对照数据\n')
    print('使用同一进程内预热的合成目录，三种模式的六种排列各一次。按最近秩合并原始请求样本，CPU 含用户态和内核态。并发每样本同时完成三种列表查询和一次详情查询。吞吐量按完整样本计。\n')
    print('| 场景 | 规模 | 模式 | 样本 | P50 ms | P95 ms | P99 ms | 样本/s | CPU ms | 内核态 ms | 分配 B | 分配次数 | 非自愿切换 |')
    print('|---|---:|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    ratios=[]
    for (case,size),rows in groups.items():
        assert set(rows)==set(MODES)
        for mode in MODES:
            sides=rows[mode]
            assert sorted(r['round'] for r in sides)==list(range(6))
            assert sorted(r['slot'] for r in sides)==[0,0,1,1,2,2]
            n,med,p95,p99,rate,cpu,kernel,alloc,nalloc,ivcs=stats(sides)
            print(f'| `{case}` | {size:,} | {mode} | {n} | {med:.3f} | {p95:.3f} | {p99:.3f} | {rate:.2f} | {cpu:.3f} | {kernel:.3f} | {alloc:,.0f} | {nalloc:.1f} | {ivcs:.1f} |')
        old=stats(rows['serial64'])
        new=stats(rows['overlap32'])
        paired=[stats([x])[1]/stats([y])[1] for x,y in zip(rows['serial64'],rows['overlap32']) if x['round']==y['round']]
        assert len(paired)==6
        ratios.append(f"| `{case}` | {size:,} | {old[1]/new[1]:.3f}× | {old[2]/new[2]:.3f}× | {new[4]/old[4]:.3f}× | {new[5]/old[5]-1:+.1%} | {new[7]-old[7]:+,.0f} | {sum(x>1 for x in paired)}/6 |")
    print('\n## 2×32 KiB 流水相对 64 KiB 串行\n')
    print('延迟倍率用原版除以候选，吞吐倍率用候选除以原版。大于 1 代表改进。CPU 和分配的正值表示资源成本增加。\n')
    print('| 场景 | 规模 | P50 倍率 | P95 倍率 | 吞吐倍率 | CPU 变化 | 分配变化 B | 分轮 P50 胜出 |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|')
    print(*ratios,sep='\n')
    print('\n## 独立计时的串行枚举\n')
    print('每组只取两次完整单请求，记录目录系统调用前后单调时钟的差。包含调用期间的调度等待，不能当作内核 CPU。比例为该组两次累计调用耗时除以累计场景墙钟。未在上方正式样本内插桩。\n')
    print('| 场景 | 规模 | 缓冲 | 调用/次 | 调用 ms/次 | 场景 ms/次 | 调用占比 |')
    print('|---|---:|---|---:|---:|---:|---:|')
    for (case,size) in groups:
        if case=='read.concurrent':continue
        for mode in ['profile64','profile32']:
            rs=[r for r in profile if (r['case'],r['size'],r['variant'])==(case,size,mode)]
            assert len(rs)==2
            calls,bulk,wall=[sum(r[k] for r in rs)*.5 for k in ['bulk_calls','syscall_ns','elapsed_ns']]
            print(f'| `{case}` | {size:,} | {mode[-2:]} KiB | {calls:g} | {bulk/1e6:.3f} | {wall/1e6:.3f} | {bulk/wall:.1%} |')
    print('\n样本有限，P99 均为最大值。内核态耗时由 getrusage 取得。预热、合成目录写入、清理和每个测试块开始前的 GC 未计入请求。')
if __name__=='__main__':main()
