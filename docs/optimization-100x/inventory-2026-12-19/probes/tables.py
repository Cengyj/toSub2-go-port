#!/usr/bin/env python3
"""Build readable tables from the validated per-scenario CSV. No outlier removal."""
import argparse
import csv
from collections import defaultdict
from itertools import groupby
from pathlib import Path

import report

CATEGORIES = [
    ('http', '本地控制台 HTTP', ['flow','beyond','api']),
    ('inventory', '库存、分页、搜索与并发', ['cold','stock','contest','larger']),
    ('history', '运行记录与大回执', ['init','runs','split','journal','body','recent']),
    ('write', '导入、启停、下载与移除', ['parse','commit','bulk','repeat','stored']),
    ('lifecycle', '双目标操作与中断恢复', ['life']),
    ('policy', '补充策略、调度与任务准入', ['policy','calc','idle','ticks','guard','restore']),
    ('observation', '观察、轮询与目标适配器', ['bound','poll','poll-large','remote']),
    ('browser', '生产前端与模拟 API', ['ui']),
]
GROUPS = {
    'flow': '连续七次请求，包含预览、回执与合并历史',
    'beyond': '额外的 20 万条混合请求压力测试',
    'api': '单个接口或指定的连续读取',
    'cold': '新仓库首次打开，保留系统文件缓存',
    'stock': '热库存、单条变化与并发读取',
    'contest': '混合顺序请求与同时读写',
    'larger': '额外的 20 万条库存',
    'init': '重建服务后的首次历史查询',
    'runs': '单目标的独立历史文件',
    'split': '两个目标分摊同一规模的历史',
    'journal': '额外的 20 万份历史文件',
    'body': '单份运行记录内有 N 条明细',
    'recent': '目标状态内有一份 N 条明细的最近回执，无观察文件',
    'parse': '按合法批次解析和校验，总条目数为 N',
    'repeat': '预置已结清的历史批次，按原号和原字节重放',
    'stored': '真实导入并重开仓库后的重放、去重与下载',
    'commit': '使用测试保护器，完成逐项持久提交',
    'bulk': '单次大批量完整保存',
    'life': '控制台处理器、实际适配器与回环目标，N 是每次选择条数',
    'policy': '包含本地观察或预览、提交和按号读回，模拟目标为空',
    'calc': '进程内的候选、统计和提前补充计算',
    'idle': '一次未到期检查，N 为测试标签',
    'ticks': '连续一百次未到期检查，N 为测试标签',
    'guard': '账号准入，N 为内存任务数',
    'restore': '任务队列恢复，容量拒绝另见容量表',
    'bound': '完整观察落盘与读取，行数和文件长度同时受限',
    'poll': '稳定观察与本地条件请求',
    'poll-large': '十万行完整观察，仅新版可落盘',
    'remote': 'HTTP 内存连接，含每行断言。后缀 observe 单独计适配器区间',
    'ui': '无头浏览器真实时钟。ready 为控件就绪，frame 为第二次动画帧',
}


