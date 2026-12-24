#!/usr/bin/env python3
"""Summarize one durable-write timing overlay in disjoint and nested stages."""
import argparse, json
from pathlib import Path

def render(row):
    if row.get('mode')!='durable-stage-timing':
        raise SystemExit('Expected --timings results. Use io_report.py for call counts.')
    key=row['case']
    if key not in ('write.fresh','write.pause'):
        raise ValueError('unexpected workload')
    wall=row['elapsed_ns']
    stages=row['stages']
    if len(row['ns'])!=row['samples'] or wall!=sum(row['ns']) or wall<=0:
        raise ValueError('invalid sample count or wall time')
    if any(v['errors'] or v['ns']<0 or v['calls']<=0 for v in stages.values()):
        raise ValueError('invalid stage result')
    def value(k):
        return stages[k]['ns']
    def calls(k):
        return stages[k]['calls']
    levels=sorted(k for k in stages if k.startswith('ancestor.'))
    if sum(value(k) for k in levels)!=value('ancestor_total') or sum(calls(k) for k in levels)!=calls('ancestor_total'):
        raise ValueError('unpaired ancestor stages')
    if calls('ancestor_total')+calls('leaf_sync')!=calls('directory_sync_only'):
        raise ValueError('unpaired directory sync')
    def line(label,count,ns):
        if ns<0:
            raise ValueError('unexpected time overlap')
        return f'| {label} | {count} | {ns/1e6:.3f} | {ns/wall:.2%} |'
    def stage(k,label):
        return line(label,f'{calls(k):,}',value(k))
    print(f"## `{key}`，{row['size']:,} 条 × {row['samples']} 次\n")
    print(f"平台为 {row['platform']}，GOMAXPROCS 为 {row['procs']}。场景累计 {wall/1e6:.3f} ms，共提交 {calls('write'):,} 个文件。\n")
    print('| 互斥阶段 | 累计次数 | 累计 ms | 占场景耗时 |\n|---|---:|---:|---:|')
    print(stage('ensure_parent','确保父目录存在并检查路径'))
    print(stage('ancestor_total','逐层同步祖先目录'))
    print(line('其余路径计算和检查','—',value('ensure_chain')-value('ancestor_total')-value('ensure_parent')))
    inner=[('create_temp','创建私有临时文件'),('write_payload','写入临时文件'),('file_sync','同步临时文件'),
           ('close_file','关闭临时文件'),('rename','原子替换'),('leaf_sync','同步最终所在目录')]
    for k,label in inner:
        print(stage(k,label))
    print(line('提交内其他工作和插桩开销','—',value('write')-value('ensure_chain')-sum(value(k) for k,_ in inner)))
    print(line('提交外的业务处理及检查','—',wall-value('write')))
    print('\n| 嵌套计时，不与上表相加 | 累计次数 | 累计 ms | 占场景耗时 |\n|---|---:|---:|---:|')
    for k,label in [('write','完整私有文件提交'),('ensure_chain','完整父目录准备'),('directory_sync_only','全部目录的 Sync 方法')]:
        print(stage(k,label))
    for k in levels:
        print(stage(k,'祖先目录第 '+k.split('.')[1]+' 层'))
    print()

def main():
    p=argparse.ArgumentParser()
    p.add_argument('input',type=Path)
    a=p.parse_args()
    rows=[json.loads(line) for line in a.input.read_text().splitlines()]
    if not rows:
        raise SystemExit('Empty result file.')
    print('# 私有文件持久化阶段诊断\n')
    print('合成成功路径，含插桩开销。按场景累计单调时钟耗时，准备数据和收尾清理在计时外。仅用于定位成本，不能替代正式性能矩阵。\n')
    for row in rows:
        render(row)
    print('祖先 00 层为文件系统根，按距离根的层数汇总。不同路径在同一层合并，目录同步含打开和关闭。目录 Sync 子计时同时包含祖先和最终目录，已经计入各自的阶段。比例按未四舍五入的纳秒值计算。\n')
    print('每次提交仍需保证新建目录、上一次同步失败的目录、替换后的文件及父目录均能持久化。祖先同步的总占比只反映诊断成本，无法直接视为可以节省的时间。')

if __name__=='__main__':
    main()
