#!/usr/bin/env python3
"""Intersect flags from two independently validated regression/resource reports."""
import argparse
from collections import Counter, defaultdict
from decimal import Decimal
import json
from pathlib import Path
import re

import regressions as reg
from report import check, PLAN, unique_keys, csv_digests
from resource_review import FLAGS, UNITS, write

LABELS = ("首轮", "交付轮")
INDEX = ["类别", "组", "场景", "规模", "指标", "代价单位", "两轮每对均较差", "两轮每对均超过5%", "任一轮零基数"]
FIELDS = ["筛查标记", "开工值", "对照值", "损失百分比", "绝对代价", "每侧样本", "总对数",
          "较差对数", "超过5%对数", "合并分位取最大值", "单对分位取最大值"]


def read(folder, file):
    path = folder / file
    check(path.is_file(), f"missing {file}")
    return list(reg.read(path))


def load(perf, res, series):
    info = json.loads((res/"resource-summary.json").read_text(), object_pairs_hook=unique_keys)
    check(info["series"] == series and info["subset"] is False and
          re.fullmatch("[a-f0-9]{64}", info["raw_sha256"]), "wrong series or incomplete matrix")
    identity = json.loads((perf/"performance-summary.json").read_text(), object_pairs_hook=unique_keys)
    check(all(identity[k]==info[k] and re.fullmatch("[a-f0-9]{64}", identity[k])
              for k in ("raw_sha256", "coverage_sha256")), "different performance and resource sources")
    check(identity["csv_sha256"]==csv_digests(perf,["regressions.csv","retest.csv"]) and
          info["csv_sha256"]==csv_digests(res,["resources.csv","resource-flags.csv","resource-skips.csv"]),
          "screen CSV changed since publication")
    resources = read(res,"resources.csv")
    flags = read(res,"resource-flags.csv")
    check(len(resources)==info["rows"] and Counter(x["status"] for x in resources)==info["statuses"]
          and len(flags)==info["flags"] and flags==[x for x in resources if x["status"] in FLAGS],
          "resource flag totals or records")
    check(all(x["id"]==":".join([series,x["group"],x["case"],x["size"],x["metric"]]) for x in resources)
          and len({x["id"] for x in resources})==len(resources), "mixed or duplicate resource series")
    recs, totals = {}, defaultdict(Counter)
    for resource, rows in [(False,read(perf,"regressions.csv")), (True,flags)]:
        for r in rows:
            g,case,n = reg.key(r)
            m = r["metric"]
            k = g,case,n,m
            reason = r["status" if resource else "reason"]
            count = int(r["samples" if resource else "samples_per_side"])
            rounds = int(r["rounds"])
            worse = int(r["worse_pairs" if resource else "worse_rounds"])
            over = int(r["over_5pct_pairs" if resource else "over_5pct_rounds"])
            unit = r["unit" if resource else "cost_unit"]
            cost = r["change" if resource else "cost_delta"]
            expected = [t[4] for t in PLAN.values() if t[0]==g and t[3]==n and t[-1]=="before"]
            check(rounds==len(expected) and count==(rounds if g=="ui" and case.endswith(".mount") else sum(expected)),
                  "unexpected sample coverage "+str(k))
            check(k not in recs and reason in FLAGS and 0<=over<=worse<=rounds and
                  count>=rounds>0 and count%rounds==0 and Decimal(cost).is_finite() and Decimal(cost)>0, "invalid flag "+str(k))
            old, new = Decimal(r["before"]), Decimal(r["after"])
            check(old.is_finite() and new.is_finite() and min(old,new)>=0 and
                  (old==0)==(reason=="from_zero")== (r["loss_pct"]=="") and
                  (not old or Decimal(r["loss_pct"]).is_finite() and Decimal(r["loss_pct"])>=5), "invalid baseline "+str(k))
            rank = [reg.max_rank(m,x) for x in (count,count//rounds)] if m in reg.LATENCY else [None,None]
            if resource:
                check(int(r["measured_pairs"])==rounds and unit==UNITS[m], "missing resource pairs or unit")
            else:
                check(m in reg.FIELDS and int(r["samples_per_round"])==count//rounds and
                      [r["pooled_rank_is_max"],r["round_rank_is_max"]]==["" if x is None else str(x) for x in rank],
                      "inconsistent sample or rank")
                totals[g,n].update([m,reason])
                totals[g,n]["all_rounds_worse"] += worse==rounds
                totals[g,n]["pooled_max_rank"] += bool(rank[0])
            recs[k] = (unit,dict(zip(FIELDS,[reason,r["before"],r["after"],r["loss_pct"],cost,count,rounds,worse,over,*rank])))
    coverage = {}
    for r in read(perf,"retest.csv"):
        key = r["group"], int(r["size"])
        check(key not in coverage and not int(r["incomplete"]) and not int(r["unpaired"]), "invalid retest scope")
        coverage[key] = (int(r["checked"]),int(r["paired"]),int(r["capacity_only"]))
        check(all(int(r[f])==totals[key][f] for f in (*reg.FIELDS,*FLAGS,"all_rounds_worse","pooled_max_rank")),
              "inconsistent performance flags")
    expected = {(m[0],m[3]) for m in PLAN.values() if m[0]!="remote-limit"}
    check(totals.keys()<=coverage.keys()<=expected and expected-coverage.keys()<={("restore",100000)},
          "missing or unknown performance group")
    return info, recs, coverage


def compare(first, final):
    a,b = first[1],final[1]
    check(first[0]["raw_sha256"]!=final[0]["raw_sha256"] and first[2]==final[2], "same archive or coverage differs")
    output = []
    for key in sorted(a.keys() & b.keys()):
        u,x = a[key]
        v,y = b[key]
        check(u==v and all(x[f]==y[f] for f in ("每侧样本","总对数")), "unit or sample mismatch "+str(key))
        both = [x,y]
        category = "性能" if key[-1] in reg.FIELDS else "资源"
        base = [category,*key,u,all(z["较差对数"]==z["总对数"] for z in both),
                all(z["超过5%对数"]==z["总对数"] for z in both),
                any(z["筛查标记"]=="from_zero" for z in both)]
        output.append(dict(zip(INDEX,base), **{tag+name:val for tag,z in zip(LABELS,both)
                                             for name,val in z.items()}))
    return sorted(output,key=lambda r:not r["两轮每对均较差"])


def overview(first, final, rows):
    yield "# 首轮与交付轮都出现的反向变化"
    yield ""
    yield "首轮为开工版对第 19 版，交付轮为另一次开工版对第 47 版。各自以本轮开工版为基数，仅按组、场景、规模和指标匹配。没有合并样本，也不能用两轮倍率推算第 19 版与第 47 版之间的变化。"
    yield ""
    yield "| 类别 | 首轮标记 | 交付轮标记 | 共同标记 | 两轮均超过 5% | 至少一轮从零新增 | 两轮每对均较差 | 两轮每对均超过 5% |"
    yield "|---|---:|---:|---:|---:|---:|---:|---:|"
    for label, fields in [("性能",reg.FIELDS),("资源",UNITS)]:
        group = [r for r in rows if r["类别"]==label]
        z,allw,allo = (sum(r[k] for r in group) for k in ("任一轮零基数","两轮每对均较差","两轮每对均超过5%"))
        counts = [sum(k[-1] in fields for k in d[1]) for d in (first,final)]
        yield "| " + " | ".join(map(str,[label,*counts,len(group),len(group)-z,z,allw,allo])) + " |"
    yield ""
    for key in ("p95_ms","p99_ms"):
        subset = [r for r in rows if r["指标"]==key]
        pooled, single = (sum(r["首轮"+s+"分位取最大值"] for r in subset) for s in ("合并","单对"))
        yield f"- {key[:3].upper()} 共同标记 {len(subset)} 项。同一版本内汇总后取最大值的有 {pooled} 项，单对各侧取最大值的有 {single} 项。"
    yield ""
    yield "每项沿用原筛查的严格大于 5% 或零基数新增标记。每对均较差只要求方向相同，单对变化不必超过 5%。同一操作的多个指标分别计数，相关项和小样本不能当作独立证据或显著性检验。"
    yield ""
    yield "[全部共同标记及绝对代价](common.csv)优先列出两轮每对均较差的项目。吞吐用每次循环多耗的毫秒，其余保留原单位。零基数的百分比留空，未命中交集不代表改善。"
    yield ""
    for label,d in zip(LABELS,(first,final)):
        yield f'- {label} `{d[0]["series"]}` 的原始摘要为 `{d[0]["raw_sha256"]}`。'


def build(first_perf, first_resources, delivery_perf, delivery_resources, dest):
    a,b = load(first_perf,first_resources,"formal19"),load(delivery_perf,delivery_resources,"delivery47")
    rows = compare(a,b)
    summary = "\n".join(overview(a,b,rows))+"\n"
    dest.mkdir(mode=0o700,parents=True,exist_ok=False)
    write(dest/"common.csv",rows,INDEX+[tag+name for tag in LABELS for name in FIELDS])
    (dest/"README.md").write_text(summary,encoding="utf-8")


if __name__=="__main__":
    p=argparse.ArgumentParser(description=__doc__)
    for name in ("first-perf","first-resources","delivery-perf","delivery-resources","out"):
        p.add_argument("--"+name, type=Path, required=True)
    args=p.parse_args()
    try:
        build(args.first_perf, args.first_resources, args.delivery_perf, args.delivery_resources, args.out)
    except (ValueError, KeyError, TypeError, OSError, ArithmeticError) as err:
        p.error(str(err))
