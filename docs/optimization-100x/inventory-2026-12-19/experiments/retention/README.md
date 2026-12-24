# 目录替换与保留任务的容量

两个实验共用一个驱动，各自通过测试覆盖层运行。库存轮换保留业务实现，任务恢复只在测试覆盖层缩小预算。

### 离线复核

在本目录运行以下命令即可从现有文件核对 25 轮缓存记录、缩尺任务结果及按行宽推算的容量。只需 Python 3。

~~~sh
python3 -B - <<'PY'
import json, re
from pathlib import Path
evidence = Path("../../evidence/retention")
for side in ("before", "after"):
    rows = [json.loads(line) for line in (evidence / f"churn-{side}.jsonl").read_text().splitlines()]
    assert len(rows) == 25
    for i, row in enumerate(rows):
        size = 1000 if i < 24 else 0
        retained = min(i + 1, 24) * 1000 if side == "before" else size
        assert (row["round"], row["size"], row["retained"]) == (i, size, retained)
    print(side, rows[-1])
    log = (evidence / f"budget-{side}.txt").read_text()
    assert log.count("--- PASS: TestCapacityOldReaderRewrite/") == 3
    lines = [line for line in log.splitlines() if "EXTRAPOLATED " in line]
    assert len(lines) == 12
    for line in lines:
        r = dict(re.findall(r"(\w+)=(\w+)", line))
        fixed, width = int(r["fixed"]), int(r["row"])
        assert int(r["total_100k"]) == fixed + 100000 * width
        assert int(r["max_rows_256MiB"]) == ((256 << 20) - fixed) // width
    print(log)
PY
~~~

### 重跑隔离实验

按[主探针说明](../../probes/README.md)使用 `--with-trials` 准备源码和环境。本组结果来自开工版和 stage17。`NEW` 和 `FINAL` 分别指向第 19 版和交付版。以下命令同时生成两项实验的结果，输出目录必须尚不存在。

~~~sh
python3 -B "$D/experiments/retention/run.py" --before "$OLD" --after "$OUT/pair/stage17" --out "$OUT/retention"
~~~

## 库存缓存生命周期

每次创建 1,000 条从未出现过的合成公开条目，其中 10% 已本地移除。先查全量计数和日期，再读取五次并强制 GC。每次轮换只替换这个测试专用的条目目录。连续 24 组后，最后一次移走整个目录，仍用原仓库对象读空列表。分别在原版的 sync.Map 和新版受锁保护的 map 上统计保留的对象数。计数在受控的单读者、无写入条件下进行。

| 空目录成功读取后 | 开工版 | 第 17 轮 |
|---|---:|---:|
| 缓存记录数 | 24,000 | 0 |
| 回收后的整个进程 Go 堆 B | 55,709,576 | 487,784 |

[开工版逐轮数据](../../evidence/retention/churn-before.jsonl)和[候选版逐轮数据](../../evidence/retention/churn-after.jsonl)保留每次的条数、堆、分配字节、冷读和五次热读纳秒数。这里不比较耗时倍率。生产实现只在成功扫描且缓存比枚举结果更大时清除已退役的身份。普通删除保留墓碑。目录替换后的新同名条目仍必须通过文件版本检查。本实验不模拟跨文件的事务恢复。

## 旧版任务恢复

[任务格式实验](jobs.md)用同一份任务投影，验证“可读”和“启动时可以重写”两个独立条件。在 160 KiB 的测试预算下，两版都能恢复含 48 条任务的文件。64 条时可读取但不能重写，84 条时读取即超限。两种出错情况均保持原文。原始结果见[开工版](../../evidence/retention/budget-before.txt)和[第 17 轮](../../evidence/retention/budget-after.txt)。正式 256 MiB 容量另用原始常量测试。
