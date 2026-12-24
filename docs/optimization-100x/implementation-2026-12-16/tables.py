#!/usr/bin/env python3
"""Render human-readable tables from report.py output. No interpolation between experiments."""
import csv
from collections import defaultdict
from pathlib import Path
import sys

pairs=defaultdict(dict)
out=[]
def add(line=""):
    out.append(line)

def read(file):
    for r in csv.DictReader(file.open()):
        key=(r["suite"],r["tag"],r["case"])
        assert r["metric"] not in pairs[key] and r["old_n"]==r["new_n"],key
        pairs[key][r["metric"]]=r

def number(x,places=0):
    if places==0 and x!=int(x): places=2
    return f"{x:,.{places}f}"

def show(r,side,factor=1,spread=False,places=0):
    if not r:return "—"
    low,med,high=[float(r[side+"_"+n])/factor for n in ("min","median","max")]
    suffix=""
    if spread and high!=low:
        suffix=f" [{number(low,places)}–{number(high,places)}]"
    return number(med,places)+suffix

def both(r,factor=1,spread=False,places=0):
    return " → ".join(show(r,s,factor,spread,places) for s in ("old","new")) if r else "—"

def nobs(r):
    count,rounds=int(r["old_n"]),int(r["rounds"])
    return f"{rounds}×{count//rounds}" if count%rounds==0 else f"{rounds} 轮共 {count}"

def ratio(r):
    if not r or not r["ratio"]:return "—"
    x=float(r["ratio"])
    return (f"{x:,.2f}" if x>=.1 else f"{x:.5g}")+"×"

def title(case):
    return case.replace("Benchmark","").replace("rows-","").replace("accounts-","").replace("Chrome/","").replace("App/","")

def header(*cols):
    add("| "+" | ".join(cols)+" |")
    add("|"+" --- |"*len(cols))

def row(*cells):
    add("| "+" | ".join(cells)+" |")

def latency(suites,scope):
    lines=[]
    for (suite,tag,case),m in pairs.items():
        if suite not in suites:continue
        for metric,r in m.items():
            if not metric.endswith(("p95-ns","p95-us")):continue
            us=metric.endswith("-us")
            suffix=metric[:-6].rstrip("-")
            div=1000 if us else 1000000
            name=scope.get(suite,suite)+" · "+title(case)
            if suffix:name+=" · "+suffix
            p50=m.get(metric.replace("p95-","p50-"))
            # Allocations cover the loop, not each reader or the component phases.
            alloc=not suffix or suffix in ("all","lock-wait")
            lines.append([name,nobs(r),both(p50,div,False,4),show(r,"old",div,True,4),show(r,"new",div,True,4),ratio(r),
                          both(m.get("B/op")) if alloc else "—",both(m.get("allocs/op")) if alloc else "—"])
    if lines:
        header("组别与夹具","每版样本","P50，新旧顺序为旧 → 新","旧 P95 范围","新 P95 范围","P95 倍率","B/op 旧 → 新","allocs/op 旧 → 新")
        for data in lines:row(*data)
        add()

def cold(suites):
    header("组别与夹具","每版样本","旧首读 ms","新首读 ms","旧 / 新")
    for (suite,tag,case),m in pairs.items():
        if suite not in suites:continue
        for key,div in (("cold-ns",1000000),("cold-us",1000)):
            if key not in m:continue
            r=m[key]
            row(suite+" · "+title(case),nobs(r),show(r,"old",div,True,5),show(r,"new",div,True,5),ratio(r))
    add()

def browser(suites):
    header("页面与时段","每版样本","指标","旧中位数或旧 P95","新中位数或新 P95","旧 / 新")
    for (suite,tag,case),m in pairs.items():
        if suite not in suites or not case.startswith("App/"):continue
        page=title(case)
        if page=="changes":
            for phase in ("discover","move","restore"):
                r=m.get(phase+"-us-p95")
                if not r:continue
                row(phase,nobs(r),"变化可见 P50 ms",show(m[phase+"-us-p50"],"old",1000,True,2),show(m[phase+"-us-p50"],"new",1000,True,2),ratio(m[phase+"-us-p50"]))
                row(phase,nobs(r),"变化可见 P95 ms",show(r,"old",1000,True,2),show(r,"new",1000,True,2),ratio(r))
            continue
        if suite=="app-changes": continue
        for phase,display in (("cold","初载"),("start","再次进入"),("idle","停留"),("return","切回")):
            for record in ("account","all","list"):
                for unit in ("requests","B"):
                    key=phase+"-"+record+"-"+unit+("" if phase=="cold" else "-p95")
                    r=m.get(key)
                    if r:row(page+" · "+display,nobs(r),record+" "+unit,show(r,"old",1,True),show(r,"new",1,True),ratio(r))
        for name in ("cold","enter","window","frame","verified"):
            key=name+"-us"
            for suffix in (("",) if name=="cold" else ("-p50","-p95")):
                r=m.get(key+suffix)
                if r:row(page+" · "+name,nobs(r),"ms "+suffix.lstrip("-"),show(r,"old",1000,True,2),show(r,"new",1000,True,2),ratio(r))
    add()

