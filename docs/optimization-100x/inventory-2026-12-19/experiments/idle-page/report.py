#!/usr/bin/env python3
"""Check individual poll workloads and show absolute React and storage counts."""
from pathlib import Path
import argparse
import json
from audit import validate, COMPONENTS

PHASES = [
    ('startup', '首次进入'), ('monitorSame', '监控仅时间变化'), ('insightsSame', '相同账号查询配置'),
    ('monitorChange', '改变监控时区'), ('insightsChange', '同修订号改变查询间隔'),
    ('monitorWarning', '监控读取失败'), ('monitorRecovery', '监控连接恢复'),
    ('insightsWarning', '配置持久化警告'), ('insightsRecovery', '警告消失，仍待确认'), ('total', '全部操作'),
]


def read(directory, label):
    path = directory / (label + '.json')
    data = json.loads(path.read_text(encoding='utf-8'))
    validate(data)
    return data['phases'] | {'total': data['total']}


def report(directory):
    rows = {label: read(directory, label) for label in ('A1', 'B1', 'B2', 'A2')}
    lines = ['# 单次浏览器会话内的工作次数', '',
             'A 为第 43 版，B 为第 44 版。每个表格单元内使用 A → B。两次对照分别列出，第二次先运行 B。'
             '组件计数为函数调用次数 / 提交次数。各列属于同一渲染树，不能相加。']
    for index in ('1', '2'):
        a, b = rows['A' + index], rows['B' + index]
        lines += ['', '## 第 ' + index + ' 对', '',
                  '| 阶段 | GET | 本地存储读取 | App | InventoryPage | InventoryWarehouse |',
                  '|---|---:|---:|---:|---:|---:|']
        for key, label in PHASES:
            def pair(*columns):
                def value(row):
                    return ' / '.join(str(row[key][col]) for col in columns)
                return value(a) + ' → ' + value(b)
            fields = [label, pair('requests'), pair('storageReads')]
            fields += [pair(name+'Render', name+'Commit') for name in COMPONENTS]
            lines.append('| ' + ' | '.join(fields) + ' |')
    return '\n'.join(lines)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('directory', nargs='?', type=Path, default=Path(__file__).resolve().parent)
    print(report(parser.parse_args().directory))