# Use the recorded case names for lookups. UI phase durations share
# the same origin and differ only by the second animation frame.
OPERATION = {
    'boundary.cpa.encode': 'CPA 完整观察、统计与保存尝试',
    'boundary.cpa.status': 'CPA 状态读回、核对与编码',
    'boundary.encode': 'Sub2API 完整观察、统计与保存尝试',
    'boundary.status': 'Sub2API 状态读回、核对与编码',
    'guard.hit': '本地账号准入检查，命中保留任务',
    'guard.miss': '本地账号准入检查，未命中保留任务',
    'guard.refresh': '单独检查账号刷新恢复标记',
    'history.after-write': '覆写最新运行并回读历史首页',
    'history.append': '追加运行记录并回读历史首页',
    'history.child': '按子操作号查所属运行记录',
    'history.cold': '新建服务、读取历史首页并关闭',
    'history.deep': '读取运行历史中间页',
    'history.direct': '按目标和操作号直查最新运行',
    'history.first': '读取运行历史首页',
    'history.last': '读取运行历史末页',
    'history.miss': '仅在回执核对中提及的操作号未命中',
    'history.status': '读取目标状态并核对最新运行',
    'http.first': 'HTTP 读取库存首页',
    'http.history': 'HTTP 读取跨目标历史首页',
    'http.lookup': 'HTTP 按邮箱查可用凭证并读详情',
    'http.manual': 'HTTP 读取 CPA 手动上传前状态',
    'http.read': '库存、CPA 状态与历史共五次读取',
    'http.recheck': 'HTTP 回读所选凭证的状态与版本',
    'http.target': 'HTTP 读取 CPA 完整状态',
    'http.workflow': '库存查询、预览、回执与历史共七次请求',
    'jobs.restore': '新建管理器并恢复空闲任务元数据',
    'journal.finish': '写入含跳过明细的单份结案回执',
    'journal.latest': '从 CPA 状态读取最近回执及跳过明细',
    'journal.one': '按操作号直读单份回执及跳过明细',
    'life.activate': 'HTTP 批量启用并核对版本',
    'life.cpa': 'CPA 手动上传、查回执并重放',
    'life.download': '逐项下载原始版和 CPA 格式当前版',
    'life.duplicate': 'HTTP 异号重交导入并核对去重',
    'life.import': 'HTTP 提交文件导入并核对回执',
    'life.manual': 'Sub2API 手动上传、查回执并重放',
    'life.pause': 'HTTP 批量暂停并核对版本',
    'life.remove': 'HTTP 批量本地移除并核对版本',
    'life.replay': 'HTTP 同号重放导入并比对原回执',
    'life.restart': '进程内重建、重放未决批次并核对下载',
    'life.restore': 'HTTP 本地移除后重新导入',
    'life.switch': '设置自动目标并读回版本',
    'life.unknown': 'Sub2API 响应截断、查回执并重放',
    'policy.advance': 'CPA 提前补充资格与剩余量只读计算',
    'policy.candidates': 'CPA 候选排序、冲突筛选与跳过核对',
    'policy.evaluate': 'CPA 数量与去重额度计算',
    'policy.idle': '一次未到期调度检查',
    'policy.idle100': '连续 100 次未到期调度检查',
    'policy.observe': 'CPA 空列表观察、落盘与回执读回',
    'policy.preview': 'CPA 空列表补充预览、落盘与回执读回',
    'policy.sub2evaluate': 'Sub2API 可用数量与去重额度计算',
    'poll.open': 'HTTP 读 Sub2API 完整状态',
    'poll.stable': 'HTTP 轮询 Sub2API 未变状态',
    'read.broad': '按邮箱域名宽搜库存',
    'read.changed': '持久替换一项后回读库存首页',
    'read.cold': '新建仓库并读库存首页',
    'read.concurrent': '并发读取首页、末页、邮箱搜索和详情',
    'read.cross': '跨邮箱和凭证编号前缀搜索',
    'read.exact': '按完整邮箱搜索库存',
    'read.first': '读取库存首页',
    'read.get': '读取单条库存详情与历史',
    'read.interleaved': '三次列表查询与一写并发，再读详情和首页',
    'read.last': '读取库存末页',
    'read.mixed': '四种列表与详情轮换，每次一读',
    'read.multi': '关键词、状态、来源和批次联合筛选',
    'read.owned': '按不存在的远端编号核对 CPA 归属',
    'read.snapshot': '读取含移除记录的全量库存快照',
    'recent.open': 'HTTP 读取含大回执的 CPA 状态',
    'recent.stable': 'HTTP 轮询 CPA 大回执未变状态',
    'remote.cpa': 'CPA 分页及逐项额度读取，含逐行核对',
    'remote.cpa.observe': 'CPA 适配器分页及逐项额度读取',
    'remote.sub2api': 'Sub2API 账号分页读取及逐行核对',
    'remote.sub2api.observe': 'Sub2API 适配器账号分页读取',
    'write.activate': '批量重新启用本地凭证',
    'write.current': '逐项下载当前凭证',
    'write.download': '逐项下载原始凭证',
    'write.duplicate': '异号重交相同凭证并核对去重',
    'write.fresh': '新仓库批量导入并持久保存',
    'write.parse': '按合法批次解析并核对凭证身份',
    'write.pause': '批量暂停本地凭证',
    'write.reimport': '本地移除后以新批次重新导入',
    'write.remove': '批量移除本地凭证',
    'write.replay': '预置结清回执后同号重放导入',
    'write.replay_real': '重开仓库后同号重放已保存的导入',
}
for action, label in {
    'discard': '放弃策略草稿至就绪',
    'edit': '修改目标数量草稿至就绪',
    'editor': '展开策略编辑器至就绪',
    'input': '输入搜索词至就绪',
    'manualClose': '关闭手动上传框至就绪',
    'manualOpen': '打开手动上传框至就绪',
    'mount': '挂载库存首页至就绪',
    'page': '打开库存第二页至就绪',
    'policy': '打开策略页至就绪',
    'reset': '重置搜索回首页至就绪',
    'search': '提交搜索至就绪',
    'select': '全选本页 25 项至就绪',
    'stock': '返回库存首页至就绪',
}.items():
    OPERATION['ui.ready.'+action] = label
    OPERATION['ui.frame.'+action] = label+'后第二帧'