def costs(suites):
    header("组别与夹具","每版样本","正文 B","含响应头 B","v2 文档 B")
    for (suite,tag,case),m in pairs.items():
        if suite not in suites:continue
        values=[m.get(k) for k in ("response-B","wire-B","document-B")]
        if not any(values):continue
        row(suite+" · "+title(case),nobs(next(v for v in values if v)),*(both(v,1,True) for v in values))
    add()

def resources():
    header("组别与夹具","每版循环","CPU ms/op","热堆 MiB","采样峰值 MiB","GC 后 MiB","进程峰值 MiB")
    for (suite,tag,case),m in pairs.items():
        r=m.get("cpu-ns/op")
        if not r:continue
        row(suite+" · "+title(case),nobs(r),both(r,1e6,False,3),*(both(m.get(k),2**20,False,3) for k in ("warm-heap-B","sampled-peak-B","gc-heap-B","process-peak-B")))
    add()

def targets(base):
    add("## 在预先指定的分母上判定")
    add()
    add("每版每项 5×40。累计行保留历史参考值，用当次实测与固定上限比较。同期行从开工树重新计算，不叠乘历史倍率。固定首页本轮净值另见下一表。账号维护按十秒窗口的全部相关响应正文计，含替代请求。库存页同时对照 68,885 B 这一固定上限。")
    add()
    header("场景","指标","基线","本轮","基线 / 本轮","本项上限","本轮 / 上限","判定")
    def target(key, metric, title, unit, historical=None, maximum=None):
        record=pairs[key][metric]
        assert record["rounds"]=="5" and record["old_n"]=="200" and record["new_n"]=="200"
        old = float(record["old_median"]) if historical is None else historical
        new = float(record["new_median"])
        limit = old/100 if maximum is None else maximum
        scale = 1000000 if metric=="p95-ns" else 1
        places = 6 if scale!=1 else 0
        assert min(old,new,limit)>0
        cap = f"{limit/scale:,.8f}".rstrip("0").rstrip(".")
        row(title, unit, number(old/scale,places), number(new/scale,places), f"{old/new:,.2f}×",
            cap, f"{new/limit:,.6f}×", "达标" if new<=limit else "未达标")
    page = ("main","page","BenchmarkLocalRunHistoryPage/rows-10000")
    target(page,"p95-ns","累计参考 · 万条首页","P95 ms",173908375)
    target(page,"B/op","累计参考 · 万条首页","B/op",91055286)
    target(("main","boundary","BenchmarkLocalRunHistoryPage/rows-16385"),"p95-ns","同期 · 单目标 16,385","P95 ms")
    target(("main","combined","BenchmarkRunHistoryCapacity/rows-16385/split"),"p95-ns","同期 · 双目标 8,193 + 8,192","P95 ms")
    for case,name in (("child","子编号"),("miss","未命中")):
        target(("main","lookup","BenchmarkRunHistoryPaths/rows-10000/"+case),"p95-ns","同期 · 万条"+name,"P95 ms")
    target(("app","app","App/inventory"),"idle-account-B-p95","同期 · 库存页账号维护","P95 B")
    target(("app","app","App/inventory"),"idle-account-B-p95","固定上限 · 库存页账号维护","P95 B",6888596,68885)
    add()
    add("本轮 / 上限大于 1 表示还需再降相应倍数。下一表另外检查最差单窗和整个往返周期。whole 逐窗相加各阶段的原始字节后再求总数，包括每轮一次冷启动、39 次重新进入和全部返回核实，不含最后的外部变化序列。whole 是衍生合计，不能与各阶段重复相加。")
    add()
    totals={}
    with (base/"app-totals.csv").open() as f:
        for r in csv.DictReader(f):
            if r["unit"]=="Bytes":
                totals[r["suite"],r["phase"],r["category"],r["side"]]=r
    header("页面","每版固定窗口","统计范围","停留总 B 旧 → 新","总量倍率","最差停留 B 旧 → 新","往返总 B 旧 → 新","往返倍率")
    for suite,page in (("app","库存"),("app-settings","设置"),("app-monitor","监控"),("app-trash","回收站")):
        for category,scope in (("account","账号维护"),("all","全部 API")):
            def values(phase,metric):
                entries=[totals[suite,phase,category,side] for side in ("old","new")]
                assert all(int(x["n"])==200 for x in entries)
                return [int(x[metric]) for x in entries]
            def display(items):
                return " → ".join(number(x) for x in items)
            def gain(ab):
                return f"{ab[0]/ab[1]:,.2f}×" if min(ab)>0 else "—"
            idle,whole=values("idle","sum"),values("whole","sum")
            row(page,"5×40",scope,display(idle),gain(idle),display(values("idle","max")),display(whole),gain(whole))
    add()


