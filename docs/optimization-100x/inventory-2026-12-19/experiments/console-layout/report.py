"""Compare all measured states. Never infer missing mobile gaps or retry observations."""
import argparse
import csv
import json
from pathlib import Path

from audit import FIELDS, RETRY, STATES, WIDTHS, check_geometry, check_retry

NAMES = dict(zip(STATES, ('初始', '已选 1 条', '筛选后', '筛选后已选 1 条')))

def read(folder, layout="regular"):
    note = folder/'layout.txt'
    if (note.read_text().strip() if note.is_file() else "regular") != layout:
        raise ValueError("measurement layout mismatch")
    with (folder / 'widths.csv').open(newline='') as f:
        rows = csv.reader(f)
        if next(rows, []) != FIELDS:
            raise ValueError('unrecognised geometry')
        data = [[x if i == 0 else None if i == 6 and not x else int(x)
                 for i, x in enumerate(row)] for row in rows]
    check_geometry(data)
    retry = json.loads((folder / 'result.json').read_text())
    check_retry(retry)
    return data, retry

def counts(rows):
    gaps = [r[6] for r in rows if r[6] is not None]
    if not gaps:
        raise ValueError('no multi-column headings measured')
    return (sum(r[4] > 0 for r in rows), sum(x < 4 for x in gaps), sum(r[8] > 0 for r in rows),
            sum(r[9] < r[10] for r in rows), sum(r[12] > 0 for r in rows), sum(r[13] for r in rows),
            min(gaps), min(r[9] - r[10] for r in rows), max(r[11] for r in rows))

def compare(items, require, layout="regular"):
    out = ['| 版本 | 库存操作 | 宽度数 | 页面溢出 | 表头间距不足 4 px | 时间越界 | 搜索提示空间不足 | 工具栏越界 | 控件重叠 | 最小表头间距 px | 提示最少余量 px | 工具栏最高 px |',
           '|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|']
    retry_rows = []
    for i,(label,(rows,retry)) in enumerate(items):
        for state in STATES:
            metrics = counts([row for row in rows if row[0] == state])
            state_label = NAMES[state].replace("已选 1 条","已选计数模拟为 2000") if layout=="wide" else NAMES[state]
            out.append('| ' + ' | '.join(map(str,(label,state_label,len(WIDTHS),*metrics))) + ' |')
            if i == len(items)-1 and require and any(metrics[:6]):
                raise ValueError('uncorrected layout issue: '+state)
        if i == len(items)-1 and require and retry != RETRY:
            raise ValueError('uncorrected retry behavior')
        retry_rows.append('| ' + ' | '.join([label]+[('是' if retry[k] else '否') if type(v)==bool else str(retry[k])
                                                    for k,v in RETRY.items()]) + ' |')
    return '\n'.join(out+['','| 版本 | 读取中标记 | 更新提示 | 禁止连点 | 标明上次读数 | 保留已有行 | GET 数 | 连点额外 GET | 重读恢复 | 额外写入 |',
         '|---|---|---|---|---|---|---:|---:|---|---:|', *retry_rows, '',
         '每个布局数字按出现问题的视口宽度计数。单列视图不计算表头间距。提示余量为搜索框可用宽度向下取整减去提示文字宽度向上取整，负值表示不足。',
         '', 'GET 数包括首次失败和手工重读，随后再点一次触发的请求单列。写入仅统计这段交互。'])

if __name__ == '__main__':
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('folders',type=Path,nargs='+')
    p.add_argument('--check-last',action='store_true')
    p.add_argument('--layout',choices=('regular','settled','wide'),default='regular')
    a=p.parse_args()
    if len(a.folders)<2 or len({x.resolve() for x in a.folders})!=len(a.folders):
        p.error('supply at least two different result directories')
    print(compare([(x.name,read(x,a.layout)) for x in a.folders],a.check_last,a.layout))