def number(value, unit=1):
    if value is None or value == '':
        return '—'
    x = float(value)/unit
    if not x:
        return '0'
    if abs(x) < 0.001:
        return f'{x:.3g}'
    digits = 2 if abs(x)>=10 else 3 if abs(x)>=1 else 5
    return f'{x:,.{digits}f}'.rstrip('0').rstrip('.')


def both(r, key, unit=1):
    raw = [r.get(key+'_'+side,'') for side in report.SIDES]
    vals = [number(value,unit) for value in raw]
    if raw[0] == raw[1]:
        return vals[0]
    if vals[0] == vals[1]:
        # A rounded tie should not conceal a difference or suggest exact equality.
        for digits in (6,9,15):
            vals = [format(float(value)/unit, f'.{digits}g') for value in raw]
            if vals[0] != vals[1]:
                break
    return ' → '.join(vals)


def pct(r, side):
    if not r.get('samples_'+side):
        return '—'
    return ' / '.join(number(r['p'+str(q)+'_ms_'+side]) for q in (50,95,99))


def ratio(r, k):
    v = r.get(k)
    if not v or r['scope'] != 'paired':
        return '—'
    # Do not round a missed threshold into a pass, or a regression into parity.
    label = format(float(v), '.4g')
    if label in ('1','100') and float(v) != float(label):
        label = v
    return label+'×'


def line(*parts):
    return '| ' + ' | '.join(str(v) for v in parts) + ' |'


def scenario(r):
    ident = chr(96)+r['case']+chr(96)
    if r['scope']=='capacity_only':
        ident += ' †'
    elif r['scope']!='paired':
        counts = [str(r.get('rounds_'+side) or 0)+'/'+r['planned_rounds_'+side] for side in report.SIDES]
        ident += ' ‡ '+' → '.join(counts)
    return [ident,format(int(r['size']),','),both(r,'samples')]