def main():
    if len(sys.argv) not in (2,3) or len(sys.argv)==3 and sys.argv[2]!="--development":
        raise SystemExit("tables.py EVIDENCE_MEASUREMENT_DIR [--development]")
    base=Path(sys.argv[1])
    read(base/"summary.csv")
    development=len(sys.argv)==3
    if development:
        assert base.name=="earlier"
        selected={(s.removeprefix("final-"),t,c):m for (s,t,c),m in pairs.items() if s.startswith("final-")}
        assert selected
        pairs.clear()
        pairs.update(selected)
    if not (base/"benchmarks.txt").stat().st_size:
        add("# 完整应用同期交替测量")
        add()
        add("按要求停止后续轮次。下表为已完成五对独立进程的库存页。另有[未扩至五轮的设置页](evidence/testing/settings-partial.csv)，未计入验收。开发阶段的服务方法、HTTP 和组件对照列在[交付说明](delivery.md)与[开发阶段明细](development.md)。")
        add()
        add("本表由 tables.py 从[汇总 CSV](evidence/measurements/summary.csv)生成。[各轮结果](evidence/measurements/rounds.csv)、[执行次序](evidence/measurements/order.csv)、[原始采样](evidence/measurements/samples.jsonl.gz)可逐项复核。每行样本按单版计，十个进程均完整通过。倍率为旧值除以新值，方括号为各轮相同统计量的最小与最大值，无区间表示五轮值相同。")
        add()
        add("cold 是每轮首次进入到读完总数，enter 是此后 39 次重新进入，window 是实钟停留时长，frame 为切回账号页到首个可见帧，verified 为切回到完整核实。account 含全部账号维护接口，list 含列表及替代摘要，all 含所有业务 API。三列口径相互包含，不能相加。除逐轮冷启动以外，请求次数和正文按每轮各窗口的 P95 计算。")
        add()
        add("另列[所有观测之和与最差窗口](evidence/measurements/app-totals.csv)和[每轮各端点请求与字节](evidence/measurements/app-routes.csv)。whole 是同一观测的各阶段相加，不能与各独立阶段相加。变化组为各进程最后一次窗口结束后的额外核实。")
        add()
        browser([k[0] for k in pairs if k[0].startswith("app")])
        print("\n".join(out))
        return
    if development:
        add("# 开发阶段同场对照，不能作为最终版本验收")
        add()
        add("仅取 earlier 中以 final- 开头的开发阶段夹具，行名省略该前缀。新侧当时还没有之后的排序压缩、连续替换等待和最后的关闭兼容修正。此页不与定版完整应用样本合并，也不用于宣称最终代码的服务方法已经达标。")
    else:
        add("# 同期交替测量明细")
    add()
    add("本表由 `tables.py` 从 [汇总 CSV](evidence/measurements/summary.csv) 生成。夹具名去掉了 Benchmark、rows- 和 accounts- 前缀。[各轮结果](evidence/measurements/rounds.csv)、[执行次序](evidence/measurements/order.csv)、[原始采样](evidence/measurements/samples.jsonl.gz) 与 [Go 输出](evidence/measurements/benchmarks.txt) 可逐项复核。")
    add()
    add("箭头从开工树指向本轮，倍率为旧 / 新。时间以 ms 计，方括号为各轮同一统计量的最小值与最大值，前面的数为各轮中位数。无区间表示原始各轮相同。P50 的范围、分配与 CPU 等指标的范围也保存在 CSV。空白倍率表示没有两侧非零值。P95、均值和单次首读均独立统计。附加计数不会替代固定分母。")
    add()
    add("每行样本数按单版计。各行均在结果断言和原始样本数校验通过后入表，失败、跳过均为零。20 位读者和 4 位读者的延迟样本数分别按 20 和 4 倍计算。分配按整个基准循环的一次迭代计，包含同一迭代中的写入或竞争者，不能除作单名读者的成本。各子阶段可嵌套，不能相加。")
    add()
    if ("main","page","BenchmarkLocalRunHistoryPage/rows-10000") in pairs and ("app","app","App/inventory") in pairs and (base/"app-totals.csv").is_file():
        targets(base)
    groups=[
        ("固定服务方法与容量边界",["main","matrix","dense"],"单目标的固定首页、双目标的独立夹具和密集子编号分别判定。dense 每份日志分别持有 1 或 4 个编号，固定 child 仅最早一份日志持有编号。"),
        ("重建、写入、写后首读与状态",["cost","status","transition","interior"],"restart 在同一磁盘目录重建 Service 并读取。after-write 在完成提交后计读。concurrent 同时放行四位读者和一名写者。hint 与 missing 是状态查询，按完成时间选取，独立于历史分页。transition 从每次新建服务开始，分别看打开、首次末页、再次末页和返回。interior 查询中间一页，opaque 使用散列编号和纳秒时间，status 先查看目标状态。"),
        ("库存与无可靠版本回退",["inventory","fallback"],"库存总量排除已删除记录。fallback 仅在本机关闭可信版本，全部重读。"),
        ("元数据、恢复和账号服务",["metadata","mix","stages"],"stages 为另一次启用阶段计数的运行。账号集合读、元数据保存和等待锁分列。"),
        ("回环 HTTP 和真实 Chrome",["network","navigation"],"navigation 对比同一导航需求的新旧路由，响应形状不同。wire 组按完全相同的各自端点复测。Chrome 的请求、解析、渲染和选择采用真实时钟。"),
        ("独立长轮和复查",["guard","stable","refresh","scale-check","status-check","chrome-check","extra-check"],"先前结果全部保留。不得用扩样较好的值改写主测。"),
        ("更大目录的探索样本",["large"],"每轮仅八次，P95 为下标 6 的样本。不得据此认定目标达标。"),
        ("枚举阶段诊断",["walk"],"control-enumerate 走相同目录和完整属性但不构建签名，enumerate-sign 含名字与签名。两次均取完整样本，不能把分位数相减作为精确分项。"),
    ]
    chosen=set()
    for heading,group,desc in groups:
        if not any(k[0] in group for k in pairs): continue
        chosen.update(group)
        add("## "+heading);add();add(desc);add()
        latency(group,{})
    if not chosen:
        add("截至按要求停止时，定版同场长测只包含完整库存页。服务与组件的开发阶段对照列在[交付说明](delivery.md)。")
        add()
    if chosen:
        add("## 冷启动与响应体积");add()
    if chosen:
        add("每轮一个首读或首次响应体，独立于热循环。冷指新进程或新服务，未对系统页缓存进行清空。");add()
        cold(chosen)
        costs(chosen)
    if any(case.startswith("App/") for _,_,case in pairs):
        add("## 完整应用");add()
        add("每轮首个 start 为 cold，其余 39 个为再次进入。idle 的 40 个窗口均在页面可见、连接正常、总数为 1,000 且至少完成一次读取后开始。verified 从点击至重新取得并校验详情。return 正文计数另含核实后两个绘制帧内发起的请求。account 含 /api/jobs 与 /api/account- 开头的所有维护请求，list 为其中的列表及替代摘要，all 为所有业务 API。三列口径相互包含，不能相加。初载以外的请求次数和正文均按每轮各窗口的 P95 计算。另列[所有观测之和与最差窗口](evidence/measurements/app-totals.csv)和[每轮各端点请求与字节](evidence/measurements/app-routes.csv)，变化阶段是整组变化的合计。");add()
        browser([g[0] for g in pairs if g[0].startswith("app")])
    if not any("cpu-ns/op" in m for m in pairs.values()):
        print("\n".join(out))
        return
    add("## 独立资源诊断");add()
    add("单独构建的诊断进程中，CPU 为进程用户及系统时间，包含校验和采样。每 0.5 ms 采集 Go 对象堆，峰值是可观测下限。GC 后连续回收两次且保持服务可达。进程最大常驻集包含夹具和同进程之前的子基准。计时主表不取这些进程的延迟。");add()
    resources()
    result="\n".join(out)
    if development:
        result=result.replace("evidence/measurements/","evidence/earlier/").replace("箭头从开工树指向本轮","箭头从开工树指向当时的中间版本")
    print(result)

if __name__=="__main__":
    main()