def expected_metrics(coverage, allow_subset):
    # The coverage file includes the entire matrix, even for a selected replay.
    # Reconcile it with the plan so dropping a whole scenario cannot go unnoticed.
    remaining = {(m[0],m[3],m[5],m[6]):m for m in report.PLAN.values()}
    turns = defaultdict(lambda:defaultdict(set))
    expected = defaultdict(int)
    recorded = []
    for r in coverage:
        key = r['group'],int(r['size']),int(r['round']),r['variant']
        meta = remaining.pop(key,None)
        if meta is None:
            raise ValueError('unknown or duplicate coverage row')
        g,test,cases,n,count,turn,side = meta
        if (r['test'],r['planned_cases'],r['planned_per_case'])!=(test,cases or 'ui.*',str(count)):
            raise ValueError('coverage plan mismatch')
        if r['state']!='recorded':
            if not allow_subset or r['state'] not in ('outside_selection','missing') or r.get('outcome'):
                raise ValueError('incomplete coverage')
            continue
        limited = g=='restore' and n==100000 and r['outcome']=='seed_limit'
        names,receipts = report.expected_run(meta,seed_limit=limited)
        if (not limited and r['outcome']!=report.result(g,n,side)) or (int(r['metrics']),int(r['receipts']))!=(len(names),len(receipts)):
            raise ValueError('inconsistent coverage counters')
        if g=='ui':
            names = {'ui.'+phase+'.'+action for phase in ('ready','frame') for action in report.ACTIONS}
        if g=='remote':
            names = names | {name+'.observe' for name in names}
        if names:
            turns[g,n][side].add(turn)
        recorded.append((g,n,r['scope'],limited))
        for case in names:
            expected[g,case,n,side] += 1 if g=='ui' and case.endswith('.mount') else count
    if remaining:
        raise ValueError('missing coverage row')
    report.check_processes(coverage,allow_subset)
    for g,n,scope,limited in recorded:
        if scope!=('capacity_only' if limited else report.scope_for(g,n,turns[g,n])):
            raise ValueError('coverage scope mismatch')
    return dict(expected),turns


def check_rates(r, sides):
    # Use the unrounded per-side numerators. Both sides have the same sample count.
    for rate,field in [('p50_ms_speedup','p50_ns'),('p95_ms_speedup','p95_ns'),('p99_ms_speedup','p99_ns'),
                       ('cpu_ms_speedup','cpu_ns_total'),('alloc_B_speedup','alloc_B_total'),
                       ('throughput_speedup','elapsed_ns_total')]:
        expected = ''
        if r['scope']=='paired':
            a,b = (int(sides[s].get(field) or 0) for s in report.SIDES)
            if a and b:
                expected = report.display(a/b)
        if r.get(rate,'')!=expected:
            raise ValueError('inconsistent '+rate)


def _load_groups(source, allow_subset):
    def records(name):
        with (source/(name+'.csv')).open(encoding='utf-8-sig',newline='') as fp:
            reader = csv.DictReader(fp)
            if not reader.fieldnames or len(reader.fieldnames)!=len(set(reader.fieldnames)):
                raise ValueError('invalid CSV header')
            rows = list(reader)
            if any(None in row or None in row.values() for row in rows):
                raise ValueError('invalid CSV row width')
            return rows
    coverage = records('coverage')
    expected,turns = expected_metrics(coverage,allow_subset)
    if not expected:
        # A selection may consist solely of rejected seeds or adapter limits.
        if (allow_subset and (source/'capacity.csv').is_file() and
                not any((source/name).exists() for name in ('metrics.csv','comparison.csv')) and
                any(r['state']=='recorded' for r in coverage)):
            return {},coverage,{}
        raise ValueError('no timed measurements or recorded capacity boundary')
    metrics = {}
    for r in records('metrics'):
        g,case,n,side = key = r['group'],r['case'],int(r['size']),r['variant']
        if key in metrics or key not in expected or int(r['samples'])!=expected[key] or int(r['rounds'])!=len(turns[g,n][side]):
            raise ValueError('invalid or repeated metric '+str(key))
        timed = g!='ui' and not (g=='remote' and case.endswith('.observe'))
        if r['binary_count']!='1':
            raise ValueError('inconsistent test binaries')
        if r['timing']!=('timed_loop' if timed else 'latency_only') or r['scope']!=report.scope_for(g,n,turns[g,n]):
            raise ValueError('metric scope or timing mismatch')
        for ns in report.RANK_NS:
            value = int(r[ns])
            if value<0 or report.display(value/1e6)!=r[ns[:-2]+'ms']:
                raise ValueError('inconsistent rank')
        if timed:
            samples,elapsed = int(r['samples']),int(r['elapsed_ns_total'])
            if elapsed<=0 or report.display(samples*1e9/elapsed)!=r['ops_s']:
                raise ValueError('inconsistent throughput')
        metrics[key] = r
    if metrics.keys()!=expected.keys():
        raise ValueError('metrics do not cover the recorded processes')
    groups = defaultdict(list)
    seen = set()
    for r in records('comparison'):
        g,case,n = key = r['group'],r['case'],int(r['size'])
        if key in seen or g not in GROUPS or r['scope']!=report.scope_for(g,n,turns[g,n]):
            raise ValueError('incomplete or duplicated scenario '+str(key))
        sides = {}
        for side in report.SIDES:
            if r['planned_rounds_'+side]!=str(len(report.TURNS[g,n,side])):
                raise ValueError('wrong planned rounds')
            original = metrics.get(key+(side,))
            if original:
                sides[side] = original
            if any(((original or {}).get(field) or '') != (r.get(field+'_'+side) or '')
                   for field in ('samples','rounds','outcome','p50_ms','p95_ms','p99_ms','timing','ops_s','cpu_ms','alloc_B',
                                 'allocations','gc_per_op','maxrss_B','disk_read_B','disk_write_B','body_B')):
                raise ValueError('missing or inconsistent '+side+' metric '+str(key))
        if not sides or r['scope']=='paired' and r['samples_before']!=r['samples_after']:
            raise ValueError('missing or unequal sample counts '+str(key))
        check_rates(r,sides)
        seen.add(key)
        groups[g].append(r)
    if not seen or seen!={k[:3] for k in metrics} or not allow_subset and set(groups)!=set(GROUPS):
        raise ValueError('missing measurements')
    return groups,coverage,metrics


def load_groups(source, allow_subset=False):
    try:
        return _load_groups(source,allow_subset)
    except (KeyError,TypeError,FileNotFoundError) as exc:
        raise ValueError('missing CSV or required field, regenerate using report.py') from exc


def write_filter_table(dest, groups):
    # Keep values numeric and unrounded. Blank cells are unavailable, never
    # zero. The input has already been reconciled with the full process plan.
    scope_titles = {'paired':'完整配对','unpaired':'未配对','incomplete':'缺轮','capacity_only':'仅容量'}
    fields = [
        ('samples','样本数'),('rounds','轮数'),('outcome','结果'),
        ('p50_ms','P50 毫秒'),('p95_ms','P95 毫秒'),('p99_ms','P99 毫秒'),
        ('ops_s','每秒完成数'),('cpu_ms','CPU 毫秒'),('alloc_B','累计分配 B'),
        ('allocations','分配次数'),('gc_per_op','GC 次数'),('maxrss_B','进程峰值 RSS B'),
        ('disk_read_B','设备读 B'),('disk_write_B','设备写 B'),('body_B','正文 B'),
    ]
    with (dest/'compare-zh.csv').open('w',encoding='utf-8-sig',newline='') as f:
        out = csv.writer(f)
        out.writerow(['分类','工作负载','组','场景','操作','规模','对照范围','P95 倍率','吞吐倍率',
                      'P95 取样本最大值','P99 取样本最大值']+
                     [side+' '+label for _,label in fields for side in ('开工','新版')])
        for _,title,sections in CATEGORIES:
            for group in sections:
                for row in groups.get(group,[]):
                    n = [int(row['samples_'+s]) for s in report.SIDES if row.get('samples_'+s)]
                    out.writerow([title,GROUPS[group],group,row['case'],OPERATION[row['case']],row['size'],scope_titles[row['scope']],
                                  row.get('p95_ms_speedup',''),row.get('throughput_speedup',''),
                                  '是' if min(n)<20 else '否','是' if min(n)<100 else '否']+
                                 [row.get(field+'_'+s,'') for field,_ in fields for s in report.SIDES])


def review_flags(row, metrics):
    # Same comparisons as regressions.py. Use exact counts, never rounded rates.
    if row['scope'] == 'capacity_only':
        return '仅容量'
    if row['scope'] != 'paired':
        return '未配齐'
    key = row['group'], row['case'], int(row['size'])
    old, new = (metrics[key+(side,)] for side in report.SIDES)
    flags = []
    a, b = int(old['p95_ns']), int(new['p95_ns'])
    if 20*b > 21*a:
        flags.append('P95 延长' if a else 'P95 从零增加')
    if old['timing'] == 'timed_loop' and 20*int(old['elapsed_ns_total']) < 19*int(new['elapsed_ns_total']):
        flags.append('吞吐下降')
    return '、'.join(flags)


def operation_table(rows, metrics, expanded):
    name = rows[0]['case']
    flagged = [review_flags(row, metrics) for row in rows]
    losses = sum(bool(flag) and row['scope']=='paired' for flag, row in zip(flagged, rows))
    hints = [OPERATION[name], name, f'{len(rows)} 档']
    if losses:
        hints.append(f'{losses} 档需复查')
    if any(flag == '仅容量' for flag in flagged):
        hints.append('含容量边界')
    if any(flag == '未配齐' for flag in flagged):
        hints.append('含未配齐样本')
    yield '<details open>' if expanded else '<details>'
    yield '<summary>'+' · '.join(hints)+'</summary>'
    yield ''
    yield line('场景','N','n','开工 P50 / P95 / P99','新版 P50 / P95 / P99','P95 倍率','操作 / 秒','吞吐倍率','复查')
    yield '|---|---:|---:|---:|---:|---:|---:|---:|---|'
    for r, flag in zip(rows, flagged):
        yield line(*scenario(r),pct(r,'before'),pct(r,'after'),ratio(r,'p95_ms_speedup'),
                   both(r,'ops_s'),ratio(r,'throughput_speedup'),flag)
    yield ''
    timed = [r for r in rows if any(r.get('timing_'+s)=='timed_loop' for s in report.SIDES)]
    if timed:
        yield line('场景','N','CPU ms','分配 KiB','分配次数','GC 次数','峰值 RSS MiB','设备读 KiB','设备写 KiB','正文 B')
        yield '|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|'
        for r in timed:
            yield line(*scenario(r)[:2],both(r,'cpu_ms'),both(r,'alloc_B',1024),both(r,'allocations'),
                       both(r,'gc_per_op'),both(r,'maxrss_B',1<<20),both(r,'disk_read_B',1024),
                       both(r,'disk_write_B',1024),both(r,'body_B'))
        yield ''
    yield '</details>'
    yield ''


def build(source, dest, allow_subset=False):
    groups,coverage,metrics = load_groups(source,allow_subset)
    scenarios = len({k[:3] for k in metrics})
    dest.mkdir(parents=True,exist_ok=True)
    intro = ['# 逐场景性能与资源对照','']
    if scenarios:
        intro.extend(['从[对照 CSV](../paired/comparison.csv)逐行生成，保留所有可比、不可比和反向变化。每个场景先列延迟与吞吐，再列该场景的资源。分类内可按操作展开。完整配对中，P95 延长或吞吐下降超过 5% 的规模在表内标记，P95 从零增加另标。',''])
    if allow_subset:
        intro.extend([f"本表为选定范围，共录得 {sum(r['state']=='recorded' for r in coverage)} 个进程，"
                      f"缺 {sum(r['state']=='missing' for r in coverage)} 个选中进程。另见[完整覆盖清单](../paired/coverage.csv)。",''])
    if not scenarios:
        intro.append('本次选择仅记录[容量拒绝](../paired/capacity.csv)，无计时样本，不计算倍率。')
        (dest/'README.md').write_text('\n'.join(intro)+'\n',encoding='utf-8')
        return
    write_filter_table(dest,groups)
    intro.extend(['[按分类、规模和结果筛选的中文对照表](compare-zh.csv)保留原统计精度。倍率大于 1 表示改善。'
                  '任一已测侧的分位数取样本最大值时，对应列标为“是”。缺测或不适用的数值留空。'
                  '每次操作的平均开销、整个进程的驻留峰值和容量上限请分别解读。',''])
    written = 0
    for slug, title, sections in CATEGORIES:
        n = sum(len(groups.get(g,[])) for g in sections)
        if not n:
            continue
        intro.append(f'- [{title}]({slug}.md)（{n} 行）')
        out = ['# '+title,'','[返回各分类](README.md) · [采样与断言](../../probes/README.md) · [未舍入数据](../paired/metrics.csv)','',
               '每行以开工版 → 新版显示。相同原值只列一次。N 表示该组的输入规模，n 为每版计时样本数。延迟单位为毫秒。吞吐按整段计时循环计算。倍率大于 1 表示改善。少于 20 次和 100 次时，P95 和 P99 分别取样本最大值。','',
               '展开操作可核对各档数据。复查列只标完整配对中 P95 延长超过 5%、P95 从零增加或吞吐下降超过 5% 的档位。每档至多计一次，空白不能推断其他指标都改善。字段按原始整数判断，短样本也保留。','',
               '资源按单次计时操作列出，累计分配与设备读写用 KiB。峰值 RSS 用 MiB，涵盖进程准备及此前子项。正文列按字节，含各探针显式统计的序列化内容。短横线表示未计量或不可比。† 为容量边界，新版能够保存的十万行与旧版拒绝写入不计算倍率。‡ 为单侧或轮次不全，列出已测轮数/计划轮数，不计算倍率。','']
        for g in sections:
            rows = groups.get(g,[])
            if not rows:
                continue
            written += len(rows)
            out.extend(['## '+GROUPS[g]+'（'+g+'）',''])
            ordered = sorted(rows, key=lambda r: (r['case'], int(r['size'])))
            for _, items in groupby(ordered, key=lambda r:r['case']):
                out.extend(operation_table(list(items), metrics, expanded=g=='flow'))
            if g == 'ui':
                browser = '浏览器子进程资源、请求和 DOM 见[逐进程表](../paired/browser.csv)。'
                if not allow_subset:
                    browser += '真实控制台的冷启动和连续操作见[联合实测](../browser-http/latency.csv)。'
                out.extend([browser,''])
        (dest/(slug+'.md')).write_text('\n'.join(out),encoding='utf-8')
    if written!=scenarios:
        raise ValueError('category assignment')
    total = f'共 {written} 组场景与规模组合。'
    if (source/'capacity.csv').is_file():
        total += '纯拒绝且没有单独计时的用例另见[容量表](../paired/capacity.csv)。'
    intro.extend(['',total,
                  '逐轮配对、执行先后、负载差及二进制摘要见[轮次表](../paired/paired-rounds.csv)和[进程清单](../paired/coverage.csv)。',
                  '设备计数受文件缓存、写回和合并影响。逻辑文件操作另采用[隔离插桩](../../probes/io/README.md)。',''])
    (dest/'README.md').write_text('\n'.join(intro),encoding='utf-8')
    print('rendered',written,'rows in',scenarios,'distinct scenarios')


if __name__=='__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('source',type=Path)
    p.add_argument('out',type=Path)
    p.add_argument('--subset',action='store_true',help='render selected or partial measurements, without speedups for incomplete pairs')
    args=p.parse_args()
    build(args.source,args.out,args.subset)
